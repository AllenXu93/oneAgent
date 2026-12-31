package view

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
)

// feedFor installs a conversation feed for key without starting a follow, so a
// test can hand it frames directly.
func feedFor(t *testing.T, app *App, key string) *conversationFeed {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	feed := &conversationFeed{key: key, ctx: ctx, cancel: cancel, tail: firstConversationPage, loading: true}
	app.conversationFeed = feed
	return feed
}

// feedAt is a transcript time a test can order by seconds.
func feedAt(sec int) time.Time {
	return time.Date(2026, 11, 9, 12, 0, sec, 0, time.UTC)
}

func userEvent(sec int, turn int, id, text string) engine.Event {
	return engine.Event{Time: feedAt(sec), Turn: turn, TurnID: id, Type: engine.TypeUser, Text: text}
}

func TestReconnectKeepsIdenticalReplyOnScreen(t *testing.T) {
	app := New(newFakeSource(t))
	key := app.selected
	feed := feedFor(t, app, key)
	page := source.ConversationWindow{Status: "completed", Events: []engine.Event{
		userEvent(1, 1, "a", "question"),
		{Time: feedAt(2), TurnID: "a", Type: engine.TypeAssistant, Text: "complete reply"},
	}}
	app.applyWindowFrame(feed, key, page)
	previous := app.detail
	page.Reset = true
	page.Events = slices.Clone(page.Events)
	app.applyWindowFrame(feed, key, page)
	if app.detail != previous {
		t.Fatal("an identical reconnect replaced the current detail")
	}
	page.Events[1].Text = "updated reply"
	app.applyWindowFrame(feed, key, page)
	if app.detail == previous || finalReply(app.detail.Turns[0]).Text != "updated reply" {
		t.Fatal("a genuine correction did not replace the reply")
	}
}

// TestToolFrameUpdatesTheLiveTurnWithoutARebuild: a frame that only adds a
// tool call to the running turn is folded into the detail, so a tool-dense
// turn costs one block per frame instead of a rebuild of the whole window.
func TestToolFrameUpdatesTheLiveTurnWithoutARebuild(t *testing.T) {
	app := New(newFakeSource(t))
	key := app.selected
	feed := feedFor(t, app, key)

	base := []engine.Event{
		userEvent(0, 1, "t1", "first"),
		{Time: feedAt(1), Turn: 1, TurnID: "t1", Type: engine.TypeAssistant, Text: "done"},
		userEvent(2, 2, "t2", "now this"),
	}
	app.applyWindowFrame(feed, key, source.ConversationWindow{Events: base, Status: "in_progress"})
	d := app.details[key]
	if d == nil || len(d.Turns) != 2 {
		t.Fatalf("detail = %+v, want two turns", d)
	}
	earlier := d.Turns[0]

	call := engine.Event{
		Time: feedAt(3), Turn: 2, TurnID: "t2", Type: engine.TypeToolUse,
		Tool: "shell", CallID: "c9", Summary: "go test ./...",
	}
	next := append(slices.Clone(base), call)
	app.applyWindowFrame(feed, key, source.ConversationWindow{Events: next, Status: "in_progress"})

	if app.details[key] != d {
		t.Fatal("a tool call rebuilt the whole window")
	}
	if d.Turns[0] != earlier {
		t.Fatal("the finished turn was rebuilt with the live one")
	}
	live := d.Turns[1]
	if len(live.Blocks) != 2 || live.Blocks[1].Kind != model.BlockTool || live.Blocks[1].Tool.CallID != "c9" {
		t.Fatalf("live blocks = %+v, want the tool call appended", live.Blocks)
	}
	if live.Blocks[1].Tool.Status != "pending" || live.Status != "running" {
		t.Fatalf("tool = %+v status = %q, want a pending call in a running turn", live.Blocks[1].Tool, live.Status)
	}
	if feed.applied != len(next) || feed.recent[len(feed.recent)-1].CallID != "c9" {
		t.Fatalf("feed applied=%d recent=%d, want the frame recorded", feed.applied, len(feed.recent))
	}
}

// TestLiveFrameKeepsThePagingCursor: the window of a live turn names the same
// start on every frame, but once a page has been read above it the paging
// cursor is older. A frame folded into the live turn must leave that cursor
// alone, or the next page reads the one just loaded and the reader cannot get
// further up the transcript.
func TestLiveFrameKeepsThePagingCursor(t *testing.T) {
	app := New(newFakeSource(t))
	key := app.selected
	feed := feedFor(t, app, key)

	base := []engine.Event{
		userEvent(0, 1, "t1", "first"),
		{Time: feedAt(1), Turn: 1, TurnID: "t1", Type: engine.TypeAssistant, Text: "done"},
		userEvent(2, 2, "t2", "now this"),
	}
	app.applyWindowFrame(feed, key, source.ConversationWindow{
		Events: base, Status: "in_progress", Previous: 5000, HasEarlier: true,
	})
	if feed.previous != 5000 || feed.base != 5000 || !feed.hasEarlier {
		t.Fatalf("opened at previous=%d base=%d hasEarlier=%v, want the window's cursor", feed.previous, feed.base, feed.hasEarlier)
	}
	detail := app.details[key]

	// A page read above moved the paging cursor past the window's own start.
	feed.earlier = []engine.Event{userEvent(-5, 0, "t0", "older")}
	feed.previous, feed.hasEarlier = 4000, true

	// The live turn grows; the follow keeps sending the window's own cursor.
	next := append(slices.Clone(base), engine.Event{
		Time: feedAt(3), Turn: 2, TurnID: "t2", Type: engine.TypeToolUse,
		Tool: "shell", CallID: "c1", Summary: "go test ./...",
	})
	app.applyWindowFrame(feed, key, source.ConversationWindow{
		Events: next, Status: "in_progress", Previous: 5000, HasEarlier: true,
	})

	if app.details[key] != detail {
		t.Fatal("the frame rebuilt the window instead of folding into the live turn")
	}
	if feed.previous != 4000 || !feed.hasEarlier {
		t.Fatalf("a live frame moved the paging cursor to previous=%d hasEarlier=%v, want 4000/true",
			feed.previous, feed.hasEarlier)
	}
	if feed.base != 5000 {
		t.Fatalf("base = %d, want the window's own start 5000", feed.base)
	}
	if len(feed.earlier) == 0 {
		t.Fatal("a live frame dropped the history read above the window")
	}

	// Having reached the very beginning, a live frame must not make the feed
	// believe there is more above: the next ask would reread from the window.
	feed.previous, feed.hasEarlier = 0, false
	last := append(slices.Clone(next), engine.Event{
		Time: feedAt(4), Turn: 2, TurnID: "t2", Type: engine.TypeAssistant, Text: "ok",
	})
	app.applyWindowFrame(feed, key, source.ConversationWindow{
		Events: last, Status: "in_progress", Previous: 5000, HasEarlier: true,
	})
	if feed.previous != 0 || feed.hasEarlier {
		t.Fatalf("a live frame reopened the paged-away history: previous=%d hasEarlier=%v",
			feed.previous, feed.hasEarlier)
	}
}

// TestTurnBoundaryRebuildsTheWindow: a window that starts a new turn cannot be
// folded into the live one, so it takes the rebuild path.
func TestTurnBoundaryRebuildsTheWindow(t *testing.T) {
	app := New(newFakeSource(t))
	key := app.selected
	feed := feedFor(t, app, key)

	base := []engine.Event{
		userEvent(0, 1, "t1", "first"),
		userEvent(1, 2, "t2", "second"),
	}
	app.applyWindowFrame(feed, key, source.ConversationWindow{Events: base, Status: "in_progress"})
	before := app.details[key]

	next := append(slices.Clone(base), userEvent(2, 3, "t3", "third"))
	app.applyWindowFrame(feed, key, source.ConversationWindow{Events: next, Status: "in_progress"})

	d := app.details[key]
	if d == before {
		t.Fatal("a new turn did not rebuild the window")
	}
	if len(d.Turns) != 3 || d.Turns[2].ID != "t3" {
		t.Fatalf("turns = %d, want the third turn", len(d.Turns))
	}
	if feed.applied != len(next) || feed.anchor.TurnID != "t3" {
		t.Fatalf("applied=%d anchor=%q, want the rebuilt window recorded", feed.applied, feed.anchor.TurnID)
	}
}

// TestMovedWindowRebuildsTheDetail: a reconnect can start the stream over with
// a window the detail does not hold, even at the same length. The anchor is
// what tells the detail it cannot fold the rest in.
func TestMovedWindowRebuildsTheDetail(t *testing.T) {
	app := New(newFakeSource(t))
	key := app.selected
	feed := feedFor(t, app, key)

	base := []engine.Event{
		userEvent(0, 1, "t1", "first"),
		userEvent(1, 2, "t2", "second"),
	}
	app.applyWindowFrame(feed, key, source.ConversationWindow{Events: base, Status: "in_progress"})
	before := app.details[key]

	moved := []engine.Event{
		userEvent(0, 1, "t1", "first"),
		userEvent(1, 2, "t2", "rewritten"),
	}
	app.applyWindowFrame(feed, key, source.ConversationWindow{Events: moved, Status: "in_progress"})

	d := app.details[key]
	if d == before {
		t.Fatal("a window the detail does not hold was folded in place")
	}
	if got := d.Turns[1].Blocks[0].Text; got != "rewritten" {
		t.Fatalf("second turn text = %q, want the rebuilt window", got)
	}
}

// windowReadSource answers the repair read directly, so a test can prove which
// tail it asked for and what it did with the answer.
type windowReadSource struct {
	*fakeSource
	page  source.ConversationWindow
	err   error
	tails []int
}

func (w *windowReadSource) ReadWindow(_ context.Context, _ string, tail int) (source.ConversationWindow, error) {
	w.tails = append(w.tails, tail)
	return w.page, w.err
}

// TestRepairReadsTheFollowWindow: a repair after a delta the detail could not
// take must reread the same tail the follow reads, not the whole transcript,
// so paging and the history boundary stay consistent.
func TestRepairReadsTheFollowWindow(t *testing.T) {
	fs := &windowReadSource{
		fakeSource: newFakeSource(t),
		page: source.ConversationWindow{
			Events: []engine.Event{userEvent(0, 1, "w1", "window only")},
			Status: "in_progress", Previous: 100, HasEarlier: true,
		},
	}
	app := New(fs)
	key := app.selected
	feed := feedFor(t, app, key)
	feed.tail = 400

	app.repairWindow(feed, key)
	app.watching.Wait()

	if !slices.Equal(fs.tails, []int{400}) {
		t.Fatalf("repair read tails = %v, want the follow's tail", fs.tails)
	}
	d := app.details[key]
	if d == nil || len(d.Turns) != 1 || len(d.Turns[0].Blocks) != 1 ||
		d.Turns[0].Blocks[0].Text != "window only" {
		t.Fatalf("detail = %+v, want the repaired window", d)
	}
	if feed.previous != 100 || !feed.hasEarlier {
		t.Fatalf("previous=%d hasEarlier=%v, want the window's cursors", feed.previous, feed.hasEarlier)
	}
	if feed.applied != 1 || feed.anchor.TurnID != "w1" {
		t.Fatalf("applied=%d anchor=%q, want the repaired window recorded", feed.applied, feed.anchor.TurnID)
	}
}

// TestDeltaFrameKeepsStatusAndResults: a frame of only deltas still carries the
// session's status and the turn's results; dropping them would leave the turn
// showing as running and its result missing until a later rebuild.
func TestDeltaFrameKeepsStatusAndResults(t *testing.T) {
	app := New(newFakeSource(t))
	key := app.selected
	feed := feedFor(t, app, key)

	turnID := "turn-0000000000000001"
	base := []engine.Event{userEvent(0, 1, turnID, "hi")}
	app.applyWindowFrame(feed, key, source.ConversationWindow{Events: base, Status: "in_progress"})

	app.followFrame(nil, feed, key, source.ConversationWindow{
		Delta: []engine.Event{{
			Time: feedAt(1), Turn: 1, TurnID: turnID, Type: engine.TypeAssistantDelta,
			StreamID: "a", Text: "Hello",
		}},
		Status:  "completed",
		Results: []turnresult.Update{{TurnID: turnID, Result: turnresult.Reply{}}},
	})

	d := app.details[key]
	if d.Session.Status != "completed" {
		t.Fatalf("session status = %q, want the delta frame's status", d.Session.Status)
	}
	live := d.Turns[len(d.Turns)-1]
	last := live.Blocks[len(live.Blocks)-1]
	if last.Kind != model.BlockAssistant || last.Text != "Hello" {
		t.Fatalf("live last block = %+v, want the delta text", last)
	}
	if _, ok := app.results.summaries[turnID]; !ok {
		t.Fatalf("results = %+v, want the delta frame's result", app.results.summaries)
	}
}

// TestDeltaFrameMarksTheDetailAsDraft: text applied from a delta is not in the
// stored transcript yet, so leaving the session must drop the cached detail;
// otherwise reopening would show the stale draft until the next read.
func TestDeltaFrameMarksTheDetailAsDraft(t *testing.T) {
	app := New(newFakeSource(t))
	key := app.selected
	feed := feedFor(t, app, key)

	base := []engine.Event{userEvent(0, 1, "t1", "hi")}
	app.applyWindowFrame(feed, key, source.ConversationWindow{Events: base, Status: "in_progress"})
	if feed.drafts {
		t.Fatal("a stored window was marked as a draft")
	}

	app.followFrame(nil, feed, key, source.ConversationWindow{
		Delta: []engine.Event{{
			Time: feedAt(1), Turn: 1, TurnID: "t1", Type: engine.TypeAssistantDelta,
			StreamID: "a", Text: "partial",
		}},
	})
	if !feed.drafts {
		t.Fatal("a delta frame left the detail looking stored")
	}
	app.stopConversationFeed()
	if _, ok := app.details[key]; ok {
		t.Fatal("leaving the session kept a detail holding an unconfirmed draft")
	}
	if app.detail != nil {
		t.Fatal("the pane kept the dropped detail")
	}
}

// TestEchoIgnoresAMessageAlreadyOnScreen: sending the same words twice must
// not let the older copy confirm the new echo before its own message arrives.
func TestEchoIgnoresAMessageAlreadyOnScreen(t *testing.T) {
	sent := feedAt(10)
	echo := echoMessage{
		Text: "hi", At: sent,
		Before: map[string]bool{"old-native": true, "old-msg": true},
	}
	older := engine.Event{
		Time: feedAt(5), Type: engine.TypeUser, Text: "hi",
		MessageID: "old-msg", NativeMessageID: "old-native",
	}
	if echoLanded(echo, []engine.Event{older}) {
		t.Fatal("the earlier copy confirmed the new echo")
	}
	fresh := engine.Event{Time: sent, Type: engine.TypeUser, Text: "hi", MessageID: "new-msg"}
	if !echoLanded(echo, []engine.Event{fresh}) {
		t.Fatal("the new copy did not confirm its echo")
	}
}

// TestEchoNeedsAFreshMessage: without the request id or a recorded history the
// time decides, and the window is narrow enough that a repeated message from
// minutes ago is not mistaken for this one.
func TestEchoNeedsAFreshMessage(t *testing.T) {
	sent := feedAt(600)
	echo := echoMessage{Text: "hi", At: sent}
	old := engine.Event{Time: sent.Add(-2 * time.Minute), Type: engine.TypeUser, Text: "hi"}
	if echoLanded(echo, []engine.Event{old}) {
		t.Fatal("a message from two minutes before the send confirmed the echo")
	}
	close := engine.Event{Time: sent.Add(-10 * time.Second), Type: engine.TypeUser, Text: "hi"}
	if !echoLanded(echo, []engine.Event{close}) {
		t.Fatal("a message from just before the send did not confirm the echo")
	}
}
