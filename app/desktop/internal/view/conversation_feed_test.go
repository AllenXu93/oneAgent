package view

import "testing"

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
