//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/pkg/streamproto"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// The daemon is an ordinary client of the gateway's push stream. One connection
// carries the remote session list and the remote transcripts a window has
// open, so a window never polls the gateway itself, and the same protocol
// serves any other CLI that wants it.

const (
	// remoteListLimit is how many rows the daemon subscribes to. It is the
	// gateway's own maximum.
	remoteListLimit = 1000
	// remoteWatchTail seeds a remote transcript. It is the same window the
	// gateway gives any other client.
	remoteWatchTail = 400
	// remoteWatchReady is how long a follower waits for the gateway to send the
	// first page before it gives up and lets its client fall back.
	remoteWatchReady = 10 * time.Second
)

// errNoGatewayStream means the gateway client cannot push at all. The daemon
// then keeps its timer-based refresh instead of reconnecting forever.
var errNoGatewayStream = errors.New("gateway: push stream is not available")

// streamBackend is the gateway client part that opens the push connection. A
// test substitute that only lists sessions does not implement it.
type streamBackend interface {
	Stream(ctx context.Context) (*gatewayclient.Stream, error)
}

// remoteWatch is one remote conversation the gateway pushes. The gateway keeps
// one watch per session, shared by every window on this machine; a follower
// reads the latest state when it is woken, so a slow window cannot lose an
// event that another window received.
type remoteWatch struct {
	ref       string
	tail      int
	deltas    bool
	drafts    []engine.Event
	draftGen  int
	resultGen int
	results   []turnresult.Update
	revoked   bool
	raw       []engine.Event
	status    string
	next      int64
	earlier   *bool
	previous  int64
	// gen grows whenever the transcript is replaced or an entry already sent
	// changed. A follower sends a reset instead of a delta when it moves.
	gen   int
	ready bool
	err   error
	subs  map[chan struct{}]struct{}
}

// watchGateway keeps one push connection to the gateway until ctx ends. A
// dropped connection is remade with a growing wait; the watches are subscribed
// again with their last verified window so the gateway can fill the gap.
func (f *Fleet) watchGateway(ctx context.Context) {
	var backoff time.Duration
	for ctx.Err() == nil {
		backend := f.remoteClient()
		if backend == nil {
			// Remote mode is off; wait for the settings page to turn it on.
			if !f.waitGatewayChange(ctx) {
				return
			}
			backoff = 0
			continue
		}
		gen := f.remoteGeneration()
		started := time.Now()
		err := f.streamGateway(ctx, backend, gen)
		if ctx.Err() != nil {
			return
		}
		f.rejectRemoteCache(ctx, gen, err)
		if errors.Is(err, errNoGatewayStream) {
			if !f.waitGatewayChange(ctx) {
				return
			}
			continue
		}
		// A failure from the connection this server was replaced under says
		// nothing about the new one.
		if f.remoteGeneration() == gen {
			f.remoteMu.Lock()
			f.remoteListErr = err
			f.remoteMu.Unlock()
			f.remoteFeed.wake()
		}

		if time.Since(started) > 30*time.Second {
			backoff = 0
		}
		if backoff == 0 {
			backoff = time.Second
		} else {
			backoff = min(backoff*2, 30*time.Second)
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-f.gwWake:
			// The settings page changed the server; reconnect at once.
			timer.Stop()
			backoff = 0
		case <-timer.C:
		}
	}
}

func (f *Fleet) streamGateway(ctx context.Context, backend fleetBackend, gen int) error {
	stream, ok := backend.(streamBackend)
	if !ok {
		return errNoGatewayStream
	}
	conn, err := stream.Stream(ctx)
	if err != nil {
		return err
	}
	f.authorizeRemoteCache(gen)
	defer conn.Close()

	f.gwMu.Lock()
	f.gwConn = conn
	f.gwMu.Unlock()
	defer func() {
		f.gwMu.Lock()
		lost := f.gwConn == conn
		if f.gwConn == conn {
			f.gwConn = nil
		}
		f.gwMu.Unlock()
		if lost {
			f.gwWatchMu.Lock()
			for _, watch := range f.gwWatches {
				if len(watch.drafts) > 0 {
					watch.drafts = nil
					watch.draftGen++
					watch.notify()
				}
			}
			f.gwWatchMu.Unlock()
		}
	}()

	// The list is the remote feed's source. The gateway sends the full set
	// first, then only the rows that change.
	if err = conn.Send(ctx, streamproto.Request{Op: streamproto.OpList, Limit: remoteListLimit, AllSessions: true}); err != nil {
		return err
	}
	if err = f.resubscribeGatewayWatches(ctx); err != nil {
		return err
	}
	// The server workspaces name the groups remote rows belong to. They change
	// rarely, so one read per connection is enough.
	if workspaces, ok := backend.(workspaceBackend); ok {
		go f.refreshWorkspaceGroups(ctx, workspaces, gen)
	}

	for {
		msg, err := conn.Receive(ctx)
		if err != nil {
			return err
		}
		if f.remoteGeneration() != gen {
			return nil
		}
		if msg.Type == streamproto.TypeWorkspacesChanged {
			if workspaces, ok := backend.(workspaceBackend); ok {
				f.refreshWorkspaceGroups(ctx, workspaces, gen)
			}
			continue
		}
		f.handleGatewayMessage(ctx, msg, gen)
	}
}

// sendGateway writes one command to the current connection. It fails while the
// connection is being remade; the stream loop subscribes every open watch
// again when it is back.
func (f *Fleet) sendGateway(ctx context.Context, req streamproto.Request) error {
	f.gwMu.Lock()
	conn := f.gwConn
	f.gwMu.Unlock()
	if conn == nil {
		return errNoGatewayStream
	}
	writeCtx, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
	defer cancel()
	return conn.Send(writeCtx, req)
}

func (f *Fleet) gatewayConnected() bool {
	f.gwMu.Lock()
	defer f.gwMu.Unlock()
	return f.gwConn != nil
}

func (f *Fleet) resubscribeGatewayWatches(ctx context.Context) error {
	f.gwWatchMu.Lock()
	refs := make([]string, 0, len(f.gwWatches))
	for ref := range f.gwWatches {
		refs = append(refs, ref)
	}
	f.gwWatchMu.Unlock()
	for _, ref := range refs {
		if err := f.syncGatewayWatch(ctx, ref, true); err != nil {
			return err
		}
	}
	return nil
}

func (f *Fleet) syncGatewayWatch(ctx context.Context, ref string, reconnect bool) error {
	f.gwWatchSendMu.Lock()
	defer f.gwWatchSendMu.Unlock()
	var cached []engine.Event
	var cursor int64
	req := streamproto.Request{Op: streamproto.OpUnwatch, Session: ref}
	f.gwWatchMu.Lock()
	if watch := f.gwWatches[ref]; watch != nil {
		req.Op, req.View, req.Reset = streamproto.OpWatch, string(session.ViewFull), true
		req.Tail, req.Deltas = watch.tail, watch.deltas
		if (reconnect || !watch.ready) && watch.err == nil && !watch.revoked && len(watch.raw) <= streamproto.MaxWatchTail {
			cursor = watch.next
			cached = append([]engine.Event(nil), watch.raw...)
		}
	}
	f.gwWatchMu.Unlock()
	if base := streamproto.NewHistoryBase(cursor, cached); base != nil {
		req.Reset, req.Resume = false, base
	}
	return f.sendGateway(ctx, req)
}

func (f *Fleet) handleGatewayMessage(ctx context.Context, msg streamproto.Message, gen int) {
	switch msg.Type {
	case streamproto.TypeSessions:
		f.applyGatewayList(ctx, msg, gen)
	case streamproto.TypeTranscript:
		f.applyGatewayTranscript(ctx, msg, gen)
	case streamproto.TypeDrafts:
		f.gwWatchMu.Lock()
		if w := f.gwWatches[msg.Session]; w != nil {
			w.drafts = msg.Events
			w.draftGen++
			w.notify()
		}
		f.gwWatchMu.Unlock()
	case streamproto.TypeTurnResults:
		var cached []turnresult.Update
		f.gwWatchMu.Lock()
		if w := f.gwWatches[msg.Session]; w != nil {
			updates := make(map[string]turnresult.Update, len(w.results)+len(msg.Results))
			for _, item := range w.results {
				updates[item.TurnID] = item
			}
			for _, item := range msg.Results {
				updates[item.TurnID] = item
			}
			w.results = make([]turnresult.Update, 0, len(updates))
			cachedTurns := make(map[string]bool)
			for _, event := range w.raw[max(0, len(w.raw)-historyEvents):] {
				cachedTurns[event.TurnID] = true
			}
			for _, item := range updates {
				w.results = append(w.results, item)
				if cachedTurns[item.TurnID] {
					cached = append(cached, item)
				}
			}
			w.resultGen++
			w.notify()
		}
		f.gwWatchMu.Unlock()
		if len(cached) > 0 {
			if data, err := json.Marshal(cached); err == nil && len(data) <= historyBytes {
				f.saveRemoteCache(ctx, gen, cacheResultWindow, "r:"+msg.Session, json.RawMessage(data), historyEntries)
			}
		}
	case streamproto.TypeError:
		if msg.Session == "" {
			f.remoteMu.Lock()
			f.remoteListErr = errors.New(msg.Message)
			f.remoteMu.Unlock()
			f.remoteFeed.wake()
			return
		}
		f.gwWatchMu.Lock()
		w := f.gwWatches[msg.Session]
		revoked := msg.StatusCode == http.StatusForbidden || msg.StatusCode == http.StatusNotFound
		if w != nil {
			w.err = errors.New(msg.Message)
			w.revoked = revoked
			w.notify()
		}
		f.gwWatchMu.Unlock()
		if revoked {
			f.forgetRemoteCache(ctx, gen, cacheHistory, "r:"+msg.Session)
			f.forgetResultCache(ctx, gen, msg.Session)
			f.bus.PublishConversations(msg.Session)
			f.bus.PublishList()
		}
	}
}

// applyGatewayList folds one list message into the remote row cache. A full
// message replaces the cache, so rows removed while the daemon was away do not
// linger; later messages patch it.
func (f *Fleet) applyGatewayList(ctx context.Context, msg streamproto.Message, gen int) {
	f.remoteCfgMu.RLock()
	if f.remoteGen != gen {
		f.remoteCfgMu.RUnlock()
		return
	}
	f.remoteMu.Lock()
	changed := f.localMarksChanged(f.remoteRows, msg.Upsert)
	if msg.Full {
		f.remoteRows = append([]store.Session(nil), msg.Upsert...)
	} else {
		byRef := make(map[string]store.Session, len(f.remoteRows)+len(msg.Upsert))
		for _, row := range f.remoteRows {
			byRef[row.Ref.String()] = row
		}
		for _, row := range msg.Upsert {
			byRef[row.Ref.String()] = row
		}
		for _, key := range msg.Removed {
			delete(byRef, key)
		}
		rows := make([]store.Session, 0, len(byRef))
		for _, row := range byRef {
			rows = append(rows, row)
		}
		f.remoteRows = rows
	}
	f.remoteSynced = true
	f.remoteListErr = nil
	f.remoteAt = time.Now()
	rows := f.remoteRows
	f.remoteMu.Unlock()
	f.remoteCfgMu.RUnlock()
	f.saveRemoteCache(ctx, gen, cacheSessions, "", rows, 1)
	if changed {
		f.invalidateLocalRows()
		f.bus.PublishList()
	}
	f.remoteFeed.wake()
}

func (f *Fleet) applyGatewayTranscript(ctx context.Context, msg streamproto.Message, gen int) {
	f.gwWatchMu.Lock()
	w := f.gwWatches[msg.Session]
	// An old subscription can still have a suffix in flight after a rewatch.
	if w == nil || (msg.ResumedFrom > 0 && msg.ResumedFrom != w.next) {
		f.gwWatchMu.Unlock()
		return
	}
	if msg.Reset {
		w.results = nil
		w.resultGen++
		w.earlier, w.previous, w.next = msg.HasEarlier, msg.Previous, msg.Next
		w.raw = append([]engine.Event(nil), msg.Events...)
		w.gen++
		w.drafts = nil
		w.draftGen++
	} else {
		for _, update := range msg.Updates {
			if update.Index >= 0 && update.Index < len(w.raw) {
				w.raw[update.Index] = update.Event
			}
		}
		// An entry the follower already holds changed. Sending the whole
		// transcript again is simpler than teaching every follower to patch it.
		if len(msg.Updates) > 0 {
			w.gen++
		}
		w.raw = append(w.raw, msg.Events...)
	}
	if msg.Status != "" {
		w.status = msg.Status
	}
	if msg.Next > 0 {
		w.next = msg.Next
	}
	w.ready, w.err, w.revoked = true, nil, false
	w.notify()
	key := "r:" + msg.Session
	page := store.Transcript{Session: key, Status: w.status, Next: w.next, Events: w.raw,
		HasEarlier: w.earlier == nil || *w.earlier, Previous: w.previous}
	f.gwWatchMu.Unlock()
	f.saveHistory(ctx, gen, key, page)
	// The pushed window is now this machine's cached copy.
	f.bus.PublishConversations(msg.Session)
}

func (w *remoteWatch) notify() {
	for ch := range w.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// remoteState is a consistent copy of one remote watch, for a follower to send.
type remoteState struct {
	raw       []engine.Event
	status    string
	next      int64
	earlier   *bool
	previous  int64
	gen       int
	err       error
	ready     bool
	drafts    []engine.Event
	draftGen  int
	resultGen int
	results   []turnresult.Update
	revoked   bool
}

func (f *Fleet) remoteTranscript(ref string) remoteState {
	f.gwWatchMu.Lock()
	defer f.gwWatchMu.Unlock()
	w := f.gwWatches[ref]
	if w == nil {
		return remoteState{}
	}
	return remoteState{
		raw: append([]engine.Event(nil), w.raw...), status: w.status, next: w.next,
		gen: w.gen, err: w.err, ready: w.ready, earlier: w.earlier, previous: w.previous,
		drafts: w.drafts, draftGen: w.draftGen, revoked: w.revoked, results: w.results, resultGen: w.resultGen,
	}
}

// Called with remoteCfgMu held, without holding the watch lock during I/O.
func (f *Fleet) cachedRemoteWatch(ctx context.Context, ref string, tail int) *remoteWatch {
	w := &remoteWatch{ref: ref, subs: map[chan struct{}]struct{}{}}
	scope := f.remoteCacheScope()
	if scope == "" || f.db == nil {
		return w
	}
	var page store.Transcript
	key := "r:" + ref
	found, err := f.db.ClientCache(ctx, scope, cacheHistory, key, &page)
	if err != nil || !found || page.Session != key || page.Next <= 0 || len(page.Events) > tail {
		return w
	}
	if page.HasEarlier && (len(page.Events) < tail || page.Previous == 0) {
		return w
	}
	earlier := page.HasEarlier
	w.raw, w.next, w.previous, w.earlier = page.Events, page.Next, page.Previous, &earlier
	return w
}

// subscribeRemote seeds a new subscription from the credential-scoped cache.
// Leave it unready until the gateway verifies the prefix or replaces it.
func (f *Fleet) subscribeRemote(ctx context.Context, ref string, tail int, deltas bool) (chan struct{}, func()) {
	if tail == 0 {
		tail = remoteWatchTail
	}
	// Keep the credential scope stable until the cached window is attached.
	f.remoteCfgMu.RLock()
	f.gwWatchMu.Lock()
	if f.gwWatches[ref] == nil {
		f.gwWatchMu.Unlock()
		candidate := f.cachedRemoteWatch(ctx, ref, tail)
		f.gwWatchMu.Lock()
		if f.gwWatches[ref] == nil {
			f.gwWatches[ref] = candidate
		}
	}
	f.remoteCfgMu.RUnlock()
	w := f.gwWatches[ref]
	request := w.tail < tail || deltas && !w.deltas
	w.tail = max(w.tail, tail)
	w.deltas = w.deltas || deltas
	wake := make(chan struct{}, 1)
	w.subs[wake] = struct{}{}
	f.gwWatchMu.Unlock()

	if request {
		_ = f.syncGatewayWatch(ctx, ref, false)
	}

	return wake, func() {
		f.gwWatchMu.Lock()
		w := f.gwWatches[ref]
		if w != nil {
			delete(w.subs, wake)
			if len(w.subs) > 0 {
				f.gwWatchMu.Unlock()
				return
			}
			delete(f.gwWatches, ref)
		}
		f.gwWatchMu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), remoteQueryTimeout)
		defer cancel()
		_ = f.syncGatewayWatch(ctx, ref, false)
	}
}

// followRemote turns the gateway's pushes into the transcript pages a window
// follows. The first page is always a reset; the rest are the entries the
// window does not have yet.
func (f *Fleet) followRemote(ctx context.Context, p ConversationFollow, r fleetRoute, send func(ConversationUpdate) error) error {
	if r.machine == "" || r.engine == "" || r.native == "" {
		return errors.New("这个远端 session 还没有原生 ID，暂时不能订阅")
	}
	ref := store.Ref{Machine: r.machine, Engine: r.engine, NativeID: r.native}.String()
	wake, release := f.subscribeRemote(ctx, ref, min(p.Tail, streamproto.MaxWatchTail), p.Deltas)
	defer release()

	sentGen, sentLen := -1, 0
	sentStatus := ""
	var sentNext int64
	sentDrafts := 0
	sentResults := 0
	deadline := time.Now().Add(remoteWatchReady)
	for {
		state := f.remoteTranscript(ref)
		if state.err != nil {
			if state.revoked {
				_ = send(ConversationUpdate{Revoked: true})
			}
			return state.err
		}
		if state.ready {
			earlier := state.earlier == nil || *state.earlier
			// The HTTP read can serve windows larger than the gateway stream, and
			// gives older gateways a way to report the actual history boundary.
			readWindow := p.Tail > 0 && (state.earlier == nil || (earlier && len(state.raw) < p.Tail) || p.Tail > streamproto.MaxWatchTail)
			switch {
			case readWindow && (state.gen != sentGen || state.next > sentNext || state.status != sentStatus):
				page, err := f.fetchRemoteWindow(ctx, p.ID, r, p.Tail)
				if err != nil {
					if gatewayclient.IsStatus(err, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound) {
						_ = send(ConversationUpdate{Revoked: true})
					}
					return err
				}
				if err := send(ConversationUpdate{Transcript: page, Reset: true}); err != nil {
					return err
				}
				sentGen, sentLen, sentStatus, sentNext = state.gen, len(state.raw), state.status, page.Next
			case !readWindow && state.gen != sentGen:
				if err := send(ConversationUpdate{
					Transcript: store.Transcript{Session: p.ID, Status: state.status, Events: state.raw, Next: state.next, HasEarlier: earlier, Previous: state.previous},
					Reset:      true,
				}); err != nil {
					return err
				}
				sentGen, sentLen, sentStatus = state.gen, len(state.raw), state.status
			case !readWindow && (len(state.raw) > sentLen || state.status != sentStatus):
				var events []engine.Event
				if len(state.raw) > sentLen {
					events = state.raw[sentLen:]
				}
				if err := send(ConversationUpdate{
					Transcript: store.Transcript{Session: p.ID, Status: state.status, Events: events, Next: state.next},
				}); err != nil {
					return err
				}
				sentLen, sentStatus = len(state.raw), state.status
			}
			if p.UntilIdle && session.Terminal(state.status) {
				return nil
			}
			deadline = time.Now().Add(remoteWatchReady)
			if sentResults != state.resultGen {
				if len(state.results) > 0 {
					if err := send(ConversationUpdate{Results: state.results}); err != nil {
						return err
					}
				}
				sentResults = state.resultGen
			}
			if p.Deltas && sentDrafts != state.draftGen {
				if err := send(ConversationUpdate{Drafts: &streamproto.DraftSnapshot{Events: state.drafts}}); err != nil {
					return err
				}
				sentDrafts = state.draftGen
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wake:
		case <-time.After(time.Second):
			if !state.ready && time.Now().After(deadline) {
				return fmt.Errorf("订阅远端 session 超时")
			}
		}
	}
}

// refreshWorkspaceGroups keeps the previous snapshot if the gateway read fails.
func (f *Fleet) refreshWorkspaceGroups(ctx context.Context, backend workspaceBackend, gen int) {
	rctx, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
	defer cancel()
	groups, err := backend.Workspaces(rctx)
	if err != nil {
		return
	}
	f.remoteCfgMu.RLock()
	if f.remoteGen != gen {
		f.remoteCfgMu.RUnlock()
		return
	}
	f.remoteMu.Lock()
	before := f.remoteGroups
	f.remoteGroups = groups
	f.remoteMu.Unlock()
	f.remoteCfgMu.RUnlock()
	f.saveRemoteCache(ctx, gen, cacheGroups, "", groups, 1)
	if f.notifyInventoryChange(before, groups) {
		f.bus.PublishList()
	}
}
