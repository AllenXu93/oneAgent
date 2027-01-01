//go:build darwin || linux

package gateway

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/pkg/streamproto"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// refreshStreamList reads the list and sends only the rows that differ from
// what this connection already has.
func (g *Gateway) refreshStreamList(ctx context.Context, l *streamList) (streamMessage, bool, error) {
	rows, total, err := g.querySessions(ctx, store.SessionQuery{Limit: l.limit})
	if err != nil {
		return streamMessage{}, false, err
	}
	sent := make(map[string]store.Session, len(rows))
	upsert := []store.Session{}
	for _, row := range rows {
		key := row.Ref.String()
		sent[key] = row
		if old, ok := l.sent[key]; !ok || !reflect.DeepEqual(old, row) {
			upsert = append(upsert, row)
		}
	}
	removed := []string{}
	for key := range l.sent {
		if _, ok := sent[key]; !ok {
			removed = append(removed, key)
		}
	}
	full := !l.initialized
	changed := full || len(upsert) > 0 || len(removed) > 0 || total != l.total
	l.sent, l.total, l.initialized = sent, total, true
	if !changed {
		return streamMessage{}, false, nil
	}
	slices.Sort(removed)
	return streamMessage{Type: "sessions", Upsert: upsert, Removed: removed, Total: total, Full: full, AllSessions: l.limit == 0}, true, nil
}

// refreshStreamWatch reads what was appended since the last page and sends the
// entries the client does not have. A fresh watch, or one whose server-side
// history was replaced, asks for a window and tells the client to start over.
func (g *Gateway) refreshStreamWatch(ctx context.Context, w *streamWatch) (streamMessage, bool, error) {
	window := fleet.ReadParams{Ref: w.ref, Raw: true, SkipCanonical: true, Tail: w.tail}
	p := window
	resumed := false
	folded := w.view == session.ViewSummary || w.view == session.ViewTurn
	revised := w.revised.Swap(false) || w.awaitingReplacement
	if !revised && !w.initialized && w.base != nil {
		msg, ok, err := g.resumeWindow(ctx, w, window)
		if ok || err != nil {
			return msg, ok, err
		}
	}
	switch {
	case revised:
	case w.initialized:
		p.After, p.Tail = w.next, 0
	case w.resume > 0:
		p.After, p.Tail, resumed = w.resume, 0, true
	}

	cursors, canCheck := g.store.(store.EventCursorReader)
	if resumed && canCheck {
		// A cache may be old enough that an unchecked incremental read would
		// fetch the whole replacement instead of the requested recent window.
		valid, err := cursors.EventCursorExists(ctx, w.ref, p.After)
		if err != nil {
			return streamMessage{}, false, err
		}
		if !valid {
			p, revised, resumed = window, true, false
		}
	}
	page, err := fleet.Read(ctx, g.store, p)
	if canCheck && p.After > 0 && (err == nil || streamGone(err)) {
		// Validate after the read as well: a replacement may commit between
		// the session lookup and the event query.
		valid, checkErr := cursors.EventCursorExists(ctx, w.ref, p.After)
		if checkErr != nil {
			return streamMessage{}, false, checkErr
		}
		if !valid {
			revised, resumed = true, false
			page, err = fleet.Read(ctx, g.store, window)
		}
	}
	if err != nil {
		if !revised || !streamGone(err) {
			if revised {
				w.revised.Store(true)
			}
			return streamMessage{}, false, err
		}
		if w.awaitingReplacement {
			return streamMessage{}, false, nil
		}
		w.awaitingReplacement = true
		page = store.Transcript{}
	} else {
		w.awaitingReplacement = false
	}

	reset := revised || !w.initialized
	statusChanged := page.Status != w.status
	if reset {
		w.raw = nil
	} else if resetsTranscript(w.raw, page.Events) {
		page, err = fleet.Read(ctx, g.store, window)
		if err != nil {
			return streamMessage{}, false, err
		}
		w.raw = nil
		reset = true
	}
	if len(page.Events) == 0 && !reset && !statusChanged {
		return streamMessage{}, false, nil
	}

	w.raw = engine.Canonicalize(append(w.raw, page.Events...))
	if reset {
		w.hasEarlier, w.previous = page.HasEarlier, page.Previous
	}
	// The summary and turn views fold their window into turns instead of
	// projecting its events, so they never compare an entry list. Reads stay
	// incremental; once the accumulated window passes twice the requested
	// tail, it is re-read as a bounded window. That keeps memory and fold cost
	// from growing with the session while avoiding a full window per update.
	if folded {
		if len(w.raw) > w.foldLimit() {
			page, err = fleet.Read(ctx, g.store, window)
			if err != nil {
				return streamMessage{}, false, err
			}
			w.raw = engine.Canonicalize(page.Events)
			w.hasEarlier, w.previous = page.HasEarlier, page.Previous
			reset = true
		}
		if row, err := g.store.GetSession(ctx, w.ref); err == nil {
			w.model, w.effort = row.Model, row.Effort
		}
		msg, changed, err := w.foldMessage(page.Status, page.Next, reset)
		switch {
		case err == nil:
		case errors.Is(err, errTurnOutsideWindow):
			// A summary page or a notification can name a turn older than the
			// window. Read that turn from the store; the watch keeps its blocks
			// and still forwards later status changes.
			turn, readErr := g.readStoredTurn(ctx, w.ref, w.turnKey, w.model, w.effort)
			if errors.Is(readErr, store.ErrTurnNotFound) {
				return streamMessage{}, false, fmt.Errorf("turn %q is not in the transcript", w.turnKey)
			}
			if readErr != nil {
				return streamMessage{}, false, readErr
			}
			displayTurn(w.ref.Engine, turn)
			w.turn = turn
			msg = w.turnMessage(page.Status, page.Next)
			msg.Turn = turn
			changed = true
		default:
			return streamMessage{}, false, err
		}
		w.initialized, w.next, w.status = true, page.Next, page.Status
		return msg, changed, nil
	}
	shown := session.Project(store.Transcript{Events: w.raw}, w.view).Events
	msg := streamMessage{Type: "transcript", Session: w.key, Status: page.Status, Next: page.Next, View: wireView(w.view)}

	switch {
	case reset && resumed:
		// The client holds an earlier page. The events after its cursor are the
		// part it is missing, so append them rather than replace its cache.
		msg.Events = shown
	case reset:
		msg.Reset = true
		msg.HasEarlier, msg.Previous = &page.HasEarlier, page.Previous
		msg.Events = shown
	case len(shown) >= len(w.shown):
		appendChanges(&msg, w.shown, shown)
	default:
		// Entries disappeared: the stored transcript was replaced in a way the
		// cursor did not make obvious.
		msg.Reset = true
		msg.HasEarlier, msg.Previous = &page.HasEarlier, page.Previous
		msg.Events = shown
	}
	w.decoratePrompts(&msg)
	w.shown, w.next, w.status, w.initialized = shown, page.Next, page.Status, true
	return msg, true, nil
}

// foldLimit bounds the events a folded view keeps between window resets. Two
// requested windows let a long-lived watch read incrementally most of the
// time while keeping the fold bounded.
func (w *streamWatch) foldLimit() int {
	if w.tail <= 0 {
		return 2 * streamproto.MaxWatchTail
	}
	return 2 * w.tail
}

// errTurnOutsideWindow says the accumulated window does not hold the turn a
// turn view names. The caller reads that turn from the store instead.
var errTurnOutsideWindow = errors.New("turn is not in the transcript window")

// readStoredTurn finds one turn by key in pages of the stored transcript. It
// is the fallback for a turn the watch window no longer holds.
func (g *Gateway) readStoredTurn(ctx context.Context, ref store.Ref, key, model, effort string) (*turnview.Turn, error) {
	readPage := func(ctx context.Context, before int64, tail int) (store.Transcript, error) {
		p := fleet.ReadParams{Ref: ref, Raw: true, SkipCanonical: true, Tail: tail}
		if before > 0 {
			p.Before = before
		}
		return fleet.Read(ctx, g.store, p)
	}
	return fleet.FindTurn(ctx, readPage, key, model, effort)
}

// turnMessage renders the replacement row a summary or turn view sends.
func (w *streamWatch) turnMessage(status string, next int64) streamMessage {
	msg := streamMessage{
		Type: streamproto.TypeTranscript, Session: w.key, Status: status, Next: next,
		View: wireView(w.view), Reset: true,
	}
	msg.HasEarlier, msg.Previous = &w.hasEarlier, w.previous
	return msg
}

// foldMessage renders a summary or turn view from the bounded raw window a
// watch holds. The message replaces the client's rows: a summary is small
// enough that a patch would cost more than the whole list, and a turn view is
// one row. It reports false when nothing on the client's screen would change.
func (w *streamWatch) foldMessage(status string, next int64, reset bool) (streamMessage, bool, error) {
	turns := turnview.Build(engine.CanonicalizeWindow(w.raw), w.model, w.effort)
	turnview.AttachForkActions(w.ref.Engine, turns, status == store.StatusInProgress)
	msg := w.turnMessage(status, next)
	statusChanged := status != w.status
	if w.view == session.ViewSummary {
		summaries := turnview.Summarize(turns)
		displayRows(w.ref.Engine, summaries)
		changed := reset || statusChanged || !reflect.DeepEqual(w.summaries, summaries)
		w.summaries = summaries
		msg.Turns = summaries
		return msg, changed, nil
	}
	turn := turnview.Find(turns, w.turnKey)
	if turn == nil {
		if w.turn == nil {
			return streamMessage{}, false, errTurnOutsideWindow
		}
		// A finished turn can age out of the window while its row stays open.
		// Keep the last blocks rather than failing the subscription; only a
		// status change still needs to reach the client.
		msg.Turn = w.turn
		return msg, statusChanged, nil
	}
	displayTurn(w.ref.Engine, turn)
	changed := reset || statusChanged || !reflect.DeepEqual(w.turn, turn)
	w.turn = turn
	msg.Turn = turn
	return msg, changed, nil
}

// resetsTranscript reports whether a page read after a cursor replays history
// instead of continuing it. A reparse deletes and re-inserts a session's events,
// so the new rows sit above the old cursor but hold older messages.
func resetsTranscript(kept, page []engine.Event) bool {
	if len(kept) == 0 || len(page) == 0 {
		return false
	}
	first, last := page[0], kept[len(kept)-1]
	if first.Position > 0 && last.Position > 0 {
		return first.Position <= last.Position
	}
	return first.Time.Before(last.Time)
}

// streamGone reports an error that means the session no longer exists, so the
// watch is dropped instead of retried. The stores have no shared sentinel.
func streamGone(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no session")
}

// resumeWindow verifies the cached prefix against a bounded, current
// window. Rebuild the projection too: later update indexes, draft filtering
// and turn results all refer to the complete window, not just the suffix.
func (g *Gateway) resumeWindow(ctx context.Context, w *streamWatch, window fleet.ReadParams) (streamMessage, bool, error) {
	base := w.base
	cursors, ok := g.store.(store.EventCursorReader)
	if !ok || base.Count < 1 || base.Count > streamproto.MaxWatchTail || base.Cursor <= 0 || base.First == "" {
		return streamMessage{}, false, nil
	}
	window.Tail += base.Count
	page, err := fleet.Read(ctx, g.store, window)
	if err != nil {
		return streamMessage{}, false, err
	}
	start := slices.IndexFunc(page.Events, func(e engine.Event) bool { return e.MessageID == base.First })
	if start < 0 || len(page.Events)-start < base.Count || page.Next < base.Cursor {
		return streamMessage{}, false, nil
	}
	valid, err := cursors.EventCursorExists(ctx, w.ref, base.Cursor)
	if err != nil || !valid {
		return streamMessage{}, false, err
	}
	// Reconstruct both projections. In the default view a result received
	// offline can replace a pending tool at an earlier index.
	prefix := engine.Canonicalize(page.Events[start : start+base.Count])
	actual := streamproto.NewHistoryBase(base.Cursor, prefix)
	if actual == nil || *actual != *base {
		return streamMessage{}, false, nil
	}
	old := session.Project(store.Transcript{Events: prefix}, w.view).Events
	raw := engine.Canonicalize(page.Events[start:])
	shown := session.Project(store.Transcript{Events: raw}, w.view).Events
	if len(shown) < len(old) {
		return streamMessage{}, false, nil
	}
	w.raw, w.shown = raw, shown
	w.initialized, w.next, w.status = true, page.Next, page.Status
	msg := streamMessage{
		Type: streamproto.TypeTranscript, Session: w.key, View: wireView(w.view),
		Status: page.Status, ResumedFrom: base.Cursor, Next: page.Next,
	}
	appendChanges(&msg, old, shown)
	w.decoratePrompts(&msg)
	return msg, true, nil
}

// Keep the raw history and the watch comparison base byte-for-byte intact.
// Only decorate changed user messages, not the whole window on every delta.
func displayEvents(id string, events []engine.Event) []engine.Event {
	var cloned bool
	for i, e := range events {
		if e.Type != engine.TypeUser {
			continue
		}
		if d := engine.DisplayPrompt(id, e.Text, e.Parts); d != nil {
			if !cloned {
				events = slices.Clone(events)
				cloned = true
			}
			events[i].UserDisplay = d
		}
	}
	return events
}

func (w *streamWatch) decoratePrompts(msg *streamMessage) {
	if w.view != session.ViewDefault && w.view != session.ViewChat {
		return
	}
	msg.Events = displayEvents(w.ref.Engine, msg.Events)
	for i := range msg.Updates {
		e := &msg.Updates[i].Event
		if e.Type == engine.TypeUser {
			e.UserDisplay = engine.DisplayPrompt(w.ref.Engine, e.Text, e.Parts)
		}
	}
}

func appendChanges(msg *streamMessage, old, shown []engine.Event) {
	// A tool result can change the call entry that was already sent.
	for i := 0; i < len(old); i++ {
		if !reflect.DeepEqual(shown[i], old[i]) {
			msg.Updates = append(msg.Updates, streamUpdate{Index: i, Event: shown[i]})
		}
	}
	if len(shown) > len(old) {
		msg.Events = shown[len(old):]
	}
}
