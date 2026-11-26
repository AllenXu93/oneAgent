//go:build darwin || linux

package gateway

import (
	"context"
	"fmt"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

// RunStreams shares durable changes and draft demand with other gateways that
// read the same database. Existing WebSocket and app protocols stay unchanged.
func (g *Gateway) RunStreams(ctx context.Context) {
	if g.shared == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.renewLiveWatches(ctx)
	}()
	defer func() { <-done }()
	for ctx.Err() == nil {
		if err := g.shared.WatchStreams(ctx, g.streamNotice); err != nil && ctx.Err() == nil {
			fmt.Fprintf(g.log, "stream listener: %v\n", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

func (g *Gateway) renewLiveWatches(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = g.shared.SetLiveWatches(cleanup, g.streamNode, nil)
		_ = g.shared.ClearLiveDrafts(cleanup, "")
	}()
	for ctx.Err() == nil {
		query, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := g.shared.SetLiveWatches(query, g.streamNode, g.live.refs())
		if err == nil {
			err = g.shared.ClearLiveDrafts(query, "")
		}
		cancel()
		if err != nil && ctx.Err() == nil {
			fmt.Fprintf(g.log, "live streams: %v\n", err)
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		case <-g.live.changed:
		}
	}
}

func (g *Gateway) publishLocalStoreChange(ref store.Ref, change streamChange) {
	if g.shared == nil {
		g.hub.publish(ref, change)
	}
}

func (g *Gateway) streamNotice(notice store.StreamNotice) {
	switch notice.Kind {
	case "":
		g.live.wakePublishers("")
		g.hub.publish(store.Ref{}, streamTranscript|streamRevised|streamResults|streamDrafts|streamListChanged)
	case "demand":
		g.live.wakePublishers(notice.Key)
	case "read":
		// A read mark changes no session row, but it is part of every row the
		// list reports, so subscribers read the list again.
		g.hub.publish(store.Ref{}, streamListChanged)
	default:
		ref, err := store.ParseRef(notice.Key)
		if err != nil || !g.machineAllowed(ref.Machine) {
			return
		}
		switch notice.Kind {
		case "transcript":
			g.hub.publish(ref, streamTranscript|streamListChanged)
		case "revision":
			g.hub.publish(ref, streamTranscript|streamRevised|streamListChanged)
		case "results":
			g.hub.publish(ref, streamResults)
		case "draft":
			g.hub.publish(ref, streamDrafts)
		}
	}
}
