//go:build darwin || linux

package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/fleet"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/streamproto"
	"github.com/AllenXu93/oneAgent/turnresult"
	"github.com/AllenXu93/oneAgent/turnview"
)

// The stream is the gateway's push side. A phone opens one WebSocket, asks for
// the session list and the conversations it is showing, and then receives only
// what changed instead of polling whole pages. Every transcript message carries
// the cursor of the stored events it was built from, so a client that already
// holds a transcript can reconnect and ask for the part after it.
const (
	// streamMaxWatches bounds the conversations one connection may follow.
	streamMaxWatches = 8
	// streamDefaultTail is how many stored events seed a fresh transcript. The
	// chat and full views drop or keep events one for one, so this is also
	// roughly the number of entries a client starts with.
	streamDefaultTail = 400
	// streamMaxList bounds the session list one connection may ask for.
	streamMaxList = 1000
	// streamWriteTimeout bounds one frame write; a peer that cannot take a
	// frame must not hold the connection forever.
	streamWriteTimeout = 10 * time.Second
)

type streamChange uint32

const (
	streamTranscript streamChange = 1 << iota
	streamResults
	streamDrafts
	streamRevised
	streamListChanged
	streamReviewChanged
)

// streamHub only schedules the conversations affected by a write. List
// subscribers are independent from viewers of a conversation.
type streamHub struct {
	change chan struct{}
	mu     sync.Mutex
	conns  map[*streamConn]struct{}
}

func newStreamHub() *streamHub {
	return &streamHub{change: make(chan struct{}), conns: map[*streamConn]struct{}{}}
}

func (h *streamHub) add(c *streamConn) {
	h.mu.Lock()
	h.conns[c] = struct{}{}
	h.mu.Unlock()
}

func (h *streamHub) remove(c *streamConn) {
	h.mu.Lock()
	delete(h.conns, c)
	h.mu.Unlock()
}

func (h *streamHub) changes() <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.change
}

func (h *streamHub) publish(ref store.Ref, change streamChange) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if change&(streamListChanged|streamReviewChanged) != 0 {
		close(h.change)
		h.change = make(chan struct{})
	}
	change &^= streamReviewChanged
	if change == 0 {
		return
	}
	for c := range h.conns {
		c.mu.Lock()
		dirty := false
		if c.list != nil && change&streamListChanged != 0 {
			c.listDirty = true
			dirty = true
		}
		for _, w := range c.watches {
			// A machine-level draft change clears snapshots on disconnect.
			if ref != (store.Ref{}) && ref != w.ref && (ref.Engine != "" || ref.Machine != w.ref.Machine) {
				continue
			}
			flags := change &^ streamListChanged
			if !w.deltas {
				flags &^= streamDrafts
			}
			if flags != 0 {
				w.dirty.Or(uint32(flags))
				dirty = true
			}
		}
		c.mu.Unlock()
		if dirty {
			c.kick()
		}
	}
}

// The wire types are shared with gatewayclient, so a daemon or CLI subscribes
// to one protocol instead of one per client.
type (
	streamRequest = streamproto.Request
	streamUpdate  = streamproto.Update
	streamMessage = streamproto.Message
)

// streamList is one connection's list subscription.
type streamList struct {
	limit       int
	sent        map[string]store.Session
	total       int
	initialized bool
}

// streamWatch is one connection's conversation subscription. The push loop is
// its only writer; the read loop only replaces or removes it.
type streamWatch struct {
	key        string
	ref        store.Ref
	resultTurn string
	// turnKey names the row a turn view returns. resultTurn stays empty for it,
	// since the same request field carries two different kinds of name.
	turnKey string
	view    session.View
	tail    int
	resume  int64
	raw     []engine.Event
	shown   []engine.Event
	next    int64
	status  string
	// hasEarlier and previous describe the window the raw events started from.
	// Incremental reads do not repeat them, so the watch keeps them for its
	// summary messages.
	hasEarlier bool
	previous   int64
	// model and effort are the session's fallbacks for usage rows that do not
	// name a model. They are refreshed with the folded window so a summary's
	// per-turn price matches the one the desktop computes locally.
	model       string
	effort      string
	summaries   []turnview.TurnView
	turn        *turnview.Turn
	initialized bool
	// awaitingReplacement preserves an open watch while an uploader replaces
	// its row and events in separate database transactions.
	awaitingReplacement bool
	deltas              bool
	drafts              []engine.Event
	resultState         map[string]turnresult.Reply
	resultTurns         []string
	dirty               atomic.Uint32
	revised             atomic.Bool
}

type streamConn struct {
	g      *Gateway
	ws     *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc
	token  Token

	writeMu sync.Mutex
	wake    chan struct{}

	mu        sync.Mutex
	list      *streamList
	listDirty bool
	watches   map[string]*streamWatch
}

// stream upgrades a request and serves it until the client leaves. The usual
// guard does not apply: after an upgrade the response is a WebSocket, so the
// token is checked before handing the connection over.
func (g *Gateway) stream(w http.ResponseWriter, r *http.Request) {
	_, token, ok := g.authenticate(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "missing or invalid bearer token")
		return
	}
	if token.HandoffOnly {
		writeError(w, http.StatusForbidden, "this token only delegates by reference")
		return
	}
	if token.Ingest && !token.Control {
		writeError(w, http.StatusForbidden, "this token can only upload")
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		CompressionMode: websocket.CompressionContextTakeover,
	})
	if err != nil {
		// Accept has already written the failure.
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	c := &streamConn{
		g: g, ws: ws, ctx: ctx, cancel: cancel, token: token,
		wake: make(chan struct{}, 1), watches: map[string]*streamWatch{},
	}
	g.hub.add(c)
	defer func() {
		c.mu.Lock()
		for _, watch := range c.watches {
			if watch.deltas {
				g.live.watch(watch.ref, false)
			}
		}
		clear(c.watches)
		c.mu.Unlock()
		g.hub.remove(c)
		cancel()
		_ = ws.CloseNow()
	}()
	go c.keepalive()
	go c.pushLoop()
	c.readLoop()
}

func (c *streamConn) readLoop() {
	// A command is tiny; a limit keeps a peer from making the decoder allocate.
	c.ws.SetReadLimit(1 << 20)
	for {
		var req streamRequest
		if err := wsjson.Read(c.ctx, c.ws, &req); err != nil {
			c.cancel()
			return
		}
		switch req.Op {
		case "list":
			c.watchList(req)
		case "watch":
			c.watchSession(req)
		case "unwatch":
			c.unwatch(req.Session)
		default:
			c.send(streamMessage{Type: "error", Message: "unknown op " + req.Op})
		}
	}
}

// keepalive keeps an idle connection open through proxies that drop silent
// sockets. The client does not answer in the protocol; the library's pong does.
func (c *streamConn) keepalive() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
			err := c.ws.Ping(ctx)
			cancel()
			if err != nil {
				c.cancel()
				return
			}
		}
	}
}

func (c *streamConn) kick() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *streamConn) send(msg streamMessage) {
	ctx, cancel := context.WithTimeout(c.ctx, streamWriteTimeout)
	defer cancel()
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := wsjson.Write(ctx, c.ws, msg); err != nil {
		c.cancel()
	}
}

func (c *streamConn) watchList(req streamRequest) {
	limit := req.Limit
	if limit <= 0 {
		limit = 200
	}
	if limit > streamMaxList {
		limit = streamMaxList
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.list == nil || c.list.limit != limit {
		c.list = &streamList{limit: limit, sent: map[string]store.Session{}}
	}
	c.listDirty = true
	c.kick()
}

func (c *streamConn) watchSession(req streamRequest) {
	ref, err := store.ParseRef(req.Session)
	if err != nil {
		c.send(streamMessage{Type: "error", Session: req.Session, Message: err.Error()})
		return
	}
	if !c.g.machineAllowed(ref.Machine) {
		c.send(streamMessage{Type: "error", Session: req.Session, StatusCode: http.StatusForbidden, Message: "machine " + ref.Machine + " is not allowed"})
		return
	}
	view := session.View(req.View)
	switch view {
	case session.ViewDefault, session.ViewChat, session.ViewFull, session.ViewSummary, session.ViewTurn:
	default:
		c.send(streamMessage{Type: "error", Session: req.Session, Message: "view must be chat, full, summary, turn or empty"})
		return
	}
	if view == session.ViewTurn {
		if req.TurnID == "" {
			c.send(streamMessage{Type: "error", Session: req.Session, Message: "a turn view needs turn_id"})
			return
		}
	} else if req.TurnID != "" && !turnresult.ValidID(req.TurnID) {
		c.send(streamMessage{Type: streamproto.TypeError, Session: req.Session, Message: "invalid result turn"})
		return
	}
	tail := req.Tail
	if tail <= 0 {
		// Folded views need enough history to name the rows a client shows.
		// The daemon reads the same window for its summary.
		tail = streamDefaultTail
		if view == session.ViewSummary || view == session.ViewTurn {
			tail = streamproto.MaxWatchTail
		}
	}
	tail = min(tail, streamproto.MaxWatchTail)
	// The default view joins results into calls shown earlier, which a page
	// starting at a cursor cannot do. A resumed default view starts over. The
	// folded views send whole rows — a summary of only the events after a
	// cursor would replace the client's older rows with a partial list — so
	// they restart from a window too. Row keys are stable, so the client can
	// keep its open rows across the reset.
	if req.After > 0 && (view == session.ViewDefault || view == session.ViewSummary || view == session.ViewTurn) {
		req.After = 0
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	deltas := req.Deltas && (c.token.Machine == "" || c.token.Machine == ref.Machine)
	resultTurn, turnKey := req.TurnID, ""
	if view == session.ViewTurn {
		// The same request field names a result turn for the event views and a
		// turn row for this one; only one of the two is in play at a time.
		resultTurn, turnKey = "", req.TurnID
	}
	if existing, ok := c.watches[req.Session]; ok {
		if !req.Reset && existing.view == view && existing.resume == req.After && existing.deltas == deltas && existing.tail == tail && existing.resultTurn == resultTurn && existing.turnKey == turnKey {
			return
		}
		if existing.deltas != deltas {
			c.g.live.watch(ref, deltas)
		}
	} else if len(c.watches) >= streamMaxWatches {
		c.send(streamMessage{Type: "error", Session: req.Session, Message: "too many subscriptions"})
		return
	} else if deltas {
		c.g.live.watch(ref, true)
	}
	c.watches[req.Session] = &streamWatch{
		key: req.Session, ref: ref, resultTurn: resultTurn, turnKey: turnKey, view: view, tail: tail, resume: req.After, deltas: deltas,
	}
	c.watches[req.Session].dirty.Store(uint32(streamTranscript | streamResults | streamDrafts))
	c.kick()
}

func (c *streamConn) unwatch(sessionKey string) {
	c.mu.Lock()
	if watch := c.watches[sessionKey]; watch != nil && watch.deltas {
		c.g.live.watch(watch.ref, false)
	}
	delete(c.watches, sessionKey)
	c.mu.Unlock()
}

// pushLoop recomputes subscriptions after a wake. One goroutine per connection
// serializes its reads and writes, so two uploads cannot interleave a page.
func (c *streamConn) pushLoop() {
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-c.wake:
			c.refresh()
		}
	}
}

func (c *streamConn) refresh() {
	c.mu.Lock()
	var list *streamList
	if c.listDirty {
		list, c.listDirty = c.list, false
	}
	watches := make([]*streamWatch, 0, len(c.watches))
	for _, w := range c.watches {
		if w.dirty.Load() != 0 {
			watches = append(watches, w)
		}
	}
	c.mu.Unlock()

	if list != nil {
		msg, changed, err := c.g.refreshStreamList(c.ctx, list)
		if err != nil {
			if c.ctx.Err() == nil {
				c.send(streamMessage{Type: "error", Message: err.Error()})
			}
		} else if changed {
			c.send(msg)
		}
	}
	for _, w := range watches {
		if c.ctx.Err() != nil {
			return
		}
		flags := streamChange(w.dirty.Swap(0))
		if flags&streamTranscript != 0 {
			if flags&streamRevised != 0 {
				w.revised.Store(true)
			}
			msg, changed, err := c.g.refreshStreamWatch(c.ctx, w)
			if err != nil {
				if !c.current(w) {
					continue
				}
				code := 0
				if streamGone(err) {
					c.removeWatch(w)
					code = http.StatusNotFound
				}
				c.send(streamMessage{Type: "error", Session: w.key, StatusCode: code, Message: err.Error()})
				continue
			}
			if changed && c.current(w) {
				// The folded views carry no event cursors, so the turn-result
				// side channel has nothing to attach to.
				var turns []string
				if w.view != session.ViewSummary && w.view != session.ViewTurn {
					first := max(0, len(w.raw)-streamproto.MaxWatchTail)
					turns = resultTurns(w.raw[first:], w.resultTurn)
				}
				if msg.Reset {
					w.drafts, w.resultState = nil, nil
				}
				if msg.Reset || !slices.Equal(w.resultTurns, turns) {
					w.resultTurns = turns
					flags |= streamResults
				}
				flags |= streamDrafts
				c.send(msg)
			}
		}
		if flags&streamResults != 0 && c.current(w) {
			c.refreshTurnResults(w)
		}
		if flags&streamDrafts != 0 && w.deltas && w.initialized && c.current(w) {
			c.refreshDrafts(w)
		}
	}
}

func (c *streamConn) refreshDrafts(watch *streamWatch) {
	var visible []engine.Event
	drafts, err := c.g.liveSnapshot(c.ctx, watch.ref)
	if err != nil {
		return
	}
	for _, draft := range drafts {
		if draft.Type == engine.TypeThinkingDelta && watch.view != session.ViewFull {
			continue
		}
		complete := slices.ContainsFunc(watch.raw, func(event engine.Event) bool {
			return event.StreamID == draft.StreamID && (event.Type == engine.TypeAssistant || event.Type == engine.TypeThinking)
		})
		if !complete {
			visible = append(visible, draft)
		}
	}
	if !reflect.DeepEqual(watch.drafts, visible) && c.current(watch) {
		watch.drafts = visible
		c.send(streamMessage{Type: streamproto.TypeDrafts, Session: watch.key, View: wireView(watch.view), Events: visible})
	}
}

func wireView(view session.View) string {
	if view == session.ViewDefault {
		return "default"
	}
	return string(view)
}

func (c *streamConn) current(w *streamWatch) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.watches[w.key] == w
}

func (c *streamConn) removeWatch(w *streamWatch) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.watches[w.key] == w {
		if w.deltas {
			c.g.live.watch(w.ref, false)
		}
		delete(c.watches, w.key)
	}
}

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
	return streamMessage{Type: "sessions", Upsert: upsert, Removed: removed, Total: total, Full: full}, true, nil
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
			turn, readErr := g.readStoredTurn(ctx, w)
			if errors.Is(readErr, store.ErrTurnNotFound) {
				return streamMessage{}, false, fmt.Errorf("turn %q is not in the transcript", w.turnKey)
			}
			if readErr != nil {
				return streamMessage{}, false, readErr
			}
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
		// A tool result can change the call entry that was already sent.
		for i := 0; i < len(w.shown); i++ {
			if !reflect.DeepEqual(shown[i], w.shown[i]) {
				msg.Updates = append(msg.Updates, streamUpdate{Index: i, Event: shown[i]})
			}
		}
		if len(shown) > len(w.shown) {
			msg.Events = shown[len(w.shown):]
		}
	default:
		// Entries disappeared: the stored transcript was replaced in a way the
		// cursor did not make obvious.
		msg.Reset = true
		msg.HasEarlier, msg.Previous = &page.HasEarlier, page.Previous
		msg.Events = shown
	}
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
func (g *Gateway) readStoredTurn(ctx context.Context, w *streamWatch) (*turnview.Turn, error) {
	readPage := func(ctx context.Context, before int64, tail int) (store.Transcript, error) {
		p := fleet.ReadParams{Ref: w.ref, Raw: true, SkipCanonical: true, Tail: tail}
		if before > 0 {
			p.Before = before
		}
		return fleet.Read(ctx, g.store, p)
	}
	return fleet.FindTurn(ctx, readPage, w.turnKey, w.model, w.effort)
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
	msg := w.turnMessage(status, next)
	statusChanged := status != w.status
	if w.view == session.ViewSummary {
		summaries := turnview.Summarize(turns)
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
	return page[0].Time.Before(kept[len(kept)-1].Time)
}

// streamGone reports an error that means the session no longer exists, so the
// watch is dropped instead of retried. The stores have no shared sentinel.
func streamGone(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no session")
}
