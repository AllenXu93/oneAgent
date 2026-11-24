package source

import (
	"context"
	"slices"

	"github.com/AllenXu93/oneAgent/daemon"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/turnresult"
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
}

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
	err := s.conversations.Follow(ctx, daemon.ConversationFollow{
		ConversationRead: daemon.ConversationRead{ID: key, Raw: true, Tail: tail},
		Deltas:           true,
	}, func(page daemon.ConversationUpdate) error {
		if page.Revoked {
			revoked = true
			update(ConversationWindow{Revoked: true})
			return nil
		}
		if len(page.Results) > 0 && page.Transcript.Session == "" && !page.Reset && page.Drafts == nil {
			update(ConversationWindow{Results: page.Results})
			return nil
		}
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
		if page.Status != "" && session.Terminal(page.Status) {
			events = slices.DeleteFunc(events, temporaryDraft)
		}
		next := slices.Clone(events)
		for _, draft := range drafts {
			if !slices.ContainsFunc(events, func(event engine.Event) bool {
				return event.StreamID == draft.StreamID && !temporaryDraft(event)
			}) {
				next = append(next, draft)
			}
		}
		slices.SortStableFunc(next, func(a, b engine.Event) int { return a.Time.Compare(b.Time) })
		update(ConversationWindow{Events: next, Status: status, HasEarlier: hasEarlier, Previous: previous, Reset: reset, Results: page.Results})
		return nil
	})
	// Older or disconnected gateways may only answer regular requests.
	if err != nil && !revoked && ctx.Err() == nil && readWindow != nil {
		if page, readErr := readWindow(ctx, key, tail, false); readErr == nil {
			update(ConversationWindow{Events: page.Events, Status: page.Status, HasEarlier: page.HasEarlier, Previous: page.Previous})
		}
	}
	return err
}

func temporaryDraft(event engine.Event) bool {
	return event.Type == engine.TypeAssistantDelta || event.Type == engine.TypeThinkingDelta
}

func mergeWindowEvent(events []engine.Event, event engine.Event) []engine.Event {
	if event.StreamID != "" {
		delta := temporaryDraft(event)
		if delta || event.Type == engine.TypeAssistant || event.Type == engine.TypeThinking {
			for i := len(events) - 1; i >= 0; i-- {
				previous := events[i]
				if previous.StreamID != event.StreamID {
					continue
				}
				if temporaryDraft(previous) {
					if delta && !event.DeltaSnapshot {
						event.Text = previous.Text + event.Text
					}
					events[i] = event
					return events
				}
				if delta {
					return events
				}
				break
			}
		}
	}
	return append(events, event)
}
