//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/gatewayclient"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/streamproto"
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
	ref    string
	raw    []engine.Event
	status string
	next   int64
	// gen grows whenever the transcript is replaced or an entry already sent
	// changed. A follower sends a reset instead of a delta when it moves.
	gen   int
	ready bool
	err   error
	subs  map[chan struct{}]struct{}
}

// watchGateway keeps one push connection to the gateway until ctx ends. A
// dropped connection is remade with a growing wait; the watches are subscribed
// again, with a fresh window, so nothing is lost across the gap.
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
		err := f.streamGateway(ctx, backend)
		if ctx.Err() != nil {
			return
		}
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

func (f *Fleet) streamGateway(ctx context.Context, backend fleetBackend) error {
	stream, ok := backend.(streamBackend)
	if !ok {
		return errNoGatewayStream
	}
	conn, err := stream.Stream(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	f.gwMu.Lock()
	f.gwConn = conn
	f.gwMu.Unlock()
	defer func() {
		f.gwMu.Lock()
		if f.gwConn == conn {
			f.gwConn = nil
		}
		f.gwMu.Unlock()
	}()

	// The list is the remote feed's source. The gateway sends the full set
	// first, then only the rows that change.
	if err = conn.Send(ctx, streamproto.Request{Op: streamproto.OpList, Limit: remoteListLimit}); err != nil {
		return err
	}
	if err = f.resubscribeGatewayWatches(ctx); err != nil {
		return err
	}
	// The server workspaces name the groups remote rows belong to. They change
	// rarely, so one read per connection is enough.
	go f.refreshWorkspaceGroups(ctx, backend)

	for {
		msg, err := conn.Receive(ctx)
		if err != nil {
			return err
		}
		f.handleGatewayMessage(msg)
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
	requests := make([]streamproto.Request, 0, len(f.gwWatches))
	for ref := range f.gwWatches {
		requests = append(requests, streamproto.Request{
			Op: streamproto.OpWatch, Session: ref, View: string(session.ViewFull),
			Tail: remoteWatchTail, Reset: true,
		})
	}
	f.gwWatchMu.Unlock()
	for _, req := range requests {
		if err := f.sendGateway(ctx, req); err != nil {
			return err
		}
	}
	return nil
}

func (f *Fleet) handleGatewayMessage(msg streamproto.Message) {
	switch msg.Type {
	case streamproto.TypeSessions:
		f.applyGatewayList(msg)
	case streamproto.TypeTranscript:
		f.applyGatewayTranscript(msg)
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
		if w != nil {
			w.err = errors.New(msg.Message)
			for ch := range w.subs {
				select {
				case ch <- struct{}{}:
				default:
				}
			}
		}
		f.gwWatchMu.Unlock()
	}
}

// applyGatewayList folds one list message into the remote row cache. A full
// message replaces the cache, so rows removed while the daemon was away do not
// linger; later messages patch it.
func (f *Fleet) applyGatewayList(msg streamproto.Message) {
	f.remoteMu.Lock()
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
	f.remoteMu.Unlock()
	f.remoteFeed.wake()
}

func (f *Fleet) applyGatewayTranscript(msg streamproto.Message) {
	f.gwWatchMu.Lock()
	defer f.gwWatchMu.Unlock()
	w := f.gwWatches[msg.Session]
	if w == nil {
		return
	}
	switch {
	case msg.Reset:
		w.raw = append([]engine.Event(nil), msg.Events...)
		w.gen++
	case len(msg.Updates) > 0:
		for _, update := range msg.Updates {
			if update.Index >= 0 && update.Index < len(w.raw) {
				w.raw[update.Index] = update.Event
			}
		}
		// An entry the follower already holds changed. Sending the whole
		// transcript again is simpler than teaching every follower to patch it.
		w.gen++
	default:
		w.raw = append(w.raw, msg.Events...)
	}
	if msg.Status != "" {
		w.status = msg.Status
	}
	if msg.Next > 0 {
		w.next = msg.Next
	}
	w.ready, w.err = true, nil
	for ch := range w.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// remoteState is a consistent copy of one remote watch, for a follower to send.
type remoteState struct {
	raw    []engine.Event
	status string
	next   int64
	gen    int
	err    error
	ready  bool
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
		gen: w.gen, err: w.err, ready: w.ready,
	}
}

// subscribeRemote adds a follower and asks the gateway for a fresh window.
// Resetting on every join is what lets a window that just opened get the whole
// transcript, while the windows already watching replace their copy.
func (f *Fleet) subscribeRemote(ref string) (chan struct{}, func()) {
	f.gwWatchMu.Lock()
	w := f.gwWatches[ref]
	if w == nil {
		w = &remoteWatch{ref: ref, subs: map[chan struct{}]struct{}{}}
		f.gwWatches[ref] = w
	}
	wake := make(chan struct{}, 1)
	w.subs[wake] = struct{}{}
	f.gwWatchMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), remoteQueryTimeout)
	defer cancel()
	_ = f.sendGateway(ctx, streamproto.Request{
		Op: streamproto.OpWatch, Session: ref, View: string(session.ViewFull),
		Tail: remoteWatchTail, Reset: true,
	})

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
		_ = f.sendGateway(ctx, streamproto.Request{Op: streamproto.OpUnwatch, Session: ref})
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
	wake, release := f.subscribeRemote(ref)
	defer release()

	sentGen, sentLen := -1, 0
	sentStatus := ""
	deadline := time.Now().Add(remoteWatchReady)
	for {
		state := f.remoteTranscript(ref)
		if state.err != nil {
			return state.err
		}
		if state.ready {
			switch {
			case state.gen != sentGen:
				if err := send(ConversationUpdate{
					Transcript: store.Transcript{Session: p.ID, Status: state.status, Events: state.raw, Next: state.next},
					Reset:      true,
				}); err != nil {
					return err
				}
				sentGen, sentLen, sentStatus = state.gen, len(state.raw), state.status
			case len(state.raw) > sentLen || state.status != sentStatus:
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

// refreshWorkspaceGroups reads the server workspaces once per connection. A
// failed read is not worth reporting: the rows keep their machine workspace
// names until the next connection.
func (f *Fleet) refreshWorkspaceGroups(ctx context.Context, client fleetBackend) {
	backend, ok := client.(workspaceBackend)
	if !ok {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
	defer cancel()
	groups, err := backend.Workspaces(rctx)
	if err != nil {
		return
	}
	f.remoteMu.Lock()
	f.remoteGroups = groups
	f.remoteMu.Unlock()
	f.remoteFeed.wake()
}
