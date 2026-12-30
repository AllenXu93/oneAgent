package view

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/present"
	"github.com/AllenXu93/oneAgent/engine"
)

const (
	recentLimit    = 10
	recentLifetime = 12 * time.Hour
)

// Keep the bodies in App.details, the same place openSession looks before it
// starts following. Only the open pane can outlive its place in this list.
type recentSessions struct {
	reader windowReader
	rows   []model.Session
	next   map[string]time.Time
	timer  *time.Timer
	busy   string
	cancel context.CancelFunc
}

func (a *App) startRecentSessions() {
	if reader, ok := a.src.(windowReader); ok {
		a.recent = &recentSessions{reader: reader, next: make(map[string]time.Time)}
		a.updateRecent(time.Now())
	}
}

func (a *App) stopRecentSessions() {
	if r := a.recent; r != nil {
		a.recent = nil
		if r.timer != nil {
			r.timer.Stop()
		}
		if r.cancel != nil {
			r.cancel()
		}
	}
}

// Sidebar order prioritizes pins and running turns. Rank just the newest ten
// here so sorting a large library again isn't necessary on each push.
func (a *App) updateRecent(now time.Time) {
	r := a.recent
	if r == nil {
		return
	}
	cutoff := now.Add(-recentLifetime)
	clear(r.rows)
	r.rows = r.rows[:0]
	for i := range a.sessions {
		s := &a.sessions[i]
		if s.Key == "" || s.Archived || !s.Updated.After(cutoff) || a.shellAt(s.Key) != nil {
			continue
		}
		pos, _ := slices.BinarySearchFunc(r.rows, s, func(x model.Session, y *model.Session) int {
			if c := y.Updated.Compare(x.Updated); c != 0 {
				return c
			}
			return cmp.Compare(x.Key, y.Key)
		})
		if pos < recentLimit {
			r.rows = slices.Insert(r.rows[:min(len(r.rows), recentLimit-1)], pos, *s)
		}
	}
	a.warmRecent(now)
}

func (r *recentSessions) contains(key string) bool {
	return slices.ContainsFunc(r.rows, func(row model.Session) bool { return row.Key == key })
}

// Check on open too, in case a sleeping window hasn't processed its timer.
func (a *App) pruneRecent(now time.Time) {
	r := a.recent
	if r == nil {
		return
	}
	for len(r.rows) > 0 && !r.rows[len(r.rows)-1].Updated.Add(recentLifetime).After(now) {
		r.rows[len(r.rows)-1] = model.Session{}
		r.rows = r.rows[:len(r.rows)-1]
	}
	for key := range a.details {
		if key != a.selected && !r.contains(key) {
			delete(a.details, key)
		}
	}
	for key := range r.next {
		if !r.contains(key) {
			delete(r.next, key)
		}
	}
}

// A single outstanding tail read keeps background work bounded. Recheck the
// current list after each read, coalescing bursts instead of queuing snapshots.
func (a *App) warmRecent(now time.Time) {
	r := a.recent
	if r == nil {
		return
	}
	if r.timer != nil {
		r.timer.Stop()
	}
	a.pruneRecent(now)
	if r.cancel != nil && (r.busy == a.selected || !r.contains(r.busy)) {
		r.cancel()
	}
	if len(r.rows) == 0 {
		return
	}
	wake := r.rows[len(r.rows)-1].Updated.Add(recentLifetime)
	var read model.Session
	if r.busy == "" {
		for _, s := range r.rows {
			d := a.details[s.Key]
			if s.Key == a.selected || d != nil && !s.Updated.After(d.LoadedThrough) {
				continue
			}
			if next := r.next[s.Key]; next.After(now) {
				if next.Before(wake) {
					wake = next
				}
				continue
			}
			read = s
			break
		}
	}
	if a.win != nil {
		r.timer = time.AfterFunc(wake.Sub(now), func() {
			a.onMain(func() {
				if a.recent == r {
					a.warmRecent(time.Now())
				}
			})
		})
	}
	if read.Key != "" {
		a.readRecent(r, read, now)
	}
}

// Build a preview without applying live-turn, queue or read-mark side effects.
func (a *App) readRecent(r *recentSessions, read model.Session, now time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	r.busy, r.cancel = read.Key, cancel
	r.next[read.Key] = now.Add(5 * time.Second)
	a.background(func() {
		page, err := r.reader.ReadWindow(ctx, read.Key, firstConversationPage)
		var d *model.Detail
		if err == nil && !page.Revoked && len(page.Events) > 0 {
			d = present.Detail(read, engine.TranscriptWindow(page.Events))
			d.LoadedThrough = readThrough(read, page.Events)
		}
		a.onMain(func() {
			defer cancel()
			if a.recent != r {
				return
			}
			r.busy, r.cancel = "", nil
			now := time.Now()
			if ctx.Err() != context.Canceled && read.Key != a.selected && r.contains(read.Key) {
				if page.Revoked {
					delete(a.details, read.Key)
				}
				if d == nil || ctx.Err() != nil {
					r.next[read.Key] = now.Add(time.Minute)
				} else if s, ok := a.session(read.Key); ok && s.Updated.Equal(read.Updated) {
					preserveOpen(a.details[read.Key], d)
					a.details[read.Key] = d
				}
			}
			a.warmRecent(now)
		})
	})
}

// Invalidate both retained rows and outstanding reads on a gateway change.
// The next list snapshot supplies the new scope's candidates.
func (a *App) clearRemoteDetails() {
	for key, d := range a.details {
		if d != nil && d.Session.Remote {
			delete(a.details, key)
			if key == a.selected {
				a.detail = nil
			}
		}
	}
	if r := a.recent; r != nil {
		a.stopRecentSessions()
		a.recent = &recentSessions{reader: r.reader, next: make(map[string]time.Time)}
	}
}
