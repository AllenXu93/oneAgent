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

// applyFeed shows one composed push. The open transcript is read when its
// state says it may be behind — a different session, no live feed, a stopped
// feed, or a row updated after the transcript the window holds — rather than
// by the source's type, so a window feed that missed a push still catches up.
func (a *App) applyFeed(ctx context.Context, update source.SessionsUpdate) {
	rows, status, errText := update.Rows, update.Status, update.Err
	// The closure runs on the window's thread later; keep this push's values
	// in its own variables.
	a.onMain(func() {
		if update.InventoryChanged {
			a.refreshComposerCatalogs()
			a.reloadWorkspaces()
			if a.settings != nil {
				a.reloadSettings()
			}
		}
		if errText != "" {
			a.setListErr(feedFailureText(update), errText)
			if update.Rows == nil && !update.ErrRemote {
				return
			}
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
		key := a.selected
		// A row's status can change without a new event, such as when a turn is
		// stopped. The open pane follows the list, so a turn that ended never
		// keeps its running frame.
		if d := a.details[key]; d != nil {
			if s, ok := a.session(key); ok {
				d.Session = s
				a.observeLiveTurn(d)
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
		if a.needsTranscriptRead(key) {
			a.refreshQueued(key)
			a.readOpenTranscript(ctx, key)
		}
		if update.LocalSnapshot && a.awaitingLocal {
			a.openFirstSession()
		}
		if a.win != nil {
			a.win.Invalidate()
		}
	})
}

// needsTranscriptRead says whether the open transcript may be behind what the
// list just showed: a session the window has not read, a row newer than the
// detail, or no live feed to carry the change.
func (a *App) needsTranscriptRead(key string) bool {
	if key == "" || a.shellAt(key) != nil {
		return false
	}
	s, ok := a.session(key)
	if !ok {
		return false
	}
	if d := a.details[key]; d == nil || s.Updated.After(d.LoadedThrough) {
		return true
	}
	feed := a.conversationFeed
	return feed == nil || feed.key != key || feed.idle
}

// readKeyEvents reads the events a refresh needs. When the open session is on
// the summary view, the live tail is enough: the rows above it are already
// folded, and the whole transcript is never transferred for a refresh.
func (a *App) readKeyEvents(ctx context.Context, key string) ([]engine.Event, error) {
	if reader, ok := a.src.(windowReader); ok {
		if feed := a.conversationFeed; feed != nil && feed.key == key && (feed.summaryMode || feed.summaryPending) {
			if page, err := reader.ReadWindow(ctx, key, feed.tail); err == nil {
				return page.Events, nil
			}
		}
	}
	return a.src.Events(ctx, key)
}

// readOpenTranscript reads the open session once and applies it if it is still
// the one on screen. The read runs off the window thread when there is one.
func (a *App) readOpenTranscript(ctx context.Context, key string) {
	if key == "" || a.reading[key] || a.shellAt(key) != nil {
		return
	}
	if a.win == nil {
		events, err := a.readKeyEvents(ctx, key)
		if err != nil {
			return
		}
		if s, ok := a.session(key); ok {
			a.applyEvents(s, events)
			if s.Unread {
				a.markRead(key, readThrough(s, events))
			}
		}
		return
	}
	a.reading[key] = true
	go func() {
		events, err := a.readKeyEvents(ctx, key)
		a.onMain(func() {
			delete(a.reading, key)
			if a.selected != key || err != nil {
				return
			}
			if s, ok := a.session(key); ok {
				a.applyEvents(s, events)
				// Watching a live turn is reading it; do not leave a new
				// message unread in the session that is on screen.
				if s.Unread {
					a.markRead(key, readThrough(s, events))
				}
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

func (a *App) setSelected(key string) {
	if a.suggestion != nil && a.suggestion.key != key {
		a.dismissSuggestion()
	}
	a.selMu.Lock()
	a.selKey = key
	a.selMu.Unlock()
	a.warmRecent(time.Now())
}

func (a *App) selectedKey() string {
	a.selMu.RLock()
	defer a.selMu.RUnlock()
	return a.selKey
}
