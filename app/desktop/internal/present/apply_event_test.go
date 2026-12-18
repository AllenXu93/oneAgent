package present

import (
	"fmt"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
)

// TestApplyEventBuildsTheLiveTurnInPlace: a tool call, its result, a streamed
// reply and an error are placed in the running turn the same way Detail places
// them, without presenting the transcript again.
func TestApplyEventBuildsTheLiveTurnInPlace(t *testing.T) {
	d := Detail(testSession(), []engine.Event{
		{Time: at(0), Turn: 1, TurnID: "t1", Type: engine.TypeUser, Text: "first"},
		{Time: at(1), Turn: 1, TurnID: "t1", Type: engine.TypeAssistant, Text: "done"},
		{Time: at(2), Turn: 2, TurnID: "t2", Type: engine.TypeUser, Text: "again"},
	})
	live := d.Turns[len(d.Turns)-1]

	call := engine.Event{
		Time: at(3), Turn: 2, TurnID: "t2", Type: engine.TypeToolUse,
		Tool: "shell", CallID: "c1", Summary: "go test ./...",
	}
	if !ApplyEvent(d, call) {
		t.Fatal("the tool call was not applied")
	}
	block := live.Blocks[len(live.Blocks)-1]
	if block.Kind != model.BlockTool || block.Tool.CallID != "c1" || block.Tool.Status != "pending" {
		t.Fatalf("tool block = %+v, want a pending call", block)
	}
	if live.Status != "running" {
		t.Fatalf("turn status = %q, want running while the tool is pending", live.Status)
	}

	if !ApplyEvent(d, engine.Event{
		Time: at(4), Turn: 2, TurnID: "t2", Type: engine.TypeToolResult,
		CallID: "c1", Output: "ok",
	}) {
		t.Fatal("the tool result was not applied")
	}
	if block.Tool.Status != "ok" || block.Tool.Output != "ok" {
		t.Fatalf("tool = %+v, want the result paired", block.Tool)
	}
	if live.Status != "done" {
		t.Fatalf("turn status = %q, want done after the result", live.Status)
	}

	// A streamed reply appears as its deltas arrive and is replaced in place by
	// the finished message of the same stream.
	if !ApplyEvent(d, engine.Event{Time: at(5), Turn: 2, TurnID: "t2", Type: engine.TypeAssistantDelta, StreamID: "a", Text: "Hel"}) {
		t.Fatal("the delta was not applied")
	}
	if !StreamingBlock(d, "a") {
		t.Fatal("the streamed block is not marked streaming")
	}
	if !ApplyEvent(d, engine.Event{Time: at(6), Turn: 2, TurnID: "t2", Type: engine.TypeAssistant, StreamID: "a", Text: "Hello"}) {
		t.Fatal("the finished message was not applied")
	}
	last := live.Blocks[len(live.Blocks)-1]
	if last.Text != "Hello" || last.Streaming || StreamingBlock(d, "a") {
		t.Fatalf("assistant block = %+v, want a finished Hello", last)
	}

	if !ApplyEvent(d, engine.Event{Time: at(7), Turn: 2, TurnID: "t2", Type: engine.TypeError, Text: "boom"}) {
		t.Fatal("the error was not applied")
	}
	if live.Status != "failed" {
		t.Fatalf("turn status = %q, want failed", live.Status)
	}
	if b := live.Blocks[len(live.Blocks)-1]; b.Kind != model.BlockError || b.Text != "boom" {
		t.Fatalf("last block = %+v, want the error", b)
	}
	if len(d.Turns) != 2 || d.Turns[0].Blocks[1].Text != "done" {
		t.Fatal("applying to the live turn changed an earlier one")
	}
	if !live.Finished.Equal(at(7)) {
		t.Fatalf("turn finished = %v, want the last event", live.Finished)
	}
}

// TestApplyEventRefusesWhatItCannotPlace: an event for another turn, or a
// result whose call the live turn does not hold, must be refused so the caller
// rebuilds instead of folding it into the wrong place.
func TestApplyEventRefusesWhatItCannotPlace(t *testing.T) {
	d := Detail(testSession(), []engine.Event{
		{Time: at(0), Turn: 1, TurnID: "t1", Type: engine.TypeUser, Text: "hi"},
		{Time: at(1), Turn: 1, TurnID: "t1", Type: engine.TypeToolUse, Tool: "shell", CallID: "c1"},
		{Time: at(2), Turn: 2, TurnID: "t2", Type: engine.TypeUser, Text: "next"},
	})
	if ApplyEvent(d, engine.Event{Time: at(3), Turn: 1, TurnID: "t1", Type: engine.TypeAssistant, Text: "late"}) {
		t.Fatal("an event for an earlier turn was applied to the live one")
	}
	if ApplyEvent(d, engine.Event{Time: at(3), Turn: 2, TurnID: "t2", Type: engine.TypeToolResult, CallID: "missing", Output: "?"}) {
		t.Fatal("a result without its call was applied")
	}
	if ApplyEvent(d, engine.Event{Time: at(3), Turn: 3, TurnID: "t3", Type: engine.TypeUser, Text: "new turn"}) {
		t.Fatal("a new turn's event was folded into the live one")
	}
	if ApplyEvent(d, engine.Event{Time: at(3), Turn: 2, TurnID: "t2", Type: engine.TypeUsage, UsageID: "u"}) {
		t.Fatal("an event ApplyEvent has no placement for was reported as applied")
	}
	if len(d.Turns) != 2 {
		t.Fatalf("turns = %d, want the refused events to add none", len(d.Turns))
	}
}

// liveDetail builds a transcript of earlier finished turns followed by one
// tool-dense live turn: every call has its result, so the live turn's status
// scan has to look through all of them.
func liveDetail(earlier int) *model.Detail {
	return Detail(testSession(), liveEvents(earlier))
}

func liveEvents(earlier int) []engine.Event {
	events := make([]engine.Event, 0, earlier*2+2002)
	for i := 0; i < earlier; i++ {
		id := fmt.Sprintf("t%d", i)
		events = append(events,
			engine.Event{Time: at(i * 2), Turn: i + 1, TurnID: id, Type: engine.TypeUser, Text: "ask"},
			engine.Event{Time: at(i*2 + 1), Turn: i + 1, TurnID: id, Type: engine.TypeAssistant, Text: "done"},
		)
	}
	live := fmt.Sprintf("t%d", earlier)
	base := at(earlier * 2)
	events = append(events, engine.Event{
		Time: base, Turn: earlier + 1, TurnID: live, Type: engine.TypeUser, Text: "go",
	})
	for i := 0; i < 1000; i++ {
		call := fmt.Sprintf("c%d", i)
		events = append(events,
			engine.Event{
				Time: base.Add(time.Duration(2*i+1) * time.Millisecond), Turn: earlier + 1,
				TurnID: live, Type: engine.TypeToolUse, Tool: "shell", CallID: call, Summary: "go test ./...",
			},
			engine.Event{
				Time: base.Add(time.Duration(2*i+2) * time.Millisecond), Turn: earlier + 1,
				TurnID: live, Type: engine.TypeToolResult, CallID: call, Output: "ok",
			},
		)
	}
	return engine.Canonicalize(events)
}

// BenchmarkApplyEventLiveTurn measures one frame's work as the window grows
// from a single turn to 500 turns. A frame belongs to the live turn only, so
// the cost must be the same at both sizes; a rebuild would grow with the
// window.
func BenchmarkApplyEventLiveTurn(b *testing.B) {
	for _, earlier := range []int{1, 500} {
		b.Run(fmt.Sprintf("earlier_turns_%d", earlier), func(b *testing.B) {
			d := liveDetail(earlier)
			turn := d.Turns[len(d.Turns)-1]
			blocks := len(turn.Blocks)
			event := engine.Event{
				Time: turn.Finished.Add(time.Second), TurnID: turn.ID, Turn: len(d.Turns),
				Type: engine.TypeToolUse, Tool: "shell", CallID: "c-new", Summary: "ls",
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				// Undo the previous iteration's append so every iteration
				// measures one frame of the same shape.
				turn.Blocks = turn.Blocks[:blocks]
				if !ApplyEvent(d, event) {
					b.Fatal("the live event was not applied")
				}
			}
		})
	}
}

// BenchmarkRebuildWindow is the path the frame took before ApplyEvent: present
// the whole window again. Both its bytes and its allocations grow with the
// number of turns, which is what a per-frame rebuild would cost.
func BenchmarkRebuildWindow(b *testing.B) {
	for _, earlier := range []int{1, 500} {
		b.Run(fmt.Sprintf("earlier_turns_%d", earlier), func(b *testing.B) {
			events := liveEvents(earlier)
			session := testSession()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if d := Detail(session, events); len(d.Turns) != earlier+1 {
					b.Fatalf("turns = %d, want %d", len(d.Turns), earlier+1)
				}
			}
		})
	}
}

func TestContextTracksLastCallAndCompaction(t *testing.T) {
	session := model.Session{Engine: "codex"}
	events := []engine.Event{
		{Time: at(0), Type: engine.TypeUsage, Usage: &engine.TokenUsage{Input: 900000}},
		{Time: at(1), Type: engine.TypeUsage, Kind: engine.ContextSnapshotKind, Input: []byte(`{"tokens":12345,"window":100000}`)},
		{Time: at(2), Type: engine.TypeUsage, Usage: &engine.TokenUsage{Input: 90000}},
	}
	if d := Detail(session, events[:1]); d.Context.Tokens != 0 {
		t.Fatal("billing delta interpreted as occupancy")
	}
	d := Detail(session, events)
	if d.Context.Tokens != 12345 || d.Context.Window != 100000 || d.ContextAt != at(1) {
		t.Fatalf("snapshot %+v", d.Context)
	}
	applyContext(d, engine.Event{Time: at(3), Type: engine.TypeNotice, Kind: engine.NoticeCompact, Text: "compacted: 12345 → 2500 tokens"})
	if d.Context.Tokens != 2500 || d.Context.Window != 100000 {
		t.Fatalf("post-compaction %+v", d.Context)
	}
	applyContext(d, engine.Event{Time: at(4), Type: engine.TypeNotice, Kind: engine.NoticeCompact, Text: "context compacted"})
	if d.Context.Tokens != 0 {
		t.Fatal("kept stale usage after compaction")
	}
}

func TestAgyContextIgnoresCumulativeACPBillingTotals(t *testing.T) {
	session := model.Session{Engine: "agy"}
	// Historical or steered Agy ACP promptResult usage has UsageID "oneagent-..."
	// without ContextSnapshotKind and sums every LLM call in the turn.
	billingOnly := []engine.Event{
		{
			Time: at(0), Type: engine.TypeUsage, UsageID: "oneagent-a1b2c3d4e5f60708:4294967296",
			Usage: &engine.TokenUsage{Model: "gemini-4-neon-xhigh", Input: 20000, CacheRead: 914000},
		},
	}
	if d := Detail(session, billingOnly); d.Context.Tokens != 0 {
		t.Fatalf("cumulative Agy ACP usage interpreted as occupancy: %+v", d.Context)
	}

	// Native per-step usage and explicit ACP ContextSnapshot events still update occupancy,
	// and a subsequent cumulative ACP billing total must not overwrite them.
	events := []engine.Event{
		{
			Time: at(1), Type: engine.TypeUsage, UsageID: "step-12",
			Usage: &engine.TokenUsage{Model: "gemini-4-neon-xhigh", Input: 10000, CacheRead: 110000},
		},
		{
			Time: at(2), Type: engine.TypeUsage, Kind: engine.ContextSnapshotKind,
			UsageID: "oneagent-a1b2c3d4e5f60708:4294967296",
			Usage:   &engine.TokenUsage{Model: "gemini-4-neon-xhigh", Input: 20000, CacheRead: 914000},
			Input:   []byte(`{"model":"gemini-4-neon-xhigh","tokens":180000,"window":512000}`),
		},
		{
			Time: at(3), Type: engine.TypeUsage, UsageID: "oneagent-a1b2c3d4e5f60708:4294967297",
			Usage: &engine.TokenUsage{Model: "gemini-4-neon-xhigh", Input: 30000, CacheRead: 904000},
		},
	}
	if d := Detail(session, events[:1]); d.Context.Tokens != 120000 {
		t.Fatalf("native per-step Agy usage = %+v, want 120000", d.Context)
	}
	d := Detail(session, events)
	if d.Context.Tokens != 180000 || d.Context.Window != 512000 || !d.ContextAt.Equal(at(2)) {
		t.Fatalf("context = %+v at %v, want 180000/512000 at %v", d.Context, d.ContextAt, at(2))
	}
}
