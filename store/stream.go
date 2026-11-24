package store

import (
	"context"

	"github.com/AllenXu93/oneAgent/engine"
)

// StreamNotice identifies the part of the stream affected by a committed write.
type StreamNotice struct {
	Kind string `json:"kind"`
	Key  string `json:"key"`
}

type LiveWatch struct {
	Ref    string
	Remote bool
}

// StreamRelay lets gateways connected to the same store share watch demand and
// ephemeral draft snapshots. WatchStreams sends an empty notice on (re)connect.
type StreamRelay interface {
	WatchStreams(context.Context, func(StreamNotice)) error
	SetLiveWatches(ctx context.Context, gateway string, refs []string) error
	LiveWatches(ctx context.Context, gateway, machine string) ([]LiveWatch, error)
	PublishLiveDraft(ctx context.Context, publisher string, ref Ref, events []engine.Event) error
	LiveDraft(ctx context.Context, ref Ref) ([]engine.Event, error)
	ClearLiveDrafts(ctx context.Context, publisher string) error
}
