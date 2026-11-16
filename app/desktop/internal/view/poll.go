package view

import (
	"context"
	"fmt"
	"hash/fnv"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/present"
	"github.com/AllenXu93/oneAgent/engine"
)

const (
	// pollEvery is how often the window looks for work another process did.
	// The source throttles the collection pass itself, so this bounds the
	// delay the user sees, not the disk work.
	pollEvery = 2 * time.Second
	// pollTimeout gives one read pass the same slack as a remote query; a
	// stuck store must not stop the next pass forever.
	pollTimeout = 30 * time.Second
)

// poll keeps the window current without a manual refresh. The store is shared
// by this app, the daemon and the CLIs, so reading it again is how a change
// made elsewhere arrives here, whether or not a daemon is running. It only
// touches the window when the list or the open transcript changed.
func (a *App) poll() {
	var listSig string
	// lastErr is the list error last shown, so a store that keeps failing
	// does not redraw the window on every pass.
	var lastErr string
	seen := map[string]string{}
	// readAt is the row's update time when its transcript was last read; a
	// large idle transcript is not read again until the row, or the fact that
	// the session is running, says something may have been appended.
	readAt := map[string]time.Time{}
	read := map[string]bool{}
	for {
		time.Sleep(pollEvery)

		ctx, cancel := context.WithTimeout(context.Background(), pollTimeout)
		a.src.Refresh(ctx)
		sessions, listErr := a.src.List(ctx)

		key := a.selectedKey()
		row, found := model.Session{}, false
		for _, s := range sessions {
			if s.Key == key {
				row, found = s, true
				break
			}
		}
		needsRead := key != "" && found &&
			(!read[key] || row.Active || !row.Updated.Equal(readAt[key]))

		var events []engine.Event
		var evErr error
		if needsRead {
			events, evErr = a.src.Events(ctx, key)
			if evErr == nil {
				read[key], readAt[key] = true, row.Updated
			}
		}
		status := a.src.Status()
		cancel()

		// A list that cannot be read leaves the window on an older one, whose
		// rows would look current: a session that finished elsewhere would
		// keep spinning here. Say so instead, once per change of the error
		// rather than on every pass.
		errText := ""
		if listErr != nil {
			errText = "读取 session 列表失败: " + listErr.Error()
		}
		errChanged := errText != lastErr
		lastErr = errText

		listChanged := false
		if listErr == nil {
			if sig := sessionsSignature(sessions); sig != listSig {
				listSig = sig
				listChanged = true
			}
		}
		eventsChanged := false
		if needsRead && evErr == nil {
			if sig := eventSignature(events); sig != seen[key] {
				seen[key] = sig
				eventsChanged = true
			}
		}
		if !listChanged && !eventsChanged && !errChanged {
			continue
		}

		// The closure runs on the window's thread later; keep this pass's
		// values in its own variables.
		list, read, keyAt, err := sessions, events, key, errText
		a.onMain(func() {
			if errChanged {
				a.listErr = err
			}
			if listChanged {
				a.sessions = list
				present.SortSessions(a.sessions)
				a.listErr = ""
				a.status = status
				// A row's status can change without a new event, such as when a
				// turn is stopped. The open pane follows the list, so a turn that
				// ended never keeps its running frame.
				if d := a.details[keyAt]; d != nil {
					if s, ok := a.session(keyAt); ok {
						d.Session = s
					}
				}
				// Once a session is at rest there is nothing left to steer
				// into: its queued messages ran, or were dropped with it.
				if len(a.pending) > 0 {
					active := map[string]bool{}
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
			}
			// The user may have opened another session while this read ran.
			if eventsChanged && a.selected == keyAt {
				if s, ok := a.session(keyAt); ok {
					a.applyEvents(s, read)
					// Watching a live turn is reading it; do not leave a new
					// message unread in the session that is on screen.
					if s.Unread {
						at := s.Updated
						if n := len(read); n > 0 && read[n-1].Time.After(at) {
							at = read[n-1].Time
						}
						a.markRead(keyAt, at)
					}
				}
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}
}

// sessionsSignature changes when a row's state or place would change. It is
// cheap enough to compute every pass and avoids redrawing an unchanged list.
func sessionsSignature(sessions []model.Session) string {
	h := fnv.New64a()
	for _, s := range sessions {
		fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%d\x00%t\x00%t\x00%t\n",
			s.Key, s.Title, s.Status, s.Model, s.Updated.UnixNano(), s.Active, s.Remote, s.Unread)
	}
	return fmt.Sprintf("%d:%x", len(sessions), h.Sum64())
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
