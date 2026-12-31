package source

import (
	"context"
	"errors"

	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/AllenXu93/oneAgent/session"
)

// errSummaryUnsupported says the daemon answered with raw events instead of
// folded turns, so the window must keep folding the transcript itself.
var errSummaryUnsupported = errors.New("daemon does not support the summary view")

// SummaryWindow is one page of folded turns, ordered oldest to newest. A
// reader shows these rows directly and asks for a turn's blocks only when it
// is opened, so a long conversation costs one page instead of its whole
// transcript.
type SummaryWindow struct {
	Turns      []turnview.TurnView
	Status     string
	HasEarlier bool
	Previous   int64
	Results    []turnresult.Update
}

// ReadSummary reads one page of folded turns ending at the transcript's tail,
// or before the given cursor. The page is bounded by the source, and the
// cursor it returns reads the page before it.
func (s *Sessions) ReadSummary(ctx context.Context, key string, before int64, tail int, includeReplies bool) (SummaryWindow, error) {
	t, err := s.conversations.Read(ctx, daemonapi.ConversationRead{
		ID: key, Before: before, Tail: tail, View: session.ViewSummary, Published: true, IncludeReplies: includeReplies,
	})
	if err == nil && t.Turns == nil && len(t.Events) > 0 {
		err = errSummaryUnsupported
	}
	return SummaryWindow{
		Turns:      t.Turns,
		Status:     t.Status,
		HasEarlier: t.HasEarlier,
		Previous:   t.Previous,
		Results:    t.ResultSummaries,
	}, err
}

// ReadTurn reads one turn's blocks. The key is the one the summary named, so a
// row loaded from an older page can be opened without reading that page again.
func (s *Sessions) ReadTurn(ctx context.Context, key, turnKey string) (*turnview.Turn, error) {
	t, err := s.conversations.Read(ctx, daemonapi.ConversationRead{
		ID: key, View: session.ViewTurn, TurnKey: turnKey, Published: true,
	})
	if err == nil && t.Turn == nil && len(t.Events) > 0 {
		err = errSummaryUnsupported
	}
	return t.Turn, err
}
