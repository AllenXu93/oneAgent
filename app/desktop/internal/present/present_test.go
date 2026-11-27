package present

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
)

func testSession() model.Session {
	return model.Session{
		Key: "s", Title: "test", Engine: "claude",
		Model: "claude-opus-5.5", Effort: "high",
	}
}

func at(sec int) time.Time {
	return time.Date(2026, 11, 9, 12, 0, sec, 0, time.UTC)
}

func TestDetailPairsToolsAndBuildsTurns(t *testing.T) {
	input, _ := json.Marshal(map[string]any{
		"file_path":  "pricing/pricing.go",
		"old_string": "old",
		"new_string": "new",
	})
	events := []engine.Event{
		{Time: at(0), Turn: 1, TurnID: "t1", Type: engine.TypeUser, Text: "fix it"},
		{Time: at(1), Turn: 1, TurnID: "t1", Type: engine.TypeThinking, Text: "look at CostAt"},
		{Time: at(2), Turn: 1, TurnID: "t1", Type: engine.TypeToolUse, Tool: "Edit", CallID: "c1", Kind: engine.ToolKindEdit, Summary: "Edit pricing.go", Input: input},
		{Time: at(3), Turn: 1, TurnID: "t1", Type: engine.TypeToolResult, CallID: "c1", Output: "updated"},
		{
			Time: at(4), Turn: 1, TurnID: "t1", Type: engine.TypeAssistant, Text: "done",
			UsageID: "u1",
			Usage:   &engine.TokenUsage{Model: "claude-opus-5.5", Input: 1_000_000},
		},
		{Time: at(5), Turn: 2, TurnID: "t2", Type: engine.TypeUser, Text: "next"},
	}
	// Stored transcripts arrive canonical; the store's normalization is what
	// fills the tool's argument fields from its input.
	events = engine.Canonicalize(events)

	d := Detail(testSession(), events)
	if len(d.Turns) != 2 {
		t.Fatalf("turns = %d, want 2", len(d.Turns))
	}
	first := d.Turns[0]
	if first.Status != "done" {
		t.Fatalf("first status = %q, want done", first.Status)
	}
	if len(first.Blocks) != 4 {
		t.Fatalf("blocks = %d, want 4", len(first.Blocks))
	}
	tool := first.Blocks[2].Tool
	if tool == nil {
		t.Fatal("third block is not a tool")
	}
	if tool.Status != "ok" || tool.Output != "updated" {
		t.Fatalf("tool = %+v, want paired result", tool)
	}
	if !tool.HasDiff() || tool.OldText != "old" || tool.NewText != "new" {
		t.Fatalf("edit text = %q -> %q, want old -> new", tool.OldText, tool.NewText)
	}
	if last := first.Blocks[3]; last.Kind != model.BlockAssistant || last.Text != "done" {
		t.Fatalf("last block = %+v, want assistant done", last)
	}
	if first.Cost.CostUSD != 4 {
		t.Fatalf("turn cost = %v, want 4", first.Cost.CostUSD)
	}
	if d.Turns[1].Status != "running" {
		t.Fatalf("second status = %q, want running", d.Turns[1].Status)
	}
	if !strings.Contains(strings.Join(d.Raw, "\n"), "tool_use") || !strings.Contains(strings.Join(d.Raw, "\n"), "Edit") {
		t.Fatalf("raw log missing tool use:\n%s", strings.Join(d.Raw, "\n"))
	}
}

// TestApplyDeltaExtendsTheLiveBlockInPlace: a delta frame updates the block it
// belongs to without presenting the transcript again, and a delta for another
// turn is refused rather than folded into the wrong reply.
func TestApplyDeltaExtendsTheLiveBlockInPlace(t *testing.T) {
	d := Detail(testSession(), []engine.Event{
		{Time: at(0), Turn: 1, TurnID: "t1", Type: engine.TypeUser, Text: "hi"},
		{Time: at(1), Turn: 1, TurnID: "t1", Type: engine.TypeAssistantDelta, StreamID: "a", Text: "Hel"},
	})
	if !ApplyDelta(d, engine.Event{Time: at(2), TurnID: "t1", Type: engine.TypeAssistantDelta, StreamID: "a", Text: "lo"}) {
		t.Fatal("delta was not applied")
	}
	turn := d.Turns[0]
	block := turn.Blocks[len(turn.Blocks)-1]
	if block.Kind != model.BlockAssistant || block.Text != "Hello" || !block.Streaming || block.StreamID != "a" {
		t.Fatalf("assistant block = %+v, want streaming Hello", block)
	}
	// A snapshot replaces what the block holds instead of appending to it.
	ApplyDelta(d, engine.Event{Time: at(3), TurnID: "t1", Type: engine.TypeAssistantDelta, StreamID: "a", Text: "Hello!", DeltaSnapshot: true})
	if got := turn.Blocks[len(turn.Blocks)-1].Text; got != "Hello!" {
		t.Fatalf("snapshot text = %q, want Hello!", got)
	}
	// Thinking gets a block of its own; the assistant text is untouched.
	ApplyDelta(d, engine.Event{Time: at(4), TurnID: "t1", Type: engine.TypeThinkingDelta, StreamID: "th", Text: "hmm"})
	if len(turn.Blocks) != 3 || turn.Blocks[2].Kind != model.BlockThinking || turn.Blocks[2].Text != "hmm" {
		t.Fatalf("blocks = %+v, want user, assistant, thinking", turn.Blocks)
	}
	if ApplyDelta(d, engine.Event{Time: at(5), TurnID: "other", Type: engine.TypeAssistantDelta, StreamID: "a", Text: "!"}) {
		t.Fatal("a delta for another turn was applied to the live one")
	}
}

func TestDetailReplacesDeltasWithTheCompleteMessage(t *testing.T) {
	events := []engine.Event{
		{Time: at(0), Turn: 1, TurnID: "t1", Type: engine.TypeUser, Text: "hi"},
		{Time: at(1), Turn: 1, TurnID: "t1", Type: engine.TypeAssistantDelta, StreamID: "a", Text: "Hel"},
		{Time: at(2), Turn: 1, TurnID: "t1", Type: engine.TypeAssistantDelta, StreamID: "a", Text: "lo"},
		{Time: at(3), Turn: 1, TurnID: "t1", Type: engine.TypeAssistant, StreamID: "a", Text: "Hello"},
	}
	d := Detail(testSession(), events)
	if len(d.Turns) != 1 {
		t.Fatalf("turns = %d", len(d.Turns))
	}
	if got := len(d.Turns[0].Blocks); got != 2 {
		t.Fatalf("blocks = %d, want user + assistant", got)
	}
	b := d.Turns[0].Blocks[1]
	if b.Text != "Hello" || b.Streaming {
		t.Fatalf("assistant = %+v, want complete Hello", b)
	}
}

func TestDetailKeepsOrderedImagePartsThroughReplyAndToolCompletion(t *testing.T) {
	parts := []engine.MessagePart{
		{Type: "text", Text: "before"},
		{Type: "image", AttachmentID: "first", Status: "ready"},
		{Type: "text", Text: "between"},
		{Type: "image", AttachmentID: "second", Status: "missing"},
	}
	events := []engine.Event{
		{Time: at(0), TurnID: "first", Type: engine.TypeUser, Parts: parts[1:2]},
		{Time: at(1), TurnID: "first", Type: engine.TypeToolUse, Tool: "Read", CallID: "read"},
		{Time: at(2), TurnID: "first", Type: engine.TypeToolResult, CallID: "read", Parts: parts},
		{Time: at(3), TurnID: "first", Type: engine.TypeAssistantDelta, StreamID: "reply", Text: "draft"},
		{Time: at(4), TurnID: "first", Type: engine.TypeAssistant, StreamID: "reply", Parts: parts},
	}
	d := Detail(testSession(), events)
	blocks := d.Turns[0].Blocks
	if len(blocks) != 3 || blocks[0].Parts[0].AttachmentID != "first" || blocks[2].Streaming {
		t.Fatalf("image-only prompt or final reply disappeared: %+v", blocks)
	}
	for _, got := range [][]engine.MessagePart{blocks[1].Tool.OutputParts, blocks[2].Parts} {
		if len(got) != len(parts) {
			t.Fatalf("image parts = %+v", got)
		}
		for i := range got {
			if got[i] != parts[i] {
				t.Fatalf("part %d = %+v, want %+v", i, got[i], parts[i])
			}
		}
	}
}

// TestDetailUsesCanonicalTurnsForCollectedEvents covers the local store's
// shape: the CLI recorded no turn, and the store's normalization assigned one
// before the event reached the desktop. The view does not infer it again.
func TestDetailUsesCanonicalTurnsForCollectedEvents(t *testing.T) {
	events := engine.Canonicalize([]engine.Event{
		{Time: at(0), Type: engine.TypeUser, Text: "first"},
		{Time: at(1), Type: engine.TypeAssistant, Text: "one"},
		{Time: at(2), Type: engine.TypeUser, Text: "second"},
		{Time: at(3), Type: engine.TypeAssistant, Text: "two"},
	})
	d := Detail(testSession(), events)
	if len(d.Turns) != 2 {
		t.Fatalf("turns = %d, want 2", len(d.Turns))
	}
	if d.Turns[1].Blocks[0].Text != "second" {
		t.Fatalf("second turn starts with %q", d.Turns[1].Blocks[0].Text)
	}
}

func TestDetailMarksAnEventError(t *testing.T) {
	events := []engine.Event{
		{Time: at(0), Turn: 1, TurnID: "t1", Type: engine.TypeUser, Text: "run"},
		{Time: at(1), Turn: 1, TurnID: "t1", Type: engine.TypeError, Text: "rate limited"},
	}
	d := Detail(testSession(), events)
	if d.Turns[0].Status != "failed" {
		t.Fatalf("status = %q, want failed", d.Turns[0].Status)
	}
}

func TestDetailFoldsRecoveredAgyToolErrors(t *testing.T) {
	const message = "invalid line range: StartLine 450 is greater than EndLine 100"
	const nativeError = "Created At: 2026-11-26T11:33:27+08:00\nCompleted At: 2026-11-26T11:33:29+08:00\nEncountered error in step execution: " + message
	for _, tc := range []struct {
		name, sessionStatus, wantStatus string
		liveResult, reply, turnFailure  bool
	}{
		{name: "recovered with matching tool result", liveResult: true, reply: true, wantStatus: "done"},
		{name: "recovered in native history", reply: true, wantStatus: "done"},
		{name: "still running", sessionStatus: "in_progress", liveResult: true, wantStatus: "done"},
		{name: "unrecovered", liveResult: true, wantStatus: "failed"},
		{name: "separate turn failure", liveResult: true, reply: true, turnFailure: true, wantStatus: "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testSession()
			s.Engine, s.Status = "agy", tc.sessionStatus
			events := []engine.Event{
				{Time: at(0), TurnID: "t1", Type: engine.TypeUser, Text: "read it"},
				{Time: at(1), TurnID: "t1", Type: engine.TypeError, Text: nativeError},
			}
			if tc.liveResult {
				events = append(events,
					engine.Event{Time: at(2), TurnID: "t1", Type: engine.TypeToolUse, Tool: "read_file", CallID: "read"},
					engine.Event{Time: at(3), TurnID: "t1", Type: engine.TypeToolResult, CallID: "read", Output: message, IsError: true})
			}
			if tc.reply {
				events = append(events, engine.Event{Time: at(4), TurnID: "t1", Type: engine.TypeAssistant, Text: "answered"})
			}
			if tc.turnFailure {
				events = append(events, engine.Event{Time: at(5), TurnID: "t1", Type: engine.TypeError, Text: "model disconnected"})
			}
			d := Detail(s, events)
			turn := d.Turns[0]
			if turn.Status != tc.wantStatus {
				t.Fatalf("status = %q, want %q", turn.Status, tc.wantStatus)
			}
			var toolErrors, turnErrors int
			for _, block := range turn.Blocks {
				if block.Kind == model.BlockTool && block.Tool.IsError && strings.Contains(block.Tool.Output, message) {
					toolErrors++
				}
				if block.Kind == model.BlockError {
					turnErrors++
					if tc.turnFailure && block.Text != "model disconnected" {
						t.Fatalf("wrong error in the conversation body: %q", block.Text)
					}
				}
			}
			wantTurnErrors := 0
			if tc.wantStatus == "failed" {
				wantTurnErrors = 1
			}
			if toolErrors != 1 || turnErrors != wantTurnErrors {
				t.Fatalf("tool errors = %d, turn errors = %d, want 1 and %d", toolErrors, turnErrors, wantTurnErrors)
			}
			if events[1].Type != engine.TypeError || events[1].Text != nativeError ||
				!strings.Contains(strings.Join(d.Raw, "\n"), "error           Created At:") {
				t.Fatal("raw history must retain the original error")
			}
		})
	}
}

// TestDetailDoesNotFailARefusedStart: another process owning the writer stops the
// send before the turn runs. The turn is incomplete, not failed, and keeps the
// error block so the reason stays visible.
func TestDetailDoesNotFailARefusedStart(t *testing.T) {
	events := []engine.Event{
		{Time: at(0), Turn: 1, TurnID: "t1", Type: engine.TypeUser, Text: "run"},
		{Time: at(1), Turn: 1, TurnID: "t1", Type: engine.TypeError,
			Text: "codex app-server thread/resume: rpc -32600: thread x already has an active writer"},
	}
	d := Detail(testSession(), events)
	if d.Turns[0].Status != "incomplete" {
		t.Fatalf("status = %q, want incomplete", d.Turns[0].Status)
	}
	if len(d.Turns[0].Blocks) != 2 || d.Turns[0].Blocks[1].Kind != model.BlockError {
		t.Fatalf("blocks = %+v, want the error kept", d.Turns[0].Blocks)
	}
}

// TestDetailReadsCompactionAsItsOwnBlock: every driver reports a compaction as
// one notice, with the context sizes where it knows them. The window shows it
// as its own line, so the notice becomes a compact block instead of a folded
// step. A transcript written before notices carried a kind reads the same.
func TestDetailReadsCompactionAsItsOwnBlock(t *testing.T) {
	events := []engine.Event{
		{Time: at(0), Turn: 1, TurnID: "t1", Type: engine.TypeUser, Text: "go"},
		{Time: at(1), Turn: 1, TurnID: "t1", Type: engine.TypeNotice, Kind: engine.NoticeCompact,
			Text: "compacted: 168501 → 12617 tokens"},
		{Time: at(2), Turn: 2, TurnID: "t2", Type: engine.TypeNotice, Kind: engine.NoticeCompact,
			Text: "compacted: 9000 → ~1200 tokens"},
		{Time: at(3), Turn: 3, TurnID: "t3", Type: engine.TypeNotice, Text: "context compacted"},
		{Time: at(4), Turn: 4, TurnID: "t4", Type: engine.TypeNotice, Kind: engine.NoticeWriterBusy,
			Text: "正在等待写入"},
	}
	d := Detail(testSession(), events)

	claude := d.Turns[0].Blocks[1]
	if claude.Kind != model.BlockCompact || claude.TokensBefore != 168501 || claude.TokensAfter != 12617 {
		t.Fatalf("claude compaction = %+v", claude)
	}
	pi := d.Turns[1].Blocks[0]
	if pi.Kind != model.BlockCompact || pi.TokensBefore != 9000 || pi.TokensAfter != 1200 {
		t.Fatalf("pi compaction = %+v", pi)
	}
	codex := d.Turns[2].Blocks[0]
	if codex.Kind != model.BlockCompact || codex.TokensBefore != 0 || codex.TokensAfter != 0 {
		t.Fatalf("codex compaction = %+v", codex)
	}
	if other := d.Turns[3].Blocks[0]; other.Kind != model.BlockWriterWait {
		t.Fatalf("other notice = %+v, want the writer wait it was", other)
	}
}

// TestDetailReadsWatchNotificationAsItsOwnBlock: a message `oneagent watch`
// delivers is a system notification, not a prompt the user wrote. It becomes a
// watch block with the session and outcome parsed out, including a multi-line
// error; ordinary text that merely quotes the header stays a prompt.
func TestDetailReadsWatchNotificationAsItsOwnBlock(t *testing.T) {
	notification := "[oneAgent session notification]\nsession: m7\nturn: t9\nstatus: failed\nerror: boom\nsecond line"
	events := []engine.Event{
		{Time: at(0), Turn: 1, TurnID: "t1", Type: engine.TypeUser, Text: notification},
		{Time: at(1), Turn: 1, TurnID: "t1", Type: engine.TypeAssistant, Text: "看到了"},
		{Time: at(2), Turn: 2, TurnID: "t2", Type: engine.TypeUser, Text: "解释一下 [oneAgent session notification] 是什么"},
	}
	d := Detail(testSession(), events)

	b := d.Turns[0].Blocks[0]
	if b.Kind != model.BlockWatch || b.Watch == nil {
		t.Fatalf("notification block = %+v", b)
	}
	w := b.Watch
	if w.Session != "m7" || w.Turn != "t9" || w.Status != "failed" || w.Error != "boom\nsecond line" {
		t.Fatalf("watch = %+v", w)
	}
	if plain := d.Turns[1].Blocks[0]; plain.Kind != model.BlockUser {
		t.Fatalf("quoted header = %+v, want a user message", plain)
	}
}

// TestDetailCarriesNativeMessageIDs: a branch is named by the CLI's own message
// ID, so every message that reports one keeps it on its block.
func TestDetailCarriesNativeMessageIDs(t *testing.T) {
	events := []engine.Event{
		{Time: at(0), Turn: 1, TurnID: "t1", Type: engine.TypeUser, Text: "hi", NativeMessageID: "u1"},
		{Time: at(1), Turn: 1, TurnID: "t1", Type: engine.TypeToolUse, Tool: "Read", CallID: "c1", NativeMessageID: "t1-use"},
		{Time: at(2), Turn: 1, TurnID: "t1", Type: engine.TypeToolResult, CallID: "c1", Output: "x", NativeMessageID: "r1"},
		{Time: at(3), Turn: 1, TurnID: "t1", Type: engine.TypeAssistant, Text: "done", NativeMessageID: "a1"},
	}
	d := Detail(testSession(), events)
	blocks := d.Turns[0].Blocks
	if len(blocks) != 3 {
		t.Fatalf("blocks = %d, want 3", len(blocks))
	}
	// The tool block takes the result's message: a branch after it keeps the
	// call and what it returned.
	for i, want := range []string{"u1", "r1", "a1"} {
		if blocks[i].NativeID != want {
			t.Fatalf("block %d (%s) native id = %q, want %q", i, blocks[i].Kind, blocks[i].NativeID, want)
		}
	}
}
