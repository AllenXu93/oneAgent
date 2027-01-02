package view

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/present"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

const (
	firstConversationPage = 200
	// firstConversationTurns is the least number of turns one earlier load
	// covers. A page of events can belong to a single long turn, which adds no
	// row for the reader to scroll into; reading on until several turns are
	// covered keeps one gesture from stalling.
	firstConversationTurns = 8
	// earlierReads bounds one load, so a long history cannot turn a scroll
	// into an unbounded read.
	earlierReads = 8
	// deltaFrame is how long deltas gather before one repaint. A burst of
	// tokens then costs one frame instead of one frame per token. A frame
	// rebuilds the whole window, sidebar included, and a large library makes
	// that several milliseconds: repainting on every display frame costs more
	// CPU than the text is worth, and one frame per 33 ms still reads as live.
	deltaFrame = 33 * time.Millisecond
)

// loadEarlierRows is how near the top of the transcript the reader is when
// the pane asks for the rest of the history: the rows at the top are the
// oldest it shows.
const loadEarlierRows = 2

type windowFollower interface {
	FollowWindow(context.Context, string, int, func(source.ConversationWindow)) error
}

type earlierReader interface {
	ReadEarlier(context.Context, string, int64, int) (source.ConversationWindow, error)
}

type conversationFeed struct {
	key        string
	ctx        context.Context
	cancel     context.CancelFunc
	tail       int
	loading    bool
	loadError  string
	hasEarlier bool
	loaded     int
	previous   int64
	base       int64
	earlier    []engine.Event
	recent     []engine.Event
	paging     bool
	drafts     bool
	// armed lets a page loaded at the top bring the next one: the list keeps
	// the reader's row in place, so right after a page they are still near
	// the top. They arm it again by scrolling away or further up.
	armed bool
	// top is the first row the list showed in the last frame.
	top int
	// chain reads on when the page just loaded left the reader at the top
	// with nothing new above: a page of events can belong to the turn already
	// on screen, adding no row to scroll into, and then scrolling up cannot
	// ask for the rest.
	chain bool
	// settle skips the frame that builds the rows a page added: it reads the
	// layout from before the page, and only the frame after it shows where
	// the reader ended up.
	settle bool
	// cost is the whole session's usage, so the header's price does not grow
	// with each page read above. costFull says the whole transcript was read;
	// a retry happens the next time the reader asks for a page.
	cost        *sessionCost
	costLoading bool
	costFailed  bool
	costFull    bool
	// Summary mode folds the conversation on the daemon: the window keeps the
	// folded rows, folds only the live tail, and requests a turn for a visible
	// clipped reply or when the reader opens the steps. Without summaries,
	// the window folds the transcript itself.
	summaries      []turnview.TurnView
	replyPreviews  map[string]*turnview.TurnView
	summaryMode    bool
	summaryPending bool
	summaryPrev    int64
	summaryEarlier bool
	// loadedTurns holds the turns the reader opened, kept across rebuilds so a
	// row does not fold back the moment a live frame arrives.
	loadedTurns  map[string]*model.Turn
	loadingTurns map[string]bool
	turnErrors   map[string]string
	// summaryTurns and summarySeen price the whole session from the summary
	// pages, counting each turn once. summaryCostDone says every page has been
	// read. summaryGen makes a read started before a reset apply nothing.
	summaryTurns    map[string]model.CostSummary
	summarySeen     map[string]bool
	summaryCostDone bool
	costSweep       bool
	summaryGen      int
	// revision is the transcript revision of the last cached frame that named
	// one. A cached frame without a comparable revision is never treated as
	// stale by its event count.
	revision int64
	// applied is how many of the window's events the detail already shows, and
	// anchor is the last of them. A window that moved or a reconnect that
	// restarted the stream is caught by the anchor before an event is folded
	// into a prefix the detail does not actually hold.
	applied int
	anchor  engine.Event
	// idle says the follow is not running, so a read outside it is needed.
	idle bool
	// Deltas are gathered here off the window thread and applied together on
	// the next frame. mu guards the fields below.
	mu             sync.Mutex
	pending        []engine.Event
	flushScheduled bool
	// repairing asks for one full read after a delta could not be applied in
	// place, so the screen catches up without rebuilding on every frame.
	repairing bool
}

// autoloadEarlier runs on the window thread after the transcript is built.
// Reading back to the top of the pane asks for the rest of the history, as
// the mobile client does: the list reports the rows it shows, and a reader
// who scrolls to the oldest of them gets the page before it. Rows loaded
// that way go above the reader's row, which the list keeps in place, so the
// pane does not jump away from what they are reading.
func (a *App) autoloadEarlier(rows int) {
	feed := a.conversationFeed
	if feed == nil || feed.key != a.selected || !feed.earlierAvailable() ||
		feed.loading || feed.paging || feed.loadError != "" {
		return
	}
	src, ok := a.src.(windowFollower)
	if !ok {
		return
	}
	if target := a.completions.target; target.Session == feed.key && target.TurnID != "" {
		// A timeline entry can be older than the first summary page.
		a.loadEarlier(src, feed)
		return
	}
	first, last := a.chat.Visible()
	if last < first {
		return
	}
	if feed.pageAbove(first, last, rows) {
		a.loadEarlier(src, feed)
	}
}

// pageAbove reports whether a frame showing rows first..last of rows asks for
// the page before it, and remembers what the next frame needs to know.
func (feed *conversationFeed) pageAbove(first, last, rows int) bool {
	if feed.settle {
		// The frame that lays out the rows a page added still reads the
		// layout from before it; the frame after shows where the reader is.
		feed.settle = false
		return false
	}
	// A transcript shorter than the pane has room for the page before it and
	// nothing above it to scroll into, so it reads on until it fills.
	short := first == 0 && last >= rows-1
	atTop := short || first <= loadEarlierRows
	if feed.chain {
		// The page just read added nothing above, so the reader is still at
		// the top and scrolling further up cannot ask for the rest.
		feed.chain = false
		if atTop {
			return true
		}
	}
	// A page read at the top leaves the reader's row at the top: the same
	// rows are still shown, now with older ones above. Arm the next page
	// once they scroll away or further up, so one page does not chain into
	// the next on its own. The first row being in view is the top itself,
	// whatever the last one is.
	if short || first == 0 || first > loadEarlierRows || feed.top > first {
		feed.armed = true
	}
	feed.top = first
	if feed.armed && atTop {
		feed.armed = false
		return true
	}
	return false
}

// readEarlierTurns reads pages until they cover want distinct turns, so a page
// boundary does not decide how much of the conversation one scroll reveals.
// The pages are merged into one window in transcript order.
func readEarlierTurns(ctx context.Context, reader earlierReader, key string, before int64, want int) (source.ConversationWindow, error) {
	var merged source.ConversationWindow
	for read := 0; read < earlierReads && before != 0; read++ {
		page, err := reader.ReadEarlier(ctx, key, before, firstConversationPage)
		if err != nil {
			return merged, err
		}
		merged.Events = append(page.Events, merged.Events...)
		merged.Results = append(merged.Results, page.Results...)
		merged.Previous, merged.HasEarlier = page.Previous, page.HasEarlier
		// A page that did not move the cursor would read the same events
		// again; stop there instead of looping.
		if !page.HasEarlier || page.Previous == before || turnview.CountTurns(merged.Events) >= want {
			break
		}
		before = page.Previous
	}
	return merged, nil
}

func (a *App) loadEarlier(src windowFollower, feed *conversationFeed) {
	if summary, ok := a.src.(summarySource); ok && feed.summaryMode {
		a.loadEarlierSummary(summary, feed)
		return
	}
	reader, ok := src.(earlierReader)
	if !ok || feed.previous == 0 {
		a.startConversationFeed(src, feed.key, feed.tail*2)
		return
	}
	before := feed.previous
	feed.paging, feed.loadError = true, ""
	win := a.win
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		page, err := readEarlierTurns(ctx, reader, feed.key, before, firstConversationTurns)
		win.Update(func() {
			if a.conversationFeed != feed || !feed.paging {
				return
			}
			if feed.previous != before {
				// The window moved below this page while it was read, so the
				// page belongs above a history the feed no longer holds. Drop
				// it but clear the load: leaving paging set would stop every
				// later page from being asked for.
				feed.paging = false
				win.Invalidate()
				return
			}
			feed.paging = false
			if errors.Is(err, store.ErrHistoryCursor) {
				a.startConversationFeed(src, feed.key, firstConversationPage)
				return
			}
			if err != nil {
				feed.loadError = err.Error()
			} else if row, ok := a.session(feed.key); ok {
				before := firstTurnKey(a.details[feed.key])
				feed.earlier = slices.Concat(page.Events, feed.earlier)
				feed.previous, feed.hasEarlier = page.Previous, page.HasEarlier
				if feed.cost != nil {
					feed.cost.add(page.Events)
				}
				a.applyEvents(row, engine.TranscriptWindow(slices.Concat(feed.earlier, feed.recent)))
				a.applySessionCost(feed.key, a.details[feed.key], feed.cost, feed.costFull || !feed.hasEarlier)
				a.applyTurnResults(feed.key, page.Results)
				if feed.hasEarlier {
					// A failed whole read is tried again when the reader asks
					// for another page.
					a.loadSessionCost(feed, feed.key, true)
				}
				// A page that adds no turn leaves the list unchanged, and no
				// frame follows to notice the reader is still at the top:
				// read on from this one. Otherwise the next layout has the
				// answer, one frame later.
				added := firstTurnKey(a.details[feed.key]) != before
				feed.chain, feed.settle = len(page.Events) > 0, added
			}
			win.Invalidate()
		})
	}()
}

func (a *App) stopConversationFeed() {
	if feed := a.conversationFeed; feed != nil {
		feed.cancel()
		a.conversationFeed = nil
		if feed.drafts {
			delete(a.details, feed.key)
			if a.selected == feed.key {
				a.detail = nil
			}
		}
	}
}

// syncConversationFeed runs on the window thread when the visible pane changes.
func (a *App) syncConversationFeed() {
	src, ok := a.src.(windowFollower)
	if !ok || a.win == nil {
		return
	}
	key := a.selected
	if key == "" || a.settings != nil || a.newChat != nil || a.assistant != nil || a.recap != nil || a.shellAt(key) != nil {
		a.stopConversationFeed()
		return
	}
	if a.conversationFeed != nil && a.conversationFeed.key == key {
		return
	}
	a.startConversationFeed(src, key, firstConversationPage)
}

func (a *App) startConversationFeed(src windowFollower, key string, tail int) {
	ctx, cancel := context.WithCancel(context.Background())
	feed := &conversationFeed{key: key, ctx: ctx, cancel: cancel, tail: tail, loading: true}
	if previous := a.conversationFeed; previous != nil && previous.key == key {
		previous.cancel()
		feed.loaded, feed.drafts, feed.hasEarlier = previous.loaded, previous.drafts, previous.hasEarlier
		feed.revision = previous.revision
	} else {
		a.stopConversationFeed()
	}
	a.conversationFeed = feed
	a.detailLoading = a.detail == nil
	// The folded rows are what the pane shows; the follow below only carries
	// the live tail that is folded on top of them.
	if summary, ok := a.src.(summarySource); ok {
		a.startSummary(feed, summary)
	}
	win := a.win
	go func() {
		for ctx.Err() == nil {
			err := src.FollowWindow(ctx, key, tail, func(page source.ConversationWindow) {
				a.followFrame(win, feed, key, page)
			})
			if ctx.Err() != nil {
				return
			}
			win.Update(func() {
				if a.conversationFeed == feed {
					feed.idle = true
					win.Invalidate()
				}
			})
			if err != nil {
				win.Update(func() {
					if a.conversationFeed != feed {
						return
					}
					if feed.loading {
						feed.loading, feed.loadError = false, err.Error()
					}
					if a.detail == nil && a.detailErr == "" {
						a.detailLoading = false
						a.detailErr = err.Error()
					}
					win.Invalidate()
				})
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}()
}

// frameUpdater posts one change to the window; tests run it at once.
type frameUpdater interface{ Update(func()) }

// followFrame takes one push from the window feed. A frame of nothing but
// deltas only lengthens the live turn, so it is gathered for the next frame;
// everything else goes to the window thread. A delta frame can still carry a
// status change and turn results, which are applied without a rebuild.
func (a *App) followFrame(win frameUpdater, feed *conversationFeed, key string, page source.ConversationWindow) {
	if len(page.Delta) > 0 && page.Events == nil && !page.Reset && !page.Revoked {
		a.queueDeltas(feed, key, page.Delta)
		if len(page.Results) > 0 || page.Status != "" {
			postFrame(win, func() { a.applyDeltaExtras(feed, key, page.Status, page.Results) })
		}
		return
	}
	postFrame(win, func() { a.applyWindowFrame(feed, key, page) })
}

// postFrame hands one change to the window thread, or runs it now when there
// is no window (tests).
func postFrame(win frameUpdater, fn func()) {
	if win != nil {
		win.Update(fn)
		return
	}
	fn()
}

// applyDeltaExtras takes what a delta frame carried besides its text: the
// session's status and the turn results, which a text-only path would drop.
func (a *App) applyDeltaExtras(feed *conversationFeed, key, status string, results []turnresult.Update) {
	if a.conversationFeed != feed || a.selected != key {
		return
	}
	if status != "" {
		if row, ok := a.session(key); ok {
			row.Status = status
			if d := a.details[key]; d != nil {
				d.Session = row
				a.observeLiveTurn(d)
			}
		}
	}
	if len(results) > 0 {
		a.applyTurnResults(key, results)
	}
	if a.win != nil {
		a.win.Invalidate()
	}
}

// queueDeltas gathers live deltas off the window thread and asks for one
// repaint per frame. The deltas themselves keep their arrival order.
func (a *App) queueDeltas(feed *conversationFeed, key string, deltas []engine.Event) {
	feed.mu.Lock()
	feed.pending = append(feed.pending, deltas...)
	schedule := !feed.flushScheduled
	feed.flushScheduled = true
	feed.mu.Unlock()
	if !schedule {
		return
	}
	win := a.win
	if win == nil {
		a.onMain(func() { a.flushDeltas(feed, key) })
		return
	}
	time.AfterFunc(deltaFrame, func() {
		win.Update(func() { a.flushDeltas(feed, key) })
	})
}

// flushDeltas applies the gathered deltas to the live turn in place. A delta
// that does not fit the detail — a new turn, or a stream the view has not seen
// — asks for one full read; the transcript is never rebuilt for a token.
func (a *App) flushDeltas(feed *conversationFeed, key string) {
	feed.mu.Lock()
	deltas := feed.pending
	feed.pending = nil
	feed.flushScheduled = false
	feed.mu.Unlock()
	if len(deltas) == 0 || a.conversationFeed != feed || a.selected != key {
		return
	}
	feed.idle = false
	d := a.details[key]
	ok := d != nil
	for _, event := range deltas {
		feed.recent = mergeRecent(feed.recent, event)
		if ok && !present.ApplyDelta(d, event) {
			ok = false
		}
	}
	if ok {
		// The detail now holds text no stored event confirms yet. Leaving the
		// session must drop it, or reopening would show the old draft until
		// the next read replaces it.
		feed.drafts = true
	} else {
		a.repairWindow(feed, key)
	}
	if a.win != nil {
		a.win.Invalidate()
	}
}

// windowReader rereads the window a follow reads, so a repair keeps the same
// tail and page cursors as the stream instead of pulling in the whole
// transcript.
type windowReader interface {
	ReadWindow(context.Context, string, int) (source.ConversationWindow, error)
}

// repairWindow rereads the window after the view could not apply a delta in
// place, so the screen catches up without reading the whole transcript. The
// window read replaces the detail through the same path as a followed frame,
// which keeps paging and the history boundary consistent.
func (a *App) repairWindow(feed *conversationFeed, key string) {
	if feed.repairing {
		return
	}
	reader, ok := a.src.(windowReader)
	if !ok {
		return
	}
	feed.repairing = true
	base := feed.ctx
	if base == nil {
		base = context.Background()
	}
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		ctx, cancel := context.WithTimeout(base, 20*time.Second)
		defer cancel()
		page, err := reader.ReadWindow(ctx, key, feed.tail)
		a.onMain(func() {
			feed.repairing = false
			// An empty answer says nothing about the window; the next frame or
			// the final read still repairs it, so the screen keeps what it has.
			if a.conversationFeed != feed || a.selected != key || err != nil || page.Events == nil {
				return
			}
			// The detail is behind whatever the window holds; rebuild it from
			// the window rather than folding the page in.
			feed.applied, feed.anchor = 0, engine.Event{}
			a.applyWindowFrame(feed, key, page)
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// applyWindowFrame shows one full window, marking the points where the whole
// conversation must be rebuilt: the first window, a reset, a turn boundary, or
// a page read above.
func (a *App) applyWindowFrame(feed *conversationFeed, key string, page source.ConversationWindow) {
	if a.conversationFeed != feed || a.selected != key {
		return
	}
	win := a.win
	if !page.Cached {
		feed.idle = false
	}
	if page.Revoked {
		a.closeTrace()
		a.dropPendingDeltas(feed)
		feed.resetSummaryState()
		feed.earlier, feed.recent, feed.paging = nil, nil, false
		feed.previous, feed.hasEarlier = 0, false
		a.clearTurnResults()
		delete(a.details, key)
		delete(a.costs, key)
		a.detail = nil
		a.detailLoading = false
		a.detailErr = "会话已删除或无权读取"
		if win != nil {
			win.Invalidate()
		}
		return
	}
	if len(page.Results) > 0 && page.Events == nil && len(page.Delta) == 0 && page.Status == "" {
		a.applyTurnResults(key, page.Results)
		if win != nil {
			win.Invalidate()
		}
		return
	}
	// A reconnect or status heartbeat can resend the same window. A reset
	// still matters if it can replace earlier history outside that window.
	resetEarlier := page.Reset && (page.HasEarlier || len(feed.earlier) > 0 || feed.summaryEarlier)
	if a.detail != nil && !feed.drafts && len(page.Events) > 0 && len(page.Delta) == 0 &&
		!resetEarlier && page.Previous == feed.base && (page.Status == "" || page.Status == a.detail.Session.Status) &&
		reflect.DeepEqual(page.Events, feed.recent) {
		if !page.Cached {
			feed.loading, feed.loadError = false, ""
		}
		a.applyTurnResults(key, page.Results)
		if win != nil {
			win.Invalidate()
		}
		return
	}
	// Deltas gathered before this frame belong before it. A full window already
	// holds them, but applying them first keeps a results-only frame from
	// dropping text that arrived with it.
	if page.Events == nil && !page.Reset {
		a.flushDeltas(feed, key)
	} else {
		a.dropPendingDeltas(feed)
	}
	row, ok := a.session(key)
	if !ok {
		return
	}
	if feed.cost == nil {
		feed.cost = newSessionCost(row.Model)
	}
	// The price covers the whole session even when this push only repeats the
	// window already on screen.
	if page.HasEarlier && !feed.summaryPending && !feed.summaryMode {
		a.loadSessionCost(feed, key, false)
	}
	// A cached frame's event count says nothing about freshness. Only a
	// revision both frames share can make it stale.
	if page.Cached && a.detail != nil && feed.revision != 0 &&
		page.Revision == feed.revision && len(page.Events) <= feed.loaded {
		return
	}
	if page.Revision != 0 {
		feed.revision = page.Revision
	}
	if page.Status != "" && !page.Cached {
		row.Status = page.Status
	}
	if tr := a.tracePane; tr != nil && tr.session.Key == key && (page.Reset || len(page.Events) > 0) {
		tr.changed = true
	}
	// A window that only grew at its end folds into the live turn in place.
	// A turn boundary, a reset, paging, or an event the live turn cannot hold
	// rebuilds the window below.
	if a.applyWindowInPlace(feed, key, page, row) {
		if win != nil {
			win.Invalidate()
		}
		return
	}
	// A tail longer than the first page is the window growing to older
	// messages.
	widened := feed.tail > firstConversationPage
	feed.loaded = len(page.Events)
	if page.Reset {
		a.resetSummary(feed)
	}
	if page.Reset || (feed.base != 0 && page.Previous != feed.base) || len(feed.earlier) == 0 && !feed.paging {
		feed.earlier, feed.paging = nil, false
		feed.previous, feed.hasEarlier = page.Previous, page.HasEarlier
	}
	feed.base, feed.recent = page.Previous, page.Events
	// A page is a window of its own, so a widened one has all it asked for:
	// the live stream only adds to it.
	if feed.loading && (!page.Cached || widened) {
		feed.loading, feed.loadError = false, ""
	}
	feed.drafts = slices.ContainsFunc(page.Events, func(event engine.Event) bool {
		return event.Type == engine.TypeAssistantDelta || event.Type == engine.TypeThinkingDelta
	})
	if !feed.summaryPending && !feed.summaryMode {
		feed.cost.add(page.Events)
	}
	a.applyEvents(row, engine.TranscriptWindow(slices.Concat(feed.earlier, feed.recent)))
	feed.applied, feed.anchor = len(feed.recent), engine.Event{}
	if n := len(feed.recent); n > 0 {
		feed.anchor = feed.recent[n-1]
	}
	if !feed.summaryPending && !feed.summaryMode {
		a.applySessionCost(key, a.details[key], feed.cost, feed.costFull || !feed.hasEarlier)
	}
	if len(page.Results) > 0 {
		a.applyTurnResults(key, page.Results)
	}
	a.detailLoading = false
	if !page.Cached {
		at := row.Updated
		for _, event := range page.Events {
			if event.Type != engine.TypeAssistantDelta && event.Type != engine.TypeThinkingDelta && event.Time.After(at) {
				at = event.Time
			}
		}
		a.markRead(key, at)
	}
	if win != nil {
		win.Invalidate()
	}
}

// applyWindowInPlace folds a window that only extends the live turn into the
// detail, following the same rules Detail uses for a whole transcript. A
// tool-dense turn then costs one block per event instead of a rebuild of the
// whole conversation per frame. It reports false for the frames that must
// rebuild: the first window, a reset, a page read above, a new turn, and any
// event the live turn cannot hold.
func (a *App) applyWindowInPlace(feed *conversationFeed, key string, page source.ConversationWindow, row model.Session) bool {
	if page.Cached || page.Reset || page.Events == nil || feed.applied <= 0 || feed.loading {
		return false
	}
	if len(page.Events) < feed.applied {
		return false
	}
	if feed.base != 0 && page.Previous != feed.base {
		return false
	}
	// The event the last frame ended on is the anchor: if the window no longer
	// holds the same one, it moved or restarted, and only a rebuild can place
	// it. Its text is left out because a streaming draft keeps growing; the
	// stored events before it never change.
	anchor := page.Events[feed.applied-1]
	if !sameEvent(anchor, feed.anchor) {
		return false
	}
	d := a.details[key]
	if d == nil || len(d.Turns) == 0 {
		return false
	}
	// The anchor may have been replaced by the finished message of the block
	// it was streaming; any other event there is already on screen.
	switch engine.NormalizeType(anchor.Type) {
	case engine.TypeAssistant, engine.TypeThinking:
		if present.StreamingBlock(d, anchor.StreamID) && !present.ApplyEvent(d, anchor) {
			return false
		}
	}
	fresh := page.Events[feed.applied:]
	live := d.Turns[len(d.Turns)-1]
	for _, e := range fresh {
		if present.TurnKey(e) != live.Key || !present.ApplyEvent(d, e) {
			return false
		}
		switch engine.NormalizeType(e.Type) {
		case engine.TypeAssistantDelta, engine.TypeThinkingDelta:
			feed.drafts = true
		}
	}
	// The detail now shows the whole window; record it so the next frame is
	// compared against the same one.
	feed.loaded = len(page.Events)
	feed.recent = page.Events
	feed.base = page.Previous
	// The window keeps naming its own start on every frame of a live turn.
	// Once a page has been read above it, the paging cursor is older than
	// that start: taking the window's cursor back would reread the page just
	// loaded, and the reader could never get further up.
	if len(feed.earlier) == 0 {
		feed.previous, feed.hasEarlier = page.Previous, page.HasEarlier
	}
	feed.applied = len(page.Events)
	feed.anchor = page.Events[len(page.Events)-1]
	if session.Terminal(row.Status) {
		// A finished transcript holds no temporary draft.
		feed.drafts = false
	}
	d.Session = row
	if through := readThrough(row, fresh); through.After(d.LoadedThrough) {
		d.LoadedThrough = through
	}
	if !feed.summaryPending && !feed.summaryMode {
		feed.cost.add(fresh)
		a.applySessionCost(key, d, feed.cost, feed.costFull || !feed.hasEarlier)
	} else {
		a.applySummaryCost(feed, d)
	}
	a.observeLiveTurn(d)
	a.dropStartedPending(d, fresh)
	a.retractUnsent(d)
	if echo, ok := a.echo[key]; ok && echoLanded(echo, fresh) {
		delete(a.echo, key)
	}
	if len(page.Results) > 0 {
		a.applyTurnResults(key, page.Results)
	}
	a.detailLoading = false
	at := row.Updated
	for _, event := range fresh {
		if event.Type != engine.TypeAssistantDelta && event.Type != engine.TypeThinkingDelta && event.Time.After(at) {
			at = event.Time
		}
	}
	a.markRead(key, at)
	return true
}

// sameEvent reports whether two window events are the same transcript entry.
// A streaming draft keeps growing, so its text is left out; every other event
// is stored once and compared in full.
func sameEvent(a, b engine.Event) bool {
	kind := engine.NormalizeType(a.Type)
	if kind != engine.NormalizeType(b.Type) ||
		a.TurnID != b.TurnID || a.Turn != b.Turn ||
		a.StreamID != b.StreamID || a.CallID != b.CallID ||
		a.MessageID != b.MessageID || a.NativeMessageID != b.NativeMessageID {
		return false
	}
	switch kind {
	case engine.TypeAssistantDelta, engine.TypeThinkingDelta:
		return true
	}
	return a.Text == b.Text
}

// dropPendingDeltas forgets deltas a full frame has already absorbed, so a
// later flush cannot apply them twice.
func (a *App) dropPendingDeltas(feed *conversationFeed) {
	feed.mu.Lock()
	feed.pending = nil
	feed.mu.Unlock()
}

// mergeRecent folds a delta gathered by the window with the same rule the
// source and the turn builder use, so a full rebuild after paging up still
// holds the live turn's text.
func mergeRecent(events []engine.Event, event engine.Event) []engine.Event {
	return turnview.MergeWindowEvent(events, event)
}
