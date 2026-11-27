package view

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
)

type sessionTerminal struct {
	cwd    string
	remote bool
	cancel context.CancelFunc
	term   *terminal.Terminal
	err    error
}

func (a *App) toggleTerminal() {
	key, s := a.selected, a.detail.Session
	if a.terminals[key] != nil {
		a.closeTerminal(key)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	pane := &sessionTerminal{cwd: s.CWD, remote: s.Remote, cancel: cancel}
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
	opts := terminal.Options{Dir: pane.cwd}
	if pane.remote {
		ctx, cancel := context.WithTimeout(ctx, sendTimeout)
		defer cancel()
		cmd, err := a.src.AttachCommand(ctx, key)
		if err != nil {
			return nil, err
		}
		if len(cmd.Args) == 0 {
			return nil, fmt.Errorf("没有可用的远程终端命令")
		}
		opts.Dir, opts.Command = cmd.Dir, cmd.Args
		opts.NoClipboardWrite = true
	} else {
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
	ui.Divider(c)
	ui.Column(c).FillWidth().Height(min(244, height*0.32)).Shrink(0).Clip().Background(t.Surface).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Padding(4, 10).Children(func() {
			ui.Icon(c, terminalMark).Size(13, 13).TextColor(t.TextMuted)
			ui.Text(c, pane.cwd).FontSize(11).SingleLine().Grow(1).MinWidth(0).Tooltip(pane.cwd)
			if !pane.remote && ui.Button(c, "外部终端接管").Padding(3, 7).FontSize(11).Clicked() {
				a.openExternalTerminal()
			}
			if ui.Button(c, "关闭终端").Padding(3, 7).FontSize(11).Clicked() {
				a.closeTerminal(key)
			}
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
