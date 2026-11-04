//go:build darwin || linux

// Package cli implements the oneagent commands and the per-session worker.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/AllenXu93/oneAgent/collect"
	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

const (
	maxPrompt = 1 << 20
	startWait = 8 * time.Second
	// remoteWait bounds a query or a command sent to another machine.
	remoteWait = 30 * time.Second
	// resumeQuietPeriod is how long a session file must be still before we assume
	// no other process is writing to it.
	resumeQuietPeriod = 2 * time.Minute
)

const helpFormat = `oneagent — 用一套命令管理 Agent CLI 的 Session（macOS/Linux）

  oneagent run --engine %s [--cwd DIR] [--model M] [--effort E] [--resume ID [--force]]
               [--name NAME] [--bin PATH] [--approval bypass] (TEXT | --prompt-file PATH)

  oneagent session list [--remote [--machine M] [--limit N]]
  oneagent session show [--remote] S
  oneagent session read [--remote] [--tail N] [--after CURSOR] S
  oneagent session send [--machine M] S TEXT
  oneagent session stop [--machine M] S

  oneagent daemon
  oneagent version

--effort 是统一的思考强度：low、medium、high、xhigh、max，不写就用 CLI 的默认值。
Codex 没有 max，会按 xhigh 运行。
--remote 查共享数据库，S 写成 machine:engine:native_id。
--machine 让那台机器的 daemon 执行命令，S 是 managed_id；run 必须带 --cwd，不能用 --bin。

每个命令都接受 --json、--state-dir DIR 和 --config PATH，选项须写在位置参数之前。
以 - 开头的任务文本写在 -- 之后。
`

func help() string {
	return fmt.Sprintf(helpFormat, strings.Join(engine.IDs(), "|"))
}

type options struct {
	state  string
	config string
	json   bool
}

// SelfArgs is what comes before a command when this program runs itself. A host that
// embeds oneagent as a subcommand sets it once at startup, for example to
// []string{"session"} when it passes "myhost session ..." to Main.
var SelfArgs []string

func selfArgs(args ...string) []string {
	return append(append([]string{}, SelfArgs...), args...)
}

// Main runs the CLI and returns the process exit code. A host calls it with the
// arguments after its own subcommand.
func Main(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stdout, help())
		return 0
	}
	command, rest := args[0], args[1:]
	if command == "help" || command == "--help" || command == "-h" {
		fmt.Fprint(stdout, help())
		return 0
	}
	opts := &options{}
	var err error
	switch command {
	case "run":
		err = runCommand(rest, opts, stdout)
	case "session":
		err = sessionCommand(rest, opts, stdout)
	case "daemon":
		err = daemonCommand(rest, opts, stderr)
	case "version":
		fmt.Fprintln(stdout, version())
	case "__worker":
		err = workerCommand(rest, opts, stderr)
	default:
		err = fmt.Errorf("未知命令 %q；运行 oneagent help", command)
	}
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(stdout, help())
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

// sessionCommand runs the commands that act on one session or list them.
func sessionCommand(args []string, opts *options, stdout io.Writer) error {
	if len(args) == 0 {
		return flag.ErrHelp
	}
	name, rest := args[0], args[1:]
	switch name {
	case "list":
		return listCommand(rest, opts, stdout)
	case "show":
		return showCommand(rest, opts, stdout)
	case "read":
		return readCommand(rest, opts, stdout)
	case "send":
		return sendCommand(rest, opts, stdout)
	case "stop":
		return stopCommand(rest, opts, stdout)
	}
	return fmt.Errorf("未知命令 session %q；运行 oneagent help", name)
}

func newFlags(name string, opts *options) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	fs.StringVar(&opts.state, "state-dir", "", "状态目录")
	fs.StringVar(&opts.config, "config", "", "配置文件")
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

func runCommand(args []string, opts *options, stdout io.Writer) error {
	fs := newFlags("run", opts)
	engineName := fs.String("engine", "", strings.Join(engine.IDs(), "|"))
	cwd := fs.String("cwd", "", "工作目录")
	model := fs.String("model", "", "模型")
	effort := fs.String("effort", "", "思考强度")
	resume := fs.String("resume", "", "原生 Session ID")
	name := fs.String("name", "", "名称")
	bin := fs.String("bin", "", "CLI 二进制")
	approval := fs.String("approval", "bypass", "目前只支持 bypass")
	promptFile := fs.String("prompt-file", "", "任务文本文件")
	machine := fs.String("machine", "", "在这台机器上运行")
	force := fs.Bool("force", false, "即使原生 Session 刚有写入也继续")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *approval != "bypass" {
		return fmt.Errorf("暂不支持审批模式 %q，目前只有 bypass", *approval)
	}
	if _, err := engine.Lookup(*engineName); err != nil {
		return err
	}
	if !engine.ValidEffort(*effort) {
		return fmt.Errorf("不支持的思考强度 %q，可选 %s", *effort, strings.Join(engine.Efforts, "、"))
	}
	if strings.HasPrefix(*resume, "-") || strings.HasPrefix(*model, "-") {
		return errors.New("--resume 和 --model 不能以 - 开头")
	}
	prompt, err := readPrompt(fs.Args(), *promptFile)
	if err != nil {
		return err
	}
	if *machine != "" {
		if *bin != "" {
			return errors.New("--machine 不能和 --bin 一起用：对方只运行自己 PATH 上的 CLI")
		}
		if !filepath.IsAbs(*cwd) {
			return errors.New("--machine 需要 --cwd，且必须是对方机器上的绝对路径")
		}
		return dispatch(*machine, remoteCommand{Kind: "run", Engine: *engineName, CWD: *cwd, Model: *model, Effort: *effort, Resume: *resume, Force: *force, Name: *name, Prompt: prompt}, opts, stdout)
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
	cfg, err := config.Load(opts.config)
	if err != nil {
		return err
	}
	if *resume != "" {
		if err = refuseLiveResume(root, cfg, *engineName, *resume, *force); err != nil {
			return err
		}
	}
	session := Session{
		Machine: cfg.Machine, Origin: originManaged, Name: *name, Engine: *engineName,
		CWD: dir, Binary: binary, Model: *model, Effort: *effort, NativeID: *resume, ResumedFrom: *resume,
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
	driver, err := engine.Lookup(engineName)
	if err != nil {
		return "", err
	}
	return engine.Binary(driver, bin)
}

// refuseLiveResume stops a second process from writing into a conversation that is
// still running. One of our workers is certain and cannot be overridden. A session
// started by hand can only be guessed at from how recently its file changed.
func refuseLiveResume(root string, cfg config.Config, engineName, native string, force bool) error {
	sessions, err := allSessions(root)
	if err != nil {
		return err
	}
	for _, s := range sessions {
		if s.Engine != engineName || s.NativeID != native {
			continue
		}
		if s.Status == statusWorking || s.Status == statusStarting {
			return fmt.Errorf("原生 Session %s 正在 %s 中运行；用 send 追加任务", native, s.ID)
		}
		// Our own session has finished, so a recent write means nothing.
		return nil
	}
	if force {
		return nil
	}
	sources, err := collect.Discover(cfg)
	if err != nil {
		return err
	}
	for _, source := range sources {
		if source.Engine != engineName || source.NativeID != native {
			continue
		}
		info, err := os.Stat(source.Path)
		if err == nil && time.Since(info.ModTime()) < resumeQuietPeriod {
			return fmt.Errorf("原生 Session %s 在 %v 内有写入，可能仍在别处运行；确认后加 --force", native, resumeQuietPeriod)
		}
	}
	return nil
}

func version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "oneagent unknown"
	}
	text := "oneagent " + info.Main.Version
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" {
			text += " " + setting.Value
		}
	}
	return text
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
	cmd := exec.Command(exe, selfArgs("__worker", "--state-dir", root, id)...)
	cmd.Stdout = diagnostics
	cmd.Stderr = diagnostics
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err = cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func workerCommand(args []string, opts *options, stderr io.Writer) error {
	fs := newFlags("__worker", opts)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("__worker 需要一个 Session ID")
	}
	root, err := stateDir(opts.state)
	if err != nil {
		return err
	}
	return runWorker(root, fs.Arg(0), stderr)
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
	fs := newFlags("session list", opts)
	remote := fs.Bool("remote", false, "查数据库")
	machine := fs.String("machine", "", "只看这台机器（配合 --remote）")
	limit := fs.Int("limit", 100, "最多多少条（配合 --remote）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("list 不接受位置参数")
	}
	if *machine != "" && !*remote {
		return errors.New("--machine 需要配合 --remote")
	}
	if *remote {
		return listRemote(*machine, *limit, opts, stdout)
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
	fs := newFlags("session show", opts)
	remote := fs.Bool("remote", false, "查数据库，S 写成 machine:engine:native_id")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("show 需要且仅接受一个 Session ID")
	}
	if *remote {
		ref, err := store.ParseRef(fs.Arg(0))
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), remoteWait)
		defer cancel()
		db, _, err := openStore(ctx, opts)
		if err != nil {
			return err
		}
		defer db.Close()
		session, err := db.GetSession(ctx, ref)
		if err != nil {
			return err
		}
		return output(session, opts, stdout)
	}
	root, err := stateDir(opts.state)
	if err != nil {
		return err
	}
	session, err := inspect(root, fs.Arg(0))
	if err != nil {
		return err
	}
	return output(session, opts, stdout)
}

func readCommand(args []string, opts *options, stdout io.Writer) error {
	fs := newFlags("session read", opts)
	tail := fs.Int("tail", 0, "只看最后 N 条")
	after := fs.Int64("after", 0, "从上次的 next_cursor 继续")
	remote := fs.Bool("remote", false, "查数据库，S 写成 machine:engine:native_id")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("read 需要且仅接受一个 Session ID")
	}
	id := fs.Arg(0)
	if *remote {
		ref, err := store.ParseRef(id)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), remoteWait)
		defer cancel()
		db, _, err := openStore(ctx, opts)
		if err != nil {
			return err
		}
		defer db.Close()
		got, err := remoteTranscript(ctx, db, ref, *after, *tail)
		if err != nil {
			return err
		}
		return printTranscript(got, opts, stdout)
	}
	root, err := stateDir(opts.state)
	if err != nil {
		return err
	}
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
	return printTranscript(transcript{Session: id, Status: session.Status, Events: events, Next: next}, opts, stdout)
}

func listRemote(machine string, limit int, opts *options, stdout io.Writer) error {
	ctx, cancel := context.WithTimeout(context.Background(), remoteWait)
	defer cancel()
	db, _, err := openStore(ctx, opts)
	if err != nil {
		return err
	}
	defer db.Close()
	sessions, err := db.ListSessions(ctx, machine, limit)
	if err != nil {
		return err
	}
	if opts.json {
		return output(sessions, opts, stdout)
	}
	table := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "ADDRESS\tSTATUS\tUPDATED\tMANAGED\tCWD\tTITLE")
	for _, s := range sessions {
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\n", s.Address, s.Status, s.Updated.Local().Format("01-02 15:04"), s.ManagedID, s.CWD, s.Title)
	}
	return table.Flush()
}

func sendCommand(args []string, opts *options, stdout io.Writer) error {
	fs := newFlags("session send", opts)
	machine := fs.String("machine", "", "在这台机器上执行")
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
	if *machine != "" {
		return dispatch(*machine, remoteCommand{Kind: "send", ID: id, Text: text}, opts, stdout)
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
	fs := newFlags("session stop", opts)
	machine := fs.String("machine", "", "在这台机器上执行")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("stop 需要且仅接受一个 Session ID")
	}
	id := fs.Arg(0)
	if *machine != "" {
		return dispatch(*machine, remoteCommand{Kind: "stop", ID: id}, opts, stdout)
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
