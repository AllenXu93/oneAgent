//go:build darwin || linux

package gateway

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/fleet"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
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
	// streamMaxTail bounds a client's request for a bigger window.
	streamMaxTail = 4000
	// streamMaxList bounds the session list one connection may ask for.
	streamMaxList = 1000
	// streamWriteTimeout bounds one frame write; a peer that cannot take a
	// frame must not hold the connection forever.
	streamWriteTimeout = 10 * time.Second
)

// streamHub wakes the connections after the store changed. A change anywhere is
// sent to every connection; each one then asks its own subscriptions what
// changed, which keeps the hub free of per-session bookkeeping.
type streamHub struct {
	mu    sync.Mutex
	conns map[*streamConn]struct{}
}

func newStreamHub() *streamHub {
	return &streamHub{conns: map[*streamConn]struct{}{}}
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

// publish tells every connection that the store may have changed. A wake that
// arrives while one is already pending is dropped, so a burst of uploads costs
// one refresh.
func (h *streamHub) publish() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.conns {
		c.kick()
	}
}

// streamRequest is one client command.
type streamRequest struct {
	Op string `json:"op"` // list, watch, unwatch
	// Limit is the session list's size; zero means 200.
	Limit int `json:"limit,omitempty"`
	// Session is machine:engine:native_id for watch and unwatch.
	Session string `json:"session,omitempty"`
	// View is chat, full, or empty for the default view. A watch keeps the view
	// it was created with; ask again with another view to switch.
	View string `json:"view,omitempty"`
	// After resumes a transcript from a cursor the client already holds. Zero
	// starts with a window of the newest events.
	After int64 `json:"after,omitempty"`
	// Tail is the size of that starting window; zero means the default.
	Tail int `json:"tail,omitempty"`
	// Reset asks for a fresh window even when the watch already exists. A
	// client that reloaded the transcript over HTTP uses it so the server's
	// view of what it has sent is rebuilt alongside the client's.
	Reset bool `json:"reset,omitempty"`
}

// streamUpdate replaces one already-sent transcript entry. The default view
// joins a tool result into the call that was shown before it, so a later page
// can change an entry the client already has.
type streamUpdate struct {
	Index int          `json:"index"`
	Event engine.Event `json:"event"`
}

// streamMessage is everything the gateway sends. Type selects the fields:
// "sessions" carries Upsert, Removed and Total; "transcript" carries Session,
// Status, Events, Reset, Updates and Next; "error" carries Session and Message.
type streamMessage struct {
	Type    string `json:"type"`
	Session string `json:"session,omitempty"`
	Status  string `json:"status,omitempty"`
	// Events are entries the client must add to the transcript, or the whole
	// transcript when Reset is set.
	Events []engine.Event `json:"events,omitempty"`
	// Reset tells the client to replace its transcript with Events.
	Reset bool `json:"reset,omitempty"`
	// Updates replace entries the client already has, by index.
	Updates []streamUpdate `json:"updates,omitempty"`
	// Next is the stored-event cursor Events ends at. It is what a client
	// sends back as After when it reconnects.
	Next int64 `json:"next_cursor,omitempty"`
	// Upsert replaces a session row, or adds it.
	Upsert []store.Session `json:"upsert,omitempty"`
	// Removed names rows that no longer match the list.
	Removed []string `json:"removed,omitempty"`
	// Total is how many rows matched before Limit.
	Total int `json:"total,omitempty"`
	// Full marks a list that replaces the client's rows instead of patching
	// them. The first list on a connection is full, so rows removed while the
	// client was away do not linger.
	Full bool `json:"full,omitempty"`
	// Message is an error's text.
	Message string `json:"message,omitempty"`
}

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
	key         string
	ref         store.Ref
	view        session.View
	tail        int
	resume      int64
	raw         []engine.Event
	shown       []engine.Event
	next        int64
	status      string
	initialized bool
}

type streamConn struct {
	g      *Gateway
	ws     *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc

	writeMu sync.Mutex
	wake    chan struct{}

	mu      sync.Mutex
	list    *streamList
	watches map[string]*streamWatch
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
		g: g, ws: ws, ctx: ctx, cancel: cancel,
		wake: make(chan struct{}, 1), watches: map[string]*streamWatch{},
	}
	g.hub.add(c)
	defer func() {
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
		c.kick()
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
	if c.list == nil {
		c.list = &streamList{limit: limit, sent: map[string]store.Session{}}
		return
	}
	c.list.limit = limit
}

func (c *streamConn) watchSession(req streamRequest) {
	ref, err := store.ParseRef(req.Session)
	if err != nil {
		c.send(streamMessage{Type: "error", Session: req.Session, Message: err.Error()})
		return
	}
	if !c.g.machineAllowed(ref.Machine) {
		c.send(streamMessage{Type: "error", Session: req.Session, Message: "machine " + ref.Machine + " is not allowed"})
		return
	}
	view := session.View(req.View)
	switch view {
	case session.ViewDefault, session.ViewChat, session.ViewFull:
	default:
		c.send(streamMessage{Type: "error", Session: req.Session, Message: "view must be chat, full or empty"})
		return
	}
	tail := req.Tail
	if tail <= 0 {
		tail = streamDefaultTail
	}
	if tail > streamMaxTail {
		tail = streamMaxTail
	}
	// The default view joins results into calls shown earlier, which a page
	// starting at a cursor cannot do. A resumed default view starts over.
	if view == session.ViewDefault && req.After > 0 {
		req.After = 0
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if existing, ok := c.watches[req.Session]; ok {
		if !req.Reset && existing.view == view && existing.resume == req.After && existing.initialized {
			return
		}
	} else if len(c.watches) >= streamMaxWatches {
		c.send(streamMessage{Type: "error", Session: req.Session, Message: "too many subscriptions"})
		return
	}
	c.watches[req.Session] = &streamWatch{
		key: req.Session, ref: ref, view: view, tail: tail, resume: req.After,
	}
}

func (c *streamConn) unwatch(sessionKey string) {
	c.mu.Lock()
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
	list := c.list
	watches := make([]*streamWatch, 0, len(c.watches))
	for _, w := range c.watches {
		watches = append(watches, w)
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
		msg, changed, err := c.g.refreshStreamWatch(c.ctx, w)
		if err != nil {
			if !c.current(w) {
				continue
			}
			if streamGone(err) {
				c.removeWatch(w)
			}
			c.send(streamMessage{Type: "error", Session: w.key, Message: err.Error()})
			continue
		}
		if changed && c.current(w) {
			c.send(msg)
		}
	}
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
	p := fleet.ReadParams{Ref: w.ref, Raw: true, SkipCanonical: true}
	resumed := false
	switch {
	case w.initialized:
		p.After = w.next
	case w.resume > 0:
		p.After, resumed = w.resume, true
	default:
		p.Tail = w.tail
	}
	page, err := fleet.Read(ctx, g.store, p)
	if err != nil {
		return streamMessage{}, false, err
	}

	reset := !w.initialized
	if reset {
		w.raw = nil
	} else if resetsTranscript(w.raw, page.Events) {
		page, err = fleet.Read(ctx, g.store, fleet.ReadParams{Ref: w.ref, Raw: true, SkipCanonical: true, Tail: w.tail})
		if err != nil {
			return streamMessage{}, false, err
		}
		w.raw = nil
		reset = true
	}

	statusChanged := page.Status != w.status
	if len(page.Events) == 0 && !reset && !statusChanged {
		return streamMessage{}, false, nil
	}

	w.raw = engine.Canonicalize(append(w.raw, page.Events...))
	shown := session.Project(store.Transcript{Events: w.raw}, w.view).Events
	msg := streamMessage{Type: "transcript", Session: w.key, Status: page.Status, Next: page.Next}

	switch {
	case reset && resumed:
		// The client holds an earlier page. The events after its cursor are the
		// part it is missing, so append them rather than replace its cache.
		msg.Events = shown
	case reset:
		msg.Reset = true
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
		msg.Events = shown
	}
	w.shown, w.next, w.status, w.initialized = shown, page.Next, page.Status, true
	return msg, true, nil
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
