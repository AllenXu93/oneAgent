package view

import (
	"context"
	"slices"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
)

const (
	// feedRetryMin and feedRetryMax bound the wait before subscribing to the
	// daemon again after its socket went away, such as during a restart.
	feedRetryMin = time.Second
	feedRetryMax = 15 * time.Second
)

// follow keeps the window current from the daemon's feeds. The daemon watches
// this machine's store and the gateway and pushes each as its own stream; the
// window listens and composes them. It reads a transcript when the open row
// changes, so work another process does appears without the window polling.
func (a *App) follow() {
	src, ok := a.src.(interface {
		FollowSessions(ctx context.Context, update func(source.SessionsUpdate) error) error
	})
	if !ok {
		return
	}
	ctx := context.Background()
	wait := feedRetryMin
	for {
		started := time.Now()
		err := src.FollowSessions(ctx, func(update source.SessionsUpdate) error {
			a.applyFeed(ctx, update)
			return nil
		})
		if ctx.Err() != nil {
			return
		}
		// A connection that lasted a while was healthy; the next failure starts
		// the wait over. A daemon restart is usually back within a second.
		if time.Since(started) > 30*time.Second {
			wait = feedRetryMin
		}
		if err != nil {
			detail := err.Error()
			a.onMain(func() {
				a.setListErr("与本地 daemon 的连接已断开，正在重新连接…", detail)
				if a.win != nil {
					a.win.Invalidate()
				}
			})
		}
		time.Sleep(wait)
		wait = min(wait*2, feedRetryMax)
	}
}

// feedFailureText names what is missing without the daemon's protocol error.
// A gateway failure only hides other machines' rows; the local store failing
// is what affects the rows this window is looking at.
func feedFailureText(update source.SessionsUpdate) string {
	if update.ErrRemote {
		return "远端网关读取失败，正在自动重试；本机会话不受影响"
	}
	return "本机 session 列表读取失败，正在重试…"
}

// applyFeed shows one composed push. When the open session changed, its
// transcript is read once here, off the window thread, and applied with the
// rows.
func (a *App) applyFeed(ctx context.Context, update source.SessionsUpdate) {
	key := a.selectedKey()
	needsRead := key != ""
	if !update.Full && !slices.Contains(update.Changed, key) {
		needsRead = false
	}
	if _, streaming := a.src.(windowFollower); streaming {
		needsRead = false
	}
	if needsRead {
		found := false
		for _, row := range update.Rows {
			if row.Key == key {
				found = true
				break
			}
		}
		needsRead = found
	}
	var events []engine.Event
	read := false
	if needsRead {
		if ev, err := a.src.Events(ctx, key); err == nil {
			events, read = ev, true
		}
	}

	rows, status, errText := update.Rows, update.Status, update.Err
	// The closure runs on the window's thread later; keep this push's values
	// in its own variables.
	a.onMain(func() {
		if update.InventoryChanged && a.settings != nil {
			a.reloadSettings()
		}
		if errText != "" {
			a.setListErr(feedFailureText(update), errText)
		} else {
			a.setListErr("", "")
		}
		if _, streaming := a.src.(windowFollower); streaming {
			for _, row := range rows {
				if a.sending[row.Key] && !a.inflight[row.Key] && !row.Active && slices.Contains(update.Changed, row.Key) {
					delete(a.sending, row.Key)
				}
			}
		}
		a.setSessions(rows)
		if status != "" {
			a.status = status
		}
		// A row's status can change without a new event, such as when a turn is
		// stopped. The open pane follows the list, so a turn that ended never
		// keeps its running frame.
		if d := a.details[key]; d != nil {
			if s, ok := a.session(key); ok {
				d.Session = s
			}
		}
		// Once a session is at rest there is nothing left to steer into: its
		// queued messages ran, or were dropped with it.
		if _, authoritative := a.src.(queueSource); len(a.pending) > 0 && !authoritative {
			active := make(map[string]bool, len(a.sessions))
			for _, row := range a.sessions {
				active[row.Key] = row.Active
			}
			kept := a.pending[:0]
			for _, p := range a.pending {
				if a.sending[p.Key] || active[p.Key] {
					kept = append(kept, p)
				}
			}
			a.pending = kept
		}
		if needsRead && a.selected == key {
			a.refreshQueued(key)
		}
		// The user may have opened another session while this read ran.
		if read && a.selected == key {
			if s, ok := a.session(key); ok {
				a.applyEvents(s, events)
				// Watching a live turn is reading it; do not leave a new message
				// unread in the session that is on screen.
				if s.Unread {
					a.markRead(key, readThrough(s, events))
				}
			}
		}
		if a.win != nil {
			a.win.Invalidate()
		}
	})
}

func (a *App) setSelected(key string) {
	a.selMu.Lock()
	a.selKey = key
	a.selMu.Unlock()
}

func (a *App) selectedKey() string {
	a.selMu.RLock()
	defer a.selMu.RUnlock()
	return a.selKey
}
