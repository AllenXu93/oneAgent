//go:build darwin || linux

// Package cli is the oneagent command line: it parses flags, calls the session, fleet
// and daemon packages, and prints what they return. It holds no logic of its own, so
// anything a command can do, a program can do by calling those packages.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"runtime/debug"
	"strings"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

const helpFormat = `oneagent — 用一套命令管理 Agent CLI 的 Session（macOS/Linux）

  oneagent new --engine %s [--cwd DIR] [--model M] [--effort E] [--resume ID [--force]]
               [--name NAME] [--bin PATH] [--approval bypass] (TEXT | --prompt-file PATH)

  oneagent session list [--all | --remote [--machine M]] [--limit N]
  oneagent session show [--remote] S
  oneagent session read [--remote] [--tail N] [--after CURSOR] [--chat | --full] [--json [--raw]] S
  oneagent session follow [--all | --after CURSOR] [--chat | --full] [--json [--raw]] [--timeout 5m] S
  oneagent session wait [--timeout 5m] S
  oneagent session send [--machine M] [--model M] [--effort E] S TEXT
  oneagent session set [--model M] [--effort E] S
  oneagent session compact [--machine M] S
  oneagent session stop [--machine M] S

  oneagent cli list [--all] [--check] [--remote --machine M]
  oneagent cli install [--dry-run] NAME
  oneagent cli upgrade [--dry-run] [NAME]
  oneagent cli models NAME
  oneagent cli usage [NAME]

  oneagent daemon
  oneagent sync
  oneagent version

read 和 follow 默认给每条消息的预览（12 行或 800 字符）；--full 不裁剪并显示 thinking 和工具的输入输出。
follow 默认从最后一条用户消息开始，--all 从头；--json 输出视图 JSON，--json --raw 输出原始事件。
--effort 是统一的思考强度：off、minimal、low、medium、high、xhigh、max，不写就用 CLI 的默认值。
CLI 不支持的档位向下取最近的，没有更低的就向上取；off 不支持就报错。Codex 没有 max，会按 xhigh 运行。
compact 把压缩排在这一轮之后，结果写在 transcript 的 notice 事件里。
set 和 send 带 --model 或 --effort 时，从下一轮起生效；send 带它们时不会注入正在运行的这一轮，回执是 queued。
list --all 在托管的 session 之外，加上本机采集到的 session；没有 daemon 在运行时，先采集一次。
show 和 read 的 S 写成 engine:native_id，就读本机采集到的 session。
--remote 查共享数据库，S 写成 machine:engine:native_id。
daemon 没有 [database] 时只同步到本地库；有就再上传，连不上时持续重试。sync 只跑一次采集和上传。
--machine 让那台机器的 daemon 执行命令，S 是 managed_id；new 必须带 --cwd，不能用 --bin。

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
// []string{"agent"} when it passes "myhost agent ..." to Main.
var SelfArgs []string

// OpenStore connects to the shared database for the daemon, --remote and --machine.
// The oneagent command sets it to Postgres. Keeping this a variable means a host that
// embeds this package does not link a database driver.
var OpenStore func(ctx context.Context, url string) (store.Store, error)

func selfArgs(args ...string) []string {
	return append(append([]string{}, SelfArgs...), args...)
}

// newManager opens the state directory. Only run needs the config file.
func newManager(opts *options, withConfig bool) (*session.Manager, error) {
	managerOptions := session.Options{StateDir: opts.state, WorkerArgs: selfArgs("__worker")}
	if withConfig {
		cfg, err := config.Load(opts.config)
		if err != nil {
			return nil, err
		}
		managerOptions.Config = cfg
	}
	return session.NewManager(managerOptions)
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
	case "new":
		err = newCommand(rest, opts, stdout)
	case "session":
		err = sessionCommand(rest, opts, stdout, stderr)
	case "cli":
		err = cliCommand(rest, opts, stdout, stderr)
	case "daemon":
		err = daemonCommand(rest, opts, stderr)
	case "sync":
		err = syncCommand(rest, opts, stdout, stderr)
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
		var status exitStatus
		if errors.As(err, &status) {
			if status.msg != "" {
				fmt.Fprintln(stderr, "错误:", status.msg)
			}
			return status.code
		}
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
