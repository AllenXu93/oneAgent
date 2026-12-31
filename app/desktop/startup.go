package main

import (
	"context"
	"errors"
	"net/url"
	"os"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/view"
	"github.com/AllenXu93/oneAgent/internal/testwait"
	"github.com/AllenXu93/oneAgent/pkg/daemonclient"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// Keep the real window while the daemon starts. Only attach the session
// feeds after the connection and desktop preferences are both ready.
type desktopStartup struct {
	launch       view.Launch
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
	d.launch.View(c, d.app, d.failure, d.retry)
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
