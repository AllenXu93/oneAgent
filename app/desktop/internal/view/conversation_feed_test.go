package view

import (
	"context"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
)

// TestFeedReadsOnInsideOneTurn: a page of older events can belong to the turn
// already on screen, so the list gains no row to scroll into. Then no frame
// changes and scrolling up cannot ask for the rest; the feed must read on by
// itself.
func TestFeedReadsOnInsideOneTurn(t *testing.T) {
	feed := &conversationFeed{hasEarlier: true}
	if !feed.pageAbove(0, 1, 2) {
		t.Fatal("reaching the top did not ask for the page above")
	}
	// The page added no turn: the same two rows are still shown.
	feed.chain = true
	if !feed.pageAbove(0, 1, 2) {
		t.Fatal("a page inside the turn on screen stopped the history")
	}
	// And it keeps reading until the beginning is reached, which the caller
	// knows from hasEarlier and stops it.
	feed.chain = true
	if !feed.pageAbove(0, 1, 2) {
		t.Fatal("the second page inside the turn also stopped the history")
	}
}

// TestFeedWaitsForTheNewLayout: a page that adds a row changes what the list
// shows, so the frame after it is the first with a trustworthy range.
func TestFeedWaitsForTheNewLayout(t *testing.T) {
	feed := &conversationFeed{hasEarlier: true, chain: true, settle: true}
	if feed.pageAbove(0, 1, 2) {
		t.Fatal("asked for another page before the new rows were laid out")
	}
	// The reader is still near the top, three rows above are new: read on.
	if !feed.pageAbove(1, 3, 4) {
		t.Fatal("a page that left the reader at the top did not read on")
	}
}

// TestFeedStopsWhenThePageGaveRoom: once rows were added above the reader,
// nothing loads until they scroll back up.
func TestFeedStopsWhenThePageGaveRoom(t *testing.T) {
	feed := &conversationFeed{hasEarlier: true, chain: true, settle: true}
	if feed.pageAbove(0, 1, 2) {
		t.Fatal("a new layout was skipped")
	}
	if feed.pageAbove(5, 8, 12) {
		t.Fatal("loaded another page while the reader had rows above")
	}
	if feed.pageAbove(5, 8, 12) {
		t.Fatal("loaded again for the same position")
	}
	// Scrolling up to the first rows asks for the page before them.
	if !feed.pageAbove(2, 6, 12) {
		t.Fatal("scrolling to the top did not ask for the page above")
	}
}

// TestFeedReadsOnWhileTheReaderStaysAtTheTop: the first row in view is the
// top itself, even when the list shows more below it, and a reader pinned
// there keeps getting pages until the history ends.
func TestFeedReadsOnWhileTheReaderStaysAtTheTop(t *testing.T) {
	feed := &conversationFeed{hasEarlier: true}
	if !feed.pageAbove(0, 3, 20) {
		t.Fatal("a list at its first row did not ask for the page above")
	}
	// The page landed but the reader is still at the first row: read on.
	if !feed.pageAbove(0, 3, 20) {
		t.Fatal("a reader pinned at the top was not read on")
	}
}

// TestFeedLeavesAReaderWithRowsAboveAlone: with content above the pane,
// scrolling up is what asks for the page before it.
func TestFeedLeavesAReaderWithRowsAboveAlone(t *testing.T) {
	feed := &conversationFeed{hasEarlier: true}
	if feed.pageAbove(8, 12, 20) {
		t.Fatal("loaded a page although the reader had rows above")
	}
	if feed.pageAbove(8, 12, 20) {
		t.Fatal("loaded again for the same position")
	}
	if !feed.pageAbove(2, 6, 20) {
		t.Fatal("scrolling up to the oldest rows did not ask again")
	}
}

// earlierFake hands out prepared pages, newest window first, the way the daemon
// pages a transcript backwards.
type earlierFake struct {
	pages []source.ConversationWindow
	calls int
}

func (f *earlierFake) ReadEarlier(context.Context, string, int64, int) (source.ConversationWindow, error) {
	if f.calls >= len(f.pages) {
		return source.ConversationWindow{}, nil
	}
	page := f.pages[f.calls]
	f.calls++
	return page, nil
}

func turnEvents(start time.Time, turn string) []engine.Event {
	return []engine.Event{
		{Type: engine.TypeUser, Text: turn, Time: start, TurnID: turn},
		{Type: engine.TypeAssistant, Text: "reply " + turn, Time: start.Add(time.Second), TurnID: turn},
	}
}

// TestEarlierLoadCoversSeveralTurns: one page of events can hold a single long
// turn, leaving the reader with nothing new to scroll into. The load reads on
// until it covers a few turns, and the pages merge in transcript order.
func TestEarlierLoadCoversSeveralTurns(t *testing.T) {
	at := time.Now().UTC()
	fake := &earlierFake{pages: []source.ConversationWindow{
		{Events: turnEvents(at.Add(4*time.Second), "t3"), Previous: 80, HasEarlier: true},
		{Events: turnEvents(at.Add(2*time.Second), "t2"), Previous: 60, HasEarlier: true},
		{Events: turnEvents(at, "t1"), Previous: 40, HasEarlier: true},
	}}
	page, err := readEarlierTurns(context.Background(), fake, "key", 100, 2)
	if err != nil {
		t.Fatal(err)
	}
	if fake.calls != 2 {
		t.Fatalf("read %d pages, want 2 (the first two already hold two turns)", fake.calls)
	}
	if got := len(page.Events); got != 4 {
		t.Fatalf("merged %d events, want 4", got)
	}
	if page.Events[0].TurnID != "t2" || page.Events[3].TurnID != "t3" {
		t.Fatalf("pages merged out of order: %+v", page.Events)
	}
	if page.Previous != 60 || !page.HasEarlier {
		t.Fatalf("cursor = %d earlier = %v", page.Previous, page.HasEarlier)
	}
}

// TestEarlierLoadStopsAtTheBeginning: the history end bounds the read even when
// the pages covered fewer turns than asked for.
func TestEarlierLoadStopsAtTheBeginning(t *testing.T) {
	fake := &earlierFake{pages: []source.ConversationWindow{
		{Events: turnEvents(time.Now().UTC(), "t2"), Previous: 20, HasEarlier: true},
		{Events: turnEvents(time.Now().UTC(), "t1"), Previous: 0, HasEarlier: false},
	}}
	page, err := readEarlierTurns(context.Background(), fake, "key", 40, firstConversationTurns)
	if err != nil {
		t.Fatal(err)
	}
	if fake.calls != 2 || page.HasEarlier || page.Previous != 0 {
		t.Fatalf("read %d pages, earlier %v, cursor %d", fake.calls, page.HasEarlier, page.Previous)
	}
}
