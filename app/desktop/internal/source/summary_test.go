package source

import (
	"context"
	"testing"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// TestReadSummaryAsksForFoldedRows: the summary read names the view and the
// cursor. The reply's cursor is what pages back, so a reader never has to read
// the transcript itself.
func TestReadSummaryAsksForFoldedRows(t *testing.T) {
	d := &fakeDaemon{readReply: store.Transcript{
		Turns:    []turnview.TurnView{{Key: "id:t1", ID: "t1", User: "first"}},
		Previous: 42, HasEarlier: true, Status: "completed",
	}}
	s := &Sessions{conversations: d}

	page, err := s.ReadSummary(context.Background(), "m:a", 7, 4000, true)
	if err != nil {
		t.Fatal(err)
	}
	if !d.readReq.IncludeReplies || !d.readReq.Published || d.readReq.View != session.ViewSummary || d.readReq.Before != 7 || d.readReq.Tail != 4000 {
		t.Fatalf("request = %+v, want a folded page before 7", d.readReq)
	}
	if len(page.Turns) != 1 || page.Previous != 42 || !page.HasEarlier || page.Status != "completed" {
		t.Fatalf("page = %+v", page)
	}
}

// TestReadSummaryRejectsRawEvents: an older daemon that ignores the view
// answers with events; the window must fold the transcript itself instead of
// showing a page with no rows.
func TestReadSummaryRejectsRawEvents(t *testing.T) {
	d := &fakeDaemon{readReply: store.Transcript{
		Events: []engine.Event{{Type: engine.TypeUser, Text: "first"}},
	}}
	s := &Sessions{conversations: d}

	if _, err := s.ReadSummary(context.Background(), "m:a", 0, 4000, false); err == nil {
		t.Fatal("a raw answer was accepted as a summary")
	}
}

// TestReadTurnAsksForOneTurn: opening a row names the turn, not a page.
func TestReadTurnAsksForOneTurn(t *testing.T) {
	want := &turnview.Turn{Key: "id:t1", ID: "t1"}
	d := &fakeDaemon{readReply: store.Transcript{Turn: want}}
	s := &Sessions{conversations: d}

	turn, err := s.ReadTurn(context.Background(), "m:a", "id:t1")
	if err != nil {
		t.Fatal(err)
	}
	if !d.readReq.Published || d.readReq.View != session.ViewTurn || d.readReq.TurnKey != "id:t1" {
		t.Fatalf("request = %+v, want one turn", d.readReq)
	}
	if turn != want {
		t.Fatalf("turn = %+v, want the reply's", turn)
	}
}
