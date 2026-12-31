//go:build darwin || linux

package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/gatewayhttp"
	"github.com/AllenXu93/oneAgent/pkg/streamproto"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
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
	streamWorkspacesChanged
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
		if change&streamWorkspacesChanged != 0 {
			c.workspacesDirty = true
			dirty = true
		}
		if c.list != nil && change&streamListChanged != 0 {
			c.listDirty = true
			dirty = true
		}
		for _, w := range c.watches {
			// A machine-level draft change clears snapshots on disconnect.
			if ref != (store.Ref{}) && ref != w.ref && (ref.Engine != "" || ref.Machine != w.ref.Machine) {
				continue
			}
			flags := change &^ (streamListChanged | streamWorkspacesChanged)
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
	turnKey    string
	view       session.View
	tail       int
	resume     int64
	base       *streamproto.HistoryBase
	checkpoint bool
	raw        []engine.Event
	shown      []engine.Event
	next       int64
	status     string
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
	drafts              streamproto.DraftState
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

	mu              sync.Mutex
	list            *streamList
	listDirty       bool
	workspacesDirty bool
	watches         map[string]*streamWatch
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
	ws, err := gatewayhttp.AcceptStream(w, r)
	if err != nil {
		// Accept has already written the failure.
		return
	}
	g.serveStream(r, ws, token)
}

// Browsers cannot set an Authorization header on WebSocket. Keep the token
// out of URLs, cookies and subprotocols. Accept checks Origin against Host.
// Only the first small, uncompressed text message can authenticate the peer.
// No hub registration or subscriptions are allowed before authorization.
func (g *Gateway) browserStream(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{gatewayhttp.SessionProtocol, gatewayhttp.DeltaProtocol}})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	if !gatewayhttp.DraftPatches(ws) {
		return
	}
	ws.SetReadLimit(8192)
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	typ, data, err := ws.Read(ctx)
	if err != nil || typ != websocket.MessageText {
		return
	}
	var auth struct {
		Token string `json:"token"`
	}
	if json.Unmarshal(data, &auth) != nil || auth.Token == "" {
		return
	}
	_, token, ok := g.lookupToken(auth.Token)
	if !ok || token.HandoffOnly || (token.Ingest && !token.Control) {
		_ = ws.Close(websocket.StatusPolicyViolation, "unauthorized")
		return
	}
	g.serveStream(r, ws, token)
}

func (g *Gateway) serveStream(r *http.Request, ws *websocket.Conn, token Token) {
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
			c.mu.Lock()
			refreshList := c.list != nil && c.list.limit == 0
			if refreshList {
				// Inferred native status can age out without an upload.
				c.listDirty = true
			}
			c.mu.Unlock()
			if refreshList {
				c.kick()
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
	if err := gatewayhttp.WriteMessage(ctx, c.ws, msg); err != nil {
		c.cancel()
	}
}

func (c *streamConn) watchList(req streamRequest) {
	limit := req.Limit
	switch {
	case req.AllSessions:
		limit = 0
	case limit <= 0:
		limit = 200
	case limit > streamMaxList:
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
	if view == session.ViewSummary || view == session.ViewTurn {
		req.Checkpoint = false
	}
	if req.Reset || req.After != 0 || (view != session.ViewFull && !req.Checkpoint) {
		req.Resume = nil
	}
	if existing, ok := c.watches[req.Session]; ok {
		if !req.Reset && existing.checkpoint == req.Checkpoint && reflect.DeepEqual(existing.base, req.Resume) && existing.view == view && existing.resume == req.After && existing.deltas == deltas && existing.tail == tail && existing.resultTurn == resultTurn && existing.turnKey == turnKey {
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
		key: req.Session, ref: ref, resultTurn: resultTurn, turnKey: turnKey, view: view, tail: tail, resume: req.After, base: req.Resume, checkpoint: req.Checkpoint, deltas: deltas,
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
	workspacesChanged := c.workspacesDirty
	c.workspacesDirty = false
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

	if workspacesChanged {
		c.send(streamMessage{Type: streamproto.TypeWorkspacesChanged})
	}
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
					w.drafts, w.resultState = streamproto.DraftState{}, nil
				}
				if msg.Reset || !slices.Equal(w.resultTurns, turns) {
					w.resultTurns = turns
					flags |= streamResults
				}
				flags |= streamDrafts
				if w.checkpoint {
					msg.Checkpoint = streamproto.NewHistoryBase(w.next, w.raw)
				}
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
	if !reflect.DeepEqual(watch.drafts.Events, visible) && c.current(watch) {
		msg := streamMessage{Type: streamproto.TypeDrafts, Session: watch.key, View: wireView(watch.view), Events: visible}
		if gatewayhttp.DraftPatches(c.ws) {
			msg, watch.drafts = watch.drafts.Encode(msg)
		} else {
			watch.drafts.Events = visible
		}
		c.send(msg)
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
