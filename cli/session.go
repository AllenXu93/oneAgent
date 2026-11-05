//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// sessionCommand runs the commands that act on one session or list them.
func sessionCommand(args []string, opts *options, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return flag.ErrHelp
	}
	name, rest := args[0], args[1:]
	switch name {
	case "list":
		return listCommand(rest, opts, stdout, stderr)
	case "show":
		return showCommand(rest, opts, stdout, stderr)
	case "read":
		return readCommand(rest, opts, stdout, stderr)
	case "follow":
		return followCommand(rest, opts, stdout)
	case "wait":
		return waitCommand(rest, opts, stdout)
	case "send":
		return sendCommand(rest, opts, stdout)
	case "set":
		return setCommand(rest, opts, stdout)
	case "compact":
		return compactCommand(rest, opts, stdout)
	case "stop":
		return stopCommand(rest, opts, stdout)
	}
	return fmt.Errorf("未知命令 session %q；运行 oneagent help", name)
}

func newCommand(args []string, opts *options, stdout io.Writer) error {
	fs := newFlags("new", opts)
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
	prompt, err := readPrompt(fs.Args(), *promptFile)
	if err != nil {
		return err
	}
	params := session.RunParams{
		Engine: *engineName, CWD: *cwd, Model: *model, Effort: *effort, Resume: *resume,
		Name: *name, Bin: *bin, Prompt: prompt, Force: *force,
	}
	if *machine != "" {
		if err = params.Validate(); err != nil {
			return err
		}
		if *bin != "" {
			return errors.New("--machine 不能和 --bin 一起用：对方只运行自己 PATH 上的 CLI")
		}
		if !filepath.IsAbs(*cwd) {
			return errors.New("--machine 需要 --cwd，且必须是对方机器上的绝对路径")
		}
		command := store.Command{Kind: "run", Engine: *engineName, CWD: *cwd, Model: *model, Effort: *effort, Resume: *resume, Force: *force, Name: *name, Prompt: prompt} // Kind 是跨机器协议，仍是 run
		if opts.json {
			return dispatch(*machine, command, opts, stdout)
		}
		var started session.Session
		if err := dispatchValue(*machine, command, opts, &started); err != nil {
			return err
		}
		fmt.Fprintln(stdout, started.ID)
		return nil
	}
	manager, err := newManager(opts, true)
	if err != nil {
		return err
	}
	started, err := manager.Run(context.Background(), params)
	if err != nil {
		return err
	}
	// new only launches: the text output is the id, so it can be used as
	// id=$(oneagent new ...). Progress and results have their own commands.
	if opts.json {
		return output(started, opts, stdout)
	}
	fmt.Fprintln(stdout, started.ID)
	return nil
}

func readPrompt(args []string, file string) (string, error) {
	switch {
	case file != "" && len(args) != 0:
		return "", errors.New("任务文本和 --prompt-file 只能选一个")
	case file != "":
		f, err := os.Open(file)
		if err != nil {
			return "", err
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, session.MaxText+1))
		return string(data), err
	case len(args) == 1:
		return args[0], nil
	}
	return "", errors.New("需要且仅接受一段任务文本")
}

func listCommand(args []string, opts *options, stdout, stderr io.Writer) error {
	fs := newFlags("session list", opts)
	all := fs.Bool("all", false, "加上本机采集到的 session")
	remote := fs.Bool("remote", false, "查数据库")
	machine := fs.String("machine", "", "只看这台机器（配合 --remote）")
	limit := fs.Int("limit", 100, "最多多少条（配合 --all 或 --remote）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("list 不接受位置参数")
	}
	if *machine != "" && !*remote {
		return errors.New("--machine 需要配合 --remote")
	}
	if *all && *remote {
		return errors.New("--all 和 --remote 只能选一个")
	}
	if *all {
		return listAll(*limit, opts, stdout, stderr)
	}
	if *remote {
		return listRemote(*machine, *limit, opts, stdout)
	}
	manager, err := newManager(opts, false)
	if err != nil {
		return err
	}
	sessions, err := manager.List(context.Background())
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

func showCommand(args []string, opts *options, stdout, stderr io.Writer) error {
	fs := newFlags("session show", opts)
	remote := fs.Bool("remote", false, "查数据库，S 写成 machine:engine:native_id")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("show 需要且仅接受一个 Session ID")
	}
	if *remote {
		return showRemote(fs.Arg(0), opts, stdout)
	}
	if store.IsLocalRef(fs.Arg(0)) {
		return showLocal(fs.Arg(0), opts, stdout, stderr)
	}
	manager, err := newManager(opts, false)
	if err != nil {
		return err
	}
	found, err := manager.Get(context.Background(), fs.Arg(0))
	if err != nil {
		return err
	}
	return printSession(found, opts, stdout)
}

func readCommand(args []string, opts *options, stdout, stderr io.Writer) error {
	fs := newFlags("session read", opts)
	tail := fs.Int("tail", 0, "只看最后 N 条")
	after := fs.Int64("after", 0, "从上次的 next_cursor 继续")
	remote := fs.Bool("remote", false, "查数据库，S 写成 machine:engine:native_id")
	chat := fs.Bool("chat", false, "只看对话")
	full := fs.Bool("full", false, "所有已存内容，含 thinking 和工具的输入输出")
	raw := fs.Bool("raw", false, "JSON 输出原始事件")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("read 需要且仅接受一个 Session ID")
	}
	if *chat && *full {
		return errors.New("--chat 和 --full 只能选一个")
	}
	if *raw && !opts.json {
		return errors.New("--raw 需要和 --json 一起用")
	}
	view := session.ViewDefault
	switch {
	case *chat:
		view = session.ViewChat
	case *full:
		view = session.ViewFull
	}
	if *remote {
		return readRemote(fs.Arg(0), *after, *tail, view, opts, stdout)
	}
	if store.IsLocalRef(fs.Arg(0)) {
		return readLocal(fs.Arg(0), *after, *tail, view, opts, stdout, stderr)
	}
	manager, err := newManager(opts, false)
	if err != nil {
		return err
	}
	got, err := manager.Read(context.Background(), session.ReadParams{ID: fs.Arg(0), After: *after, Tail: *tail, View: view, Raw: *raw})
	if err != nil {
		return err
	}
	return printTranscript(got, view, opts, stdout)
}

func sendCommand(args []string, opts *options, stdout io.Writer) error {
	fs := newFlags("session send", opts)
	machine := fs.String("machine", "", "在这台机器上执行")
	model := fs.String("model", "", "从这条消息起换模型")
	effort := fs.String("effort", "", "从这条消息起换思考强度")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 2 {
		return errors.New("用法: send [--model M] [--effort X] S TEXT")
	}
	params := session.SendParams{ID: fs.Arg(0), Text: fs.Arg(1), Model: *model, Effort: *effort}
	if err := params.Validate(); err != nil {
		return err
	}
	if *machine != "" {
		command := store.Command{Kind: "send", ID: params.ID, Text: params.Text, Model: *model, Effort: *effort}
		if opts.json {
			return dispatch(*machine, command, opts, stdout)
		}
		var sent session.SendResult
		if err := dispatchValue(*machine, command, opts, &sent); err != nil {
			return err
		}
		return printReceipt(params.ID, sent.Mode, opts, stdout, sent)
	}
	manager, err := newManager(opts, false)
	if err != nil {
		return err
	}
	sent, err := manager.Send(context.Background(), params)
	if err != nil {
		return err
	}
	return printReceipt(sent.ID, sent.Mode, opts, stdout, sent)
}

func setCommand(args []string, opts *options, stdout io.Writer) error {
	fs := newFlags("session set", opts)
	model := fs.String("model", "", "下一轮起用的模型")
	effort := fs.String("effort", "", "下一轮起用的思考强度")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("用法: set [--model M] [--effort X] S")
	}
	manager, err := newManager(opts, false)
	if err != nil {
		return err
	}
	changed, err := manager.Set(context.Background(), session.SetParams{ID: fs.Arg(0), Model: *model, Effort: *effort})
	if err != nil {
		return err
	}
	return printSession(changed, opts, stdout)
}

func compactCommand(args []string, opts *options, stdout io.Writer) error {
	fs := newFlags("session compact", opts)
	machine := fs.String("machine", "", "在这台机器上执行")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("compact 需要且仅接受一个 Session ID")
	}
	id := fs.Arg(0)
	if *machine != "" {
		return dispatch(*machine, store.Command{Kind: "compact", ID: id}, opts, stdout)
	}
	manager, err := newManager(opts, false)
	if err != nil {
		return err
	}
	queued, err := manager.Compact(context.Background(), id)
	if err != nil {
		return err
	}
	return printReceipt(queued.ID, queued.Mode, opts, stdout, queued)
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
		return dispatch(*machine, store.Command{Kind: "stop", ID: id}, opts, stdout)
	}
	manager, err := newManager(opts, false)
	if err != nil {
		return err
	}
	stopped, err := manager.Stop(context.Background(), id)
	if err != nil {
		return err
	}
	return printSession(stopped, opts, stdout)
}

// printSession shows one session as labeled lines. --json gives the whole structure.
func printSession(s session.Session, opts *options, stdout io.Writer) error {
	if opts.json {
		return output(s, opts, stdout)
	}
	table := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	line := func(label, value string) {
		if value != "" {
			fmt.Fprintf(table, "%s\t%s\n", label, value)
		}
	}
	line("id", s.ID)
	line("name", s.Name)
	line("engine", s.Engine)
	line("status", s.Status)
	line("cwd", s.CWD)
	line("model", firstNonEmpty(s.ModelUsed, s.Model))
	line("effort", firstNonEmpty(s.EffortUsed, s.Effort))
	if s.Model != "" && s.ModelUsed != "" && s.Model != s.ModelUsed {
		line("model_set", s.Model)
	}
	if s.Effort != "" && s.EffortUsed != "" && s.Effort != s.EffortUsed {
		line("effort_next", s.Effort)
	}
	line("native_id", s.NativeID)
	line("turns", strconv.Itoa(s.Turns))
	if len(s.Queue) > 0 {
		line("queued", strconv.Itoa(len(s.Queue)))
	}
	return table.Flush()
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// printReceipt says what happened to a message: steered, queued or started.
func printReceipt(id, mode string, opts *options, stdout io.Writer, value any) error {
	if opts.json {
		return output(value, opts, stdout)
	}
	_, err := fmt.Fprintln(stdout, id, mode)
	return err
}
