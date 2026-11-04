//go:build darwin || linux

// Package cli implements the oneagent commands and the per-session worker.
package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"oneagent/internal/engine"
)

const (
	maxPrompt = 1 << 20
	startWait = 8 * time.Second
)

const help = `oneagent — 用一套命令管理 Agent CLI 的 Session（macOS/Linux）

  oneagent run --engine claude|codex|agy [--cwd DIR] [--model M] [--resume ID]
               [--name NAME] [--bin PATH] [--approval bypass] (TEXT | --prompt-file PATH)
  oneagent list
  oneagent show S
  oneagent read [--tail N] [--after CURSOR] S
  oneagent send S TEXT
  oneagent stop S

每个命令都接受 --json 和 --state-dir DIR，选项须写在位置参数之前。
以 - 开头的任务文本写在 -- 之后。
`

type options struct {
	state string
	json  bool
}

// Main runs the CLI and returns the process exit code.
func Main(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stdout, help)
		return 0
	}
	command, rest := args[0], args[1:]
	if command == "help" || command == "--help" || command == "-h" {
		fmt.Fprint(stdout, help)
		return 0
	}
	opts := &options{}
	var err error
	switch command {
	case "run":
		err = runCommand(rest, opts, stdout)
	case "list":
		err = listCommand(rest, opts, stdout)
	case "show":
		err = showCommand(rest, opts, stdout)
	case "read":
		err = readCommand(rest, opts, stdout)
	case "send":
		err = sendCommand(rest, opts, stdout)
	case "stop":
		err = stopCommand(rest, opts, stdout)
	case "__worker":
		err = workerCommand(rest, opts, stderr)
	default:
		err = fmt.Errorf("未知命令 %q；运行 oneagent help", command)
	}
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(stdout, help)
		return 0
	}
	if err != nil {
		if opts.json {
			_ = json.NewEncoder(stderr).Encode(map[string]string{"error": err.Error()})
		} else {
			fmt.Fprintln(stderr, "错误:", err)
		}
		return 1
	}
	return 0
}

func newFlags(name string, opts *options) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	fs.StringVar(&opts.state, "state-dir", "", "状态目录")
	fs.BoolVar(&opts.json, "json", false, "紧凑 JSON 输出")
	return fs
}

func output(value any, opts *options, stdout io.Writer) error {
	enc := json.NewEncoder(stdout)
	if !opts.json {
		enc.SetIndent("", "  ")
	}
	return enc.Encode(value)
}

// oneSession parses a command that takes only S and returns the state root and ID.
func oneSession(name string, args []string, opts *options) (string, string, error) {
	fs := newFlags(name, opts)
	if err := fs.Parse(args); err != nil {
		return "", "", err
	}
	if fs.NArg() != 1 {
		return "", "", fmt.Errorf("%s 需要且仅接受一个 Session ID", name)
	}
	root, err := stateDir(opts.state)
	return root, fs.Arg(0), err
}

func runCommand(args []string, opts *options, stdout io.Writer) error {
	fs := newFlags("run", opts)
	engineName := fs.String("engine", "", "claude|codex|agy")
	cwd := fs.String("cwd", "", "工作目录")
	model := fs.String("model", "", "模型")
	resume := fs.String("resume", "", "原生 Session ID")
	name := fs.String("name", "", "名称")
	bin := fs.String("bin", "", "CLI 二进制")
	approval := fs.String("approval", "bypass", "目前只支持 bypass")
	promptFile := fs.String("prompt-file", "", "任务文本文件")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *approval != "bypass" {
		return fmt.Errorf("暂不支持审批模式 %q，目前只有 bypass", *approval)
	}
	if _, err := engine.Lookup(*engineName); err != nil {
		return err
	}
	if strings.HasPrefix(*resume, "-") || strings.HasPrefix(*model, "-") {
		return errors.New("--resume 和 --model 不能以 - 开头")
	}
	prompt, err := readPrompt(fs.Args(), *promptFile)
	if err != nil {
		return err
	}
	dir, err := resolveDir(*cwd)
	if err != nil {
		return err
	}
	binary, err := resolveBinary(*engineName, *bin)
	if err != nil {
		return err
	}
	root, err := stateDir(opts.state)
	if err != nil {
		return err
	}
	if *resume != "" {
		if err = refuseLiveResume(root, *engineName, *resume); err != nil {
			return err
		}
	}
	machine, _ := os.Hostname()
	session := Session{
		Machine: machine, Origin: originManaged, Name: *name, Engine: *engineName,
		CWD: dir, Binary: binary, Model: *model, NativeID: *resume, ResumedFrom: *resume,
		Status: statusStarting, Queue: []string{prompt},
	}
	if err = createSession(root, &session); err != nil {
		return err
	}
	if err = spawnWorker(root, session.ID); err != nil {
		_, _ = update(root, session.ID, func(s *Session) error {
			s.Status, s.Error, s.Queue = statusFailed, err.Error(), nil
			return nil
		})
		return err
	}
	deadline := time.Now().Add(startWait)
	for time.Now().Before(deadline) {
		current, err := readSession(root, session.ID)
		if err != nil {
			return err
		}
		if current.Status != statusStarting {
			return output(current, opts, stdout)
		}
		time.Sleep(25 * time.Millisecond)
	}
	return fmt.Errorf("Session %s 未在 8 秒内就绪，请查看 show 和 worker.log", session.ID)
}

func readPrompt(args []string, file string) (string, error) {
	var prompt string
	switch {
	case file != "" && len(args) != 0:
		return "", errors.New("任务文本和 --prompt-file 只能选一个")
	case file != "":
		f, err := os.Open(file)
		if err != nil {
			return "", err
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, maxPrompt+1))
		if err != nil {
			return "", err
		}
		prompt = string(data)
	case len(args) == 1:
		prompt = args[0]
	default:
		return "", errors.New("需要且仅接受一段任务文本")
	}
	return prompt, checkText(prompt)
}

func checkText(text string) error {
	if strings.TrimSpace(text) == "" {
		return errors.New("文本不能为空")
	}
	if len(text) > maxPrompt || strings.ContainsRune(text, 0) {
		return errors.New("文本超过 1 MiB 或包含 NUL")
	}
	return nil
}

func resolveDir(path string) (string, error) {
	if path == "" {
		var err error
		if path, err = os.Getwd(); err != nil {
			return "", err
		}
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("cwd 必须是目录")
	}
	return path, nil
}

func resolveBinary(engineName, bin string) (string, error) {
	if bin == "" {
		bin = engineName
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		return "", fmt.Errorf("找不到 %s CLI（可用 --bin 指定）: %w", engineName, err)
	}
	return filepath.Abs(path)
}

// refuseLiveResume stops a second process from writing into a conversation that one
// of our workers is still running. Unmanaged sessions are checked once collection exists.
func refuseLiveResume(root, engineName, native string) error {
	sessions, err := allSessions(root)
	if err != nil {
		return err
	}
	for _, s := range sessions {
		if s.Engine == engineName && s.NativeID == native && (s.Status == statusWorking || s.Status == statusStarting) {
			return fmt.Errorf("原生 Session %s 正在 %s 中运行；用 send 追加任务", native, s.ID)
		}
	}
	return nil
}

func spawnWorker(root, id string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dir, err := sessionDir(root, id)
	if err != nil {
		return err
	}
	diagnostics, err := os.OpenFile(filepath.Join(dir, "worker.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer diagnostics.Close()
	cmd := exec.Command(exe, "__worker", "--state-dir", root, id)
	cmd.Stdout = diagnostics
	cmd.Stderr = diagnostics
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err = cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func workerCommand(args []string, opts *options, stderr io.Writer) error {
	root, id, err := oneSession("__worker", args, opts)
	if err != nil {
		return err
	}
	return runWorker(root, id, stderr)
}

func allSessions(root string) ([]Session, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	sessions := []Session{}
	for _, entry := range entries {
		if !validID.MatchString(entry.Name()) {
			continue
		}
		session, err := inspect(root, entry.Name())
		if err != nil {
			return nil, fmt.Errorf("读取 Session %s: %w", entry.Name(), err)
		}
		sessions = append(sessions, session)
	}
	sort.Slice(sessions, func(i, j int) bool { return sessions[i].Created.Before(sessions[j].Created) })
	return sessions, nil
}

func listCommand(args []string, opts *options, stdout io.Writer) error {
	fs := newFlags("list", opts)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("list 不接受位置参数")
	}
	root, err := stateDir(opts.state)
	if err != nil {
		return err
	}
	sessions, err := allSessions(root)
	if err != nil {
		return err
	}
	if opts.json {
		return output(sessions, opts, stdout)
	}
	table := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "ID\tENGINE\tSTATUS\tUPDATED\tNAME\tCWD")
	for _, s := range sessions {
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\n", s.ID, s.Engine, s.Status, s.Updated.Local().Format("01-02 15:04"), s.Name, s.CWD)
	}
	return table.Flush()
}

func showCommand(args []string, opts *options, stdout io.Writer) error {
	root, id, err := oneSession("show", args, opts)
	if err != nil {
		return err
	}
	session, err := inspect(root, id)
	if err != nil {
		return err
	}
	return output(session, opts, stdout)
}

func readCommand(args []string, opts *options, stdout io.Writer) error {
	fs := newFlags("read", opts)
	tail := fs.Int("tail", 0, "只看最后 N 条")
	after := fs.Int64("after", 0, "从上次的 next_cursor 继续")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("read 需要且仅接受一个 Session ID")
	}
	root, err := stateDir(opts.state)
	if err != nil {
		return err
	}
	id := fs.Arg(0)
	session, err := inspect(root, id)
	if err != nil {
		return err
	}
	dir, err := sessionDir(root, id)
	if err != nil {
		return err
	}
	events, next, err := readEvents(filepath.Join(dir, "events.jsonl"), *after, *tail)
	if err != nil {
		return err
	}
	if opts.json {
		return output(transcript{Session: id, Status: session.Status, Events: events, Next: next}, opts, stdout)
	}
	for _, event := range events {
		text := event.Text
		switch event.Type {
		case "tool_use":
			text = event.Tool + " " + string(event.Input)
		case "tool_result":
			text = event.Output
		}
		fmt.Fprintf(stdout, "[%s] %s\n", event.Type, text)
	}
	fmt.Fprintf(stdout, "-- status=%s next_cursor=%d\n", session.Status, next)
	return nil
}

func sendCommand(args []string, opts *options, stdout io.Writer) error {
	fs := newFlags("send", opts)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 2 {
		return errors.New("用法: send S TEXT")
	}
	id, text := fs.Arg(0), fs.Arg(1)
	if err := checkText(text); err != nil {
		return err
	}
	root, err := stateDir(opts.state)
	if err != nil {
		return err
	}
	session, err := readSession(root, id)
	if err != nil {
		return err
	}
	if session.Status == statusStopped {
		return errors.New("Session 已停止；用 run --resume 开新 Session 继续这段对话")
	}
	mode := ""
	if resp, err := request(root, id, message{Type: "input", Text: text}); err == nil {
		mode = resp.Mode
	}
	if mode == "" {
		// No worker is running, or the one we reached is exiting. A new worker
		// waits for the old one's lock, then drains the queue.
		if _, err = update(root, id, func(s *Session) error {
			if s.Status == statusStopped {
				return errors.New("Session 已停止")
			}
			s.Queue = append(s.Queue, text)
			s.Status = statusStarting
			s.Error = ""
			return nil
		}); err != nil {
			return err
		}
		if err = spawnWorker(root, id); err != nil {
			return err
		}
		mode = "started"
	}
	return output(map[string]string{"id": id, "mode": mode}, opts, stdout)
}

func stopCommand(args []string, opts *options, stdout io.Writer) error {
	root, id, err := oneSession("stop", args, opts)
	if err != nil {
		return err
	}
	session, err := readSession(root, id)
	if err != nil {
		return err
	}
	if session.Status == statusStopped {
		return output(session, opts, stdout)
	}
	resp, err := request(root, id, message{Type: "stop"})
	if err == nil && resp.Session != nil && resp.Session.Status == statusStopped {
		return output(*resp.Session, opts, stdout)
	}
	dir, dirErr := sessionDir(root, id)
	if dirErr != nil {
		return dirErr
	}
	if workerLive(dir) {
		if err == nil {
			err = errors.New("worker 未返回状态")
		}
		return fmt.Errorf("无法联系运行中的 worker: %w", err)
	}
	// No worker is alive, but its CLI may be.
	if session, err = readSession(root, id); err != nil {
		return err
	}
	if session.Active != nil {
		session.Active.Proc.Kill()
	}
	session, err = update(root, id, func(s *Session) error {
		s.Status, s.Error, s.Queue, s.Active = statusStopped, "", nil, nil
		return nil
	})
	if err != nil {
		return err
	}
	return output(session, opts, stdout)
}
