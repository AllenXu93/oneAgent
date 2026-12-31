//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/pkg/streamproto"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/pkg/turnreview"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

// remoteTranscriptLimit bounds the transcripts kept in memory. A window reads
// one conversation at a time; a few let it switch back without downloading a
// long history again.
const remoteTranscriptLimit = 4

// remoteTranscript is a remote conversation as this daemon last read it. Events
// stay in stored order: the cursor is the server's, and canonicalization needs
// the whole transcript, so it is done when the transcript is handed out.
type remoteTranscript struct {
	events []engine.Event
	next   int64
	used   time.Time
}

// Read returns a conversation's raw events. Local conversations go through the
// same unified transcript the daemon has always served; a remote one is read
// from its machine's gateway.
func (f *Fleet) Read(ctx context.Context, key string) (store.Transcript, error) {
	return f.ReadWindow(ctx, key, 0, false)
}

func (f *Fleet) ReadWindow(ctx context.Context, key string, tail int, cached bool) (store.Transcript, error) {
	if tail < 0 {
		return store.Transcript{}, errors.New("无效的历史窗口")
	}
	r, ok := f.readRoute(ctx, key)
	if !ok {
		return store.Transcript{}, fmt.Errorf("未知 session %s", key)
	}
	if r.kind != fleetRemote {
		p := ConversationRead{ID: key, Raw: true, Tail: tail}
		if cached {
			return f.conversations.cachedWindow(ctx, p)
		}
		return f.conversations.Read(ctx, p)
	}
	if cached {
		var window store.Transcript
		f.loadRemoteCache(ctx, cacheHistory, key, &window)
		f.loadRemoteCache(ctx, cacheResultWindow, key, &window.ResultSummaries)
		if tail > 0 && len(window.Events) > tail {
			window.Events = window.Events[len(window.Events)-tail:]
			window.HasEarlier, window.Previous = true, 0
		}
		return window, nil
	}
	if tail > 0 {
		return f.fetchRemoteWindow(ctx, key, r, tail)
	}
	if f.remoteClient() == nil {
		return store.Transcript{}, f.remoteUnavailable("读取远端 session")
	}
	// Two reads of one conversation can overlap, such as a poll and the read
	// after a send. They share one cursor, so they take turns.
	lock := f.readLock(key)
	lock.Lock()
	defer lock.Unlock()
	rctx, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
	defer cancel()
	return f.readRemote(rctx, key, r)
}

// readRemote serves a remote conversation from its cursor: the first read
// fetches the history, later ones only the events appended since. A transcript
// the server replaced starts earlier than the kept one, so the read starts over
// instead of appending a second copy.
func (f *Fleet) readRemote(ctx context.Context, key string, r fleetRoute) (store.Transcript, error) {
	ref := store.Ref{Machine: r.machine, Engine: r.engine, NativeID: r.native}
	cached := f.cachedTranscript(key)
	after := int64(0)
	if cached != nil {
		after = cached.next
	}
	client := f.remoteClient()
	if client == nil {
		return store.Transcript{}, f.remoteUnavailable("读取远端 session")
	}
	page, err := client.Read(ctx, fleet.ReadParams{Ref: ref, Raw: true, After: after, SkipCanonical: true})
	if err != nil {
		return store.Transcript{}, err
	}
	events := page.Events
	if cached != nil && resetsTranscript(cached.events, events) {
		page, err = client.Read(ctx, fleet.ReadParams{Ref: ref, Raw: true, SkipCanonical: true})
		if err != nil {
			return store.Transcript{}, err
		}
		cached, events = nil, page.Events
	}
	if cached != nil {
		events = append(cached.events, events...)
	}
	f.keepTranscript(key, &remoteTranscript{events: events, next: page.Next, used: time.Now()})
	page.Events = engine.Canonicalize(events)
	return page, nil
}

// resetsTranscript reports whether a page starts before what is already kept.
// A reparse deletes and re-inserts a session's events under new row ids, so a
// cursor read would return the whole conversation again rather than a suffix.
func resetsTranscript(kept, page []engine.Event) bool {
	return len(kept) > 0 && len(page) > 0 && page[0].Time.Before(kept[len(kept)-1].Time)
}

func (f *Fleet) cachedTranscript(key string) *remoteTranscript {
	f.transcriptsMu.Lock()
	defer f.transcriptsMu.Unlock()
	return f.transcripts[key]
}

func (f *Fleet) keepTranscript(key string, t *remoteTranscript) {
	f.transcriptsMu.Lock()
	defer f.transcriptsMu.Unlock()
	if f.transcripts == nil {
		f.transcripts = map[string]*remoteTranscript{}
	}
	if _, ok := f.transcripts[key]; !ok && len(f.transcripts) >= remoteTranscriptLimit {
		oldest, oldestAt := "", time.Time{}
		for k, cached := range f.transcripts {
			if oldest == "" || cached.used.Before(oldestAt) {
				oldest, oldestAt = k, cached.used
			}
		}
		delete(f.transcripts, oldest)
	}
	f.transcripts[key] = t
}

// readLock returns the lock that serializes reads of one conversation.
func (f *Fleet) readLock(key string) *sync.Mutex {
	f.readLocksMu.Lock()
	defer f.readLocksMu.Unlock()
	if f.readLocks == nil {
		f.readLocks = map[string]*sync.Mutex{}
	}
	lock, ok := f.readLocks[key]
	if !ok {
		lock = &sync.Mutex{}
		f.readLocks[key] = lock
	}
	return lock
}

// Follow streams a conversation: a local one from this machine's store, a
// remote one from the gateway's push stream. The window subscribes the
// conversation it is showing rather than polling it.
func (f *Fleet) Follow(ctx context.Context, p ConversationFollow, send func(ConversationUpdate) error) error {
	return f.follow(ctx, p, nil, send)
}

func (f *Fleet) follow(ctx context.Context, p ConversationFollow, firstCollect <-chan struct{}, send func(ConversationUpdate) error) error {
	if p.Tail < 0 {
		return errors.New("无效的历史窗口")
	}
	r, ok := f.readRoute(ctx, p.ID)
	if ok && r.kind == fleetRemote {
		return f.followRemote(ctx, p, r, send)
	}
	if !store.IsLocalRef(p.ID) {
		firstCollect = nil
	}
	return f.conversations.follow(ctx, p, firstCollect, send)
}

func (f *Fleet) ReadEarlier(ctx context.Context, key string, before int64, tail int) (store.Transcript, error) {
	if before <= 0 || tail <= 0 || tail > streamproto.MaxWatchTail {
		return store.Transcript{}, store.ErrHistoryCursor
	}
	r, ok := f.readRoute(ctx, key)
	if !ok {
		return store.Transcript{}, fmt.Errorf("未知 session %s", key)
	}
	if r.kind == fleetRemote {
		f.remoteCfgMu.RLock()
		client, gen := f.remote, f.remoteGen
		f.remoteCfgMu.RUnlock()
		if client == nil {
			return store.Transcript{}, f.remoteUnavailable("读取远端历史消息")
		}
		page, err := client.Read(ctx, fleet.ReadParams{
			Ref:    store.Ref{Machine: r.machine, Engine: r.engine, NativeID: r.native},
			Before: before, Tail: tail, Raw: true, Window: true, SkipCanonical: true,
		})
		if f.remoteGeneration() != gen {
			return store.Transcript{}, f.remoteUnavailable("远程配置已更改")
		}
		if gatewayclient.IsStatus(err, http.StatusConflict) ||
			err == nil && (page.Previous == before || page.Next == before ||
				(len(page.Events) > 0 && page.Events[0].Position == 0 && page.Next > before)) {
			return store.Transcript{}, store.ErrHistoryCursor
		}
		return page, err
	}
	page, err := f.conversations.cachedWindow(ctx, ConversationRead{ID: key, Before: before, Raw: true, Tail: tail})
	if err != nil {
		return page, err
	}
	q := f.resultQueries()
	seen := map[string]bool{}
	var conversation session.Conversation
	for _, event := range page.Events {
		turn := event.TurnID
		if !strings.HasPrefix(turn, "turn_") || seen[turn] {
			continue
		}
		if len(seen) == 0 {
			conversation, err = q.resolve(ctx, key)
			if err != nil {
				break
			}
		}
		seen[turn] = true
		if result, err := q.summary(ctx, conversation, turn, turnreview.Query{}); err == nil {
			page.ResultSummaries = append(page.ResultSummaries, turnresult.Update{TurnID: turn, Result: result})
		}
	}
	return page, nil
}

// LastEvents answers the unread check for specific collected conversations.
func (f *Fleet) LastEvents(ctx context.Context, keys []FleetEventKey) ([]FleetEventTime, error) {
	if len(keys) == 0 || f.db == nil {
		return nil, nil
	}
	localKeys := make([]local.Key, 0, len(keys))
	for _, key := range keys {
		if key.Engine == "" || key.NativeID == "" {
			continue
		}
		localKeys = append(localKeys, local.Key{Engine: key.Engine, NativeID: key.NativeID})
	}
	last, err := f.db.LastEvents(ctx, localKeys)
	if err != nil {
		return nil, err
	}
	out := make([]FleetEventTime, 0, len(last))
	for key, at := range last {
		out = append(out, FleetEventTime{Engine: key.Engine, NativeID: key.NativeID, At: at})
	}
	return out, nil
}
