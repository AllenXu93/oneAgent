package view

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
)

// sessionTerminal is the pane under the conversation. It is one of two
// things: a plain shell in the session's directory, or the session's own CLI
// attached to the conversation so the user can take over interactively.
type sessionTerminal struct {
	cwd    string
	remote bool
	attach bool
	cancel context.CancelFunc
	term   *terminal.Terminal
	err    error
}

// toggleTerminal is the keyboard and test path: close the open pane, or open
// the session's default terminal — a shell in its directory locally, the CLI
// attach remotely, where a plain shell is not available.
func (a *App) toggleTerminal() {
	if a.terminals[a.selected] != nil {
		a.closeTerminal(a.selected)
		return
	}
	kind := "shell"
	if a.detail != nil && a.detail.Session.Remote {
		kind = "attach"
	}
	a.openTerminal(kind)
}

// openTerminal starts the pane's terminal: "shell" is a plain shell in the
// session's directory, "attach" hands the terminal to the session's own CLI.
func (a *App) openTerminal(kind string) {
	key, s := a.selected, a.detail.Session
	if a.terminals[key] != nil {
		a.closeTerminal(key)
	}
	ctx, cancel := context.WithCancel(context.Background())
	pane := &sessionTerminal{cwd: s.CWD, remote: s.Remote, attach: kind == "attach", cancel: cancel}
	if a.terminals == nil {
		a.terminals = map[string]*sessionTerminal{}
	}
	a.terminals[key] = pane
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		term, err := a.startTerminal(ctx, key, pane)
		if term != nil {
			context.AfterFunc(ctx, func() { _ = term.Close() })
		}
		a.onMain(func() {
			if a.terminals[key] == pane {
				pane.term, pane.err = term, err
			}
		})
	}()
}

func (a *App) startTerminal(ctx context.Context, key string, pane *sessionTerminal) (*terminal.Terminal, error) {
	opts := terminal.Options{}
	if pane.attach {
		if pane.remote {
			// The daemon builds the remote attach over the gateway, which can
			// hang on a dead connection; bound it like a send.
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, sendTimeout)
			defer cancel()
		}
		cmd, err := a.src.AttachCommand(ctx, key)
		if err != nil {
			return nil, err
		}
		if len(cmd.Args) == 0 {
			return nil, fmt.Errorf("没有可用的终端接管命令")
		}
		opts.Dir, opts.Command = cmd.Dir, cmd.Args
		if pane.remote {
			opts.NoClipboardWrite = true
		}
	} else {
		if pane.remote {
			return nil, fmt.Errorf("远程会话只支持接管 CLI")
		}
		if !filepath.IsAbs(pane.cwd) {
			return nil, fmt.Errorf("此会话没有可用的工作目录")
		}
		info, err := os.Stat(pane.cwd)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%s 不是目录", pane.cwd)
		}
		opts.Dir = pane.cwd
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return terminal.New(opts)
}

func (a *App) terminalPanel(c *ui.Context) {
	key := a.selected
	pane := a.terminals[key]
	if pane == nil {
		return
	}
	t := c.Theme()
	_, height := c.Size()
	ui.Column(c).FillWidth().Height(min(244, height*0.32)).Shrink(0).Clip().Background(t.Surface).Children(func() {
		panelIcon := func(mark *ui.SVG, tip string, onClick func()) {
			btn := ui.Row(c).Size(22, 22).Justify(ui.Center).AlignItems(ui.Center).
				Radius(6).Tooltip(tip).Label(tip)
			if btn.Hovered() {
				btn.Background(t.SurfaceHover)
			}
			btn.Children(func() {
				ui.Icon(c, mark).Size(11, 11).TextColor(t.TextMuted)
			})
			if btn.Clicked() {
				onClick()
			}
		}
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Padding(4, 10).Children(func() {
			ui.Icon(c, terminalMark).Size(13, 13).TextColor(t.TextMuted)
			label := "目录终端"
			if pane.attach {
				label = "接管 CLI"
			}
			ui.Text(c, label).FontSize(11).TextColor(t.TextMuted)
			ui.Text(c, pane.cwd).FontSize(11).SingleLine().Grow(1).MinWidth(0).Tooltip(pane.cwd)
			panelIcon(externalMark, "在外部终端打开", func() {
				if pane.attach {
					a.openExternalTerminal()
				} else {
					a.openExternalShell(pane.cwd)
				}
			})
			panelIcon(xMark, "关闭终端", func() {
				a.closeTerminal(key)
			})
		})
		if a.terminals[key] != pane {
			return
		}
		switch {
		case pane.err != nil:
			ui.Text(c, "无法打开终端 · "+pane.err.Error()).FontSize(12).TextColor(t.Danger).Padding(8, 12)
		case pane.term == nil:
			ui.Text(c, "正在打开终端…").FontSize(12).TextColor(t.TextMuted).Padding(8, 12)
		default:
			terminal.View(c, pane.term).FillWidth().Grow(1).MinHeight(0)
		}
	})
}

// openExternalShell hands the directory terminal's working directory to an
// external terminal window running the user's shell, mirroring what the pane
// itself runs.
func (a *App) openExternalShell(cwd string) {
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/zsh"
	}
	a.sendErr = ""
	a.receipt = "正在打开终端…"
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		err := engine.OpenInTerminal(cwd, shell, nil)
		a.onMain(func() {
			a.receipt = ""
			if err != nil {
				a.sendErr = "无法打开终端: " + err.Error()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

func (a *App) closeTerminal(key string) {
	pane := a.terminals[key]
	delete(a.terminals, key)
	pane.cancel()
}

func (a *App) closeTerminals() {
	for key := range a.terminals {
		a.closeTerminal(key)
	}
}
