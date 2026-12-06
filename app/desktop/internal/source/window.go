package source

import (
	"context"
	"errors"
	"slices"

	"github.com/AllenXu93/oneAgent/daemonapi"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/turnresult"
	"github.com/AllenXu93/oneAgent/turnview"
)

type ConversationWindow struct {
	Events     []engine.Event
	Status     string
	Cached     bool
	Revoked    bool
	HasEarlier bool
	Previous   int64
	Reset      bool
	Results    []turnresult.Update
	// Delta carries the assistant and thinking deltas this frame added to the
	// live turn when Events is empty. The window is unchanged, so the reader
	// appends them to what it already shows instead of rebuilding it.
	Delta []engine.Event
	// Done marks the frame that ends the followed turn. The stream may keep
	// running past it; a reader that sees Done does a final read of its own.
	Done bool
	// Revision identifies the transcript state a cached frame was read from.
	// Zero means the source cannot tell, so a reader must not treat the frame
	// as stale by length alone.
	Revision int64
}

// errFollowDone stops the follow after its final frame. It is not a failure:
// the caller subscribes again for whatever the session does next.
var errFollowDone = errors.New("conversation follow reached its final frame")

func (s *Sessions) ReadEarlier(ctx context.Context, key string, before int64, tail int) (ConversationWindow, error) {
	reader, ok := s.conversations.(interface {
		ReadEarlier(context.Context, string, int64, int) (store.Transcript, error)
	})
	if !ok {
		return ConversationWindow{}, store.ErrHistoryCursor
	}
	page, err := reader.ReadEarlier(ctx, key, before, tail)
	return ConversationWindow{Events: page.Events, Previous: page.Previous, HasEarlier: page.HasEarlier, Results: page.ResultSummaries}, err
}

// ReadWindow reads the same tail of the transcript a follow starts from, so a
// reader that could not apply a frame in place catches up from the window it
// already shows instead of pulling in the whole history.
func (s *Sessions) ReadWindow(ctx context.Context, key string, tail int) (ConversationWindow, error) {
	reader, ok := s.conversations.(interface {
		ReadWindow(context.Context, string, int, bool) (store.Transcript, error)
	})
	if !ok {
		return ConversationWindow{}, errors.New("source cannot read a transcript window")
	}
	page, err := reader.ReadWindow(ctx, key, tail, false)
	return ConversationWindow{
		Events: page.Events, Status: page.Status, HasEarlier: page.HasEarlier,
		Previous: page.Previous, Results: page.ResultSummaries,
	}, err
}

func (s *Sessions) FollowWindow(ctx context.Context, key string, tail int, update func(ConversationWindow)) error {
	var readWindow func(context.Context, string, int, bool) (store.Transcript, error)
	if reader, ok := s.conversations.(interface {
		ReadWindow(context.Context, string, int, bool) (store.Transcript, error)
	}); ok {
		readWindow = reader.ReadWindow
		if page, err := readWindow(ctx, key, tail, true); err == nil && len(page.Events) > 0 {
			update(ConversationWindow{Events: page.Events, Status: page.Status, Cached: true, HasEarlier: page.HasEarlier, Previous: page.Previous, Results: page.ResultSummaries})
		}
	}
	var events []engine.Event
	var drafts []engine.Event
	status := ""
	first := true
	hasEarlier := false
	var previous int64
	revoked := false
	// finished says the turn that just ended was reconciled with a live read.
	// It is cleared when the session starts working again.
	finished := false
	err := s.conversations.Follow(ctx, daemonapi.ConversationFollow{
		ConversationRead: daemonapi.ConversationRead{ID: key, Raw: true, Tail: tail},
		Deltas:           true,
	}, func(page daemonapi.ConversationUpdate) error {
		if page.Revoked {
			revoked = true
			update(ConversationWindow{Revoked: true})
			return nil
		}
		if len(page.Results) > 0 && page.Transcript.Session == "" && !page.Reset && page.Drafts == nil {
			update(ConversationWindow{Results: page.Results})
			return nil
		}
		wasFirst := first
		reset := !first && page.Reset
		if first || page.Reset {
			events = nil
			drafts = nil
			hasEarlier, previous = page.HasEarlier, page.Previous
		}
		first = false
		if page.Status != "" {
			status = page.Status
		}
		if page.Drafts != nil {
			drafts = page.Drafts.Events
		}
		for _, event := range page.Events {
			events = mergeWindowEvent(events, event)
		}
		terminal := page.Status != "" && session.Terminal(page.Status)
		if terminal {
			events = slices.DeleteFunc(events, temporaryDraft)
		}
		// A frame of nothing but deltas leaves the window's shape — and every
		// frozen turn — untouched. Send only the deltas so the reader does not
		// rebuild the whole transcript for each token.
		deltaOnly := !wasFirst && !reset && page.Drafts == nil && !terminal &&
			len(page.Events) > 0 && allDeltas(page.Events)
		if deltaOnly {
			update(ConversationWindow{
				Delta: page.Events, Status: status, HasEarlier: hasEarlier,
				Previous: previous, Results: page.Results,
			})
		} else {
			update(ConversationWindow{
				Events: windowEvents(events, drafts), Status: status,
				HasEarlier: hasEarlier, Previous: previous, Reset: reset,
				Done: page.Done, Results: page.Results,
			})
		}
		// The daemon's follow does not end when a turn does, and the last frame
		// it published may predate the turn's final events. Read the window once
		// more so the finished message is on screen before the next turn starts.
		if terminal && !finished && !wasFirst && readWindow != nil {
			finished = true
			if final, readErr := readWindow(ctx, key, tail, false); readErr == nil {
				events = final.Events
				hasEarlier, previous = final.HasEarlier, final.Previous
				if final.Status != "" {
					status = final.Status
				}
				update(ConversationWindow{
					Events: windowEvents(events, nil), Status: status,
					HasEarlier: hasEarlier, Previous: previous,
				})
			}
		} else if terminal {
			finished = true
		}
		if !terminal {
			finished = false
		}
		if page.Done {
			return errFollowDone
		}
		return nil
	})
	if errors.Is(err, errFollowDone) {
		return nil
	}
	// Older or disconnected gateways may only answer regular requests.
	if err != nil && !revoked && ctx.Err() == nil && readWindow != nil {
		if page, readErr := readWindow(ctx, key, tail, false); readErr == nil {
			update(ConversationWindow{Events: page.Events, Status: page.Status, HasEarlier: page.HasEarlier, Previous: page.Previous})
		}
	}
	return err
}

// allDeltas reports whether a frame only extends the live turn's text.
func allDeltas(events []engine.Event) bool {
	for _, event := range events {
		switch engine.NormalizeType(event.Type) {
		case engine.TypeAssistantDelta, engine.TypeThinkingDelta:
		default:
			return false
		}
	}
	return true
}

// windowEvents merges the live drafts into the window and orders it by time.
func windowEvents(events, drafts []engine.Event) []engine.Event {
	next := slices.Clone(events)
	for _, draft := range drafts {
		if !slices.ContainsFunc(events, func(event engine.Event) bool {
			return event.StreamID == draft.StreamID && !temporaryDraft(event)
		}) {
			next = append(next, draft)
		}
	}
	if slices.ContainsFunc(events, func(e engine.Event) bool { return e.Position > 0 }) {
		engine.SortTranscript(next)
	} else {
		slices.SortStableFunc(next, func(a, b engine.Event) int { return a.Time.Compare(b.Time) })
	}
	return next
}

func temporaryDraft(event engine.Event) bool {
	return event.Type == engine.TypeAssistantDelta || event.Type == engine.TypeThinkingDelta
}

// mergeWindowEvent folds one frame event into the window with the same rule
// the turns are built by: a delta extends its draft, a finished message
// replaces it.
func mergeWindowEvent(events []engine.Event, event engine.Event) []engine.Event {
	return turnview.MergeWindowEvent(events, event)
}
