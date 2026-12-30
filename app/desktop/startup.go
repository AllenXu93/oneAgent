package main

import (
	"context"
	"errors"
	"net/url"
	"os"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/view"
	"github.com/AllenXu93/oneAgent/daemonclient"
	"github.com/AllenXu93/oneAgent/internal/testwait"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// Keep the real window while the daemon starts. Only attach the session
// feeds after the connection and desktop preferences are both ready.
type desktopStartup struct {
	app          *view.App
	notification string
	failure      error
	retry        func()
}

func (d *desktopStartup) notificationClick(id string) {
	if d.app != nil {
		d.app.NotificationClick(id)
		return
	}
	d.notification = id
}

func (d *desktopStartup) render(c *ui.Context) {
	if d.app != nil {
		d.app.View(c)
		return
	}
	ui.Column(c).Fill().Center().Gap(12).Padding(36).Children(func() {
		ui.Text(c, "oneAgent").FontSize(22).Bold()
		if d.failure == nil {
			ui.Text(c, "正在连接本机服务…").TextColor(c.Theme().TextMuted)
			return
		}
		ui.Text(c, d.failure.Error()).TextColor(c.Theme().Danger)
		if d.retry == nil {
			ui.Text(c, "连接中断，稍后自动重试").TextColor(c.Theme().TextMuted)
		} else if ui.PrimaryButton(c, "重新连接").Clicked() {
			d.retry()
		}
	})
}

func (d *desktopStartup) connect(ctx context.Context, win *mygo.Window) {
	d.failure, d.retry = nil, nil
	go func() {
		for attempt := 0; ctx.Err() == nil; attempt++ {
			dial, cancel := context.WithTimeout(ctx, 20*time.Second)
			real, err := source.Open(dial)
			cancel()
			wait := startupDelay(err, attempt)
			win.Update(func() {
				if ctx.Err() != nil {
					if real != nil {
						real.Close()
					}
					return
				}
				d.failure = err
				if err != nil {
					if wait == 0 {
						d.retry = func() { d.connect(ctx, win) }
					}
					return
				}
				d.app = view.NewDeferred(real)
				d.app.Attach(win)
				win.OnClosed(real.Close)
				if d.notification != "" {
					d.app.NotificationClick(d.notification)
				}
				if len(os.Args) == 2 && os.Args[1] == "--assistant" {
					d.app.OpenAssistant()
				}
				d.app.Start()
				if len(os.Args) == 2 && os.Args[1] == "--memory" {
					d.app.OpenMemory()
				}
			})
			if wait == 0 {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(testwait.Period(wait)):
			}
		}
	}()
}

func startupDelay(err error, attempt int) time.Duration {
	var network *url.Error
	if attempt >= 5 || errors.Is(err, context.Canceled) || !(errors.Is(err, context.DeadlineExceeded) || errors.As(err, &network) || daemonclient.Interrupted(err)) {
		return 0
	}
	return min(time.Second<<attempt, 15*time.Second)
}
