package session

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

func shortKinds(events []engine.Event) string {
	parts := make([]string, len(events))
	for i, e := range events {
		parts[i] = e.Type
		if e.Type == ToolEvent {
			parts[i] += ":" + e.Text
		}
	}
	return strings.Join(parts, " ")
}

func sample() store.Transcript {
	at := time.Date(2026, 11, 5, 1, 48, 0, 0, time.UTC)
	return store.Transcript{Session: "s", Status: "done", Next: 77, Events: []engine.Event{
		{Time: at, Type: engine.TypeUser, Text: "build it"},
		{Type: engine.TypeThinking, Text: "hm"},
		{Type: engine.TypeToolUse, Tool: "Bash", CallID: "a", Input: json.RawMessage(`{"command":"git log\nmore"}`)},
		{Type: engine.TypeToolUse, Tool: "Read", CallID: "b", Input: json.RawMessage(`{"file_path":"x.md"}`), Summary: "x.md"},
		{Type: engine.TypeToolResult, CallID: "b", Output: "body of the file", OutputBytes: 5000},
		{Type: engine.TypeToolResult, CallID: "a", Output: "--- FAIL: TestX", OutputBytes: 3100, IsError: true},
		{Type: engine.TypeNotice, Text: "model: m"},
		{Type: engine.TypeToolUse, Tool: "Bash", CallID: "c", Input: json.RawMessage(`{"command":"sleep 9"}`)},
		{Type: engine.TypeAssistant, Text: "all done"},
		{Type: engine.TypeError, Text: "boom"},
		{Type: engine.TypeToolResult, CallID: "gone", Tool: "Bash", Output: "late", OutputBytes: 4},
	}}
}

func TestDefaultViewJoinsToolCalls(t *testing.T) {
	got := Project(sample(), ViewDefault)
	if got.Session != "s" || got.Status != "done" || got.Next != 77 {
		t.Fatalf("the cursor and status must not change: %+v", got)
	}
	// Each call is one event at the place of the call: thinking is gone, and so are input
	// and the output of calls that worked.
	if want := "user tool:failed tool:ok notice tool:pending assistant error tool:ok"; shortKinds(got.Events) != want {
		t.Fatalf("events = %s, want %s", shortKinds(got.Events), want)
	}
	failed, ok, pending, orphan := got.Events[1], got.Events[2], got.Events[4], got.Events[7]
	if failed.Tool != "Bash" || failed.Summary != "git log" || !failed.IsError || failed.Output != "--- FAIL: TestX" || failed.OutputBytes != 3100 {
		t.Fatalf("failed call = %+v", failed)
	}
	if ok.Summary != "x.md" || ok.Output != "" || ok.OutputBytes != 5000 || ok.IsError {
		t.Fatalf("call that worked = %+v", ok)
	}
	if pending.Summary != "sleep 9" || pending.Text != ToolPending {
		t.Fatalf("pending call = %+v", pending)
	}
	if orphan.Tool != "Bash" || orphan.Text != ToolOK || orphan.OutputBytes != 4 {
		t.Fatalf("a result whose call is not in this page = %+v", orphan)
	}
	for _, e := range got.Events {
		if len(e.Input) != 0 || e.Type == engine.TypeThinking || e.Type == engine.TypeToolUse || e.Type == engine.TypeToolResult {
			t.Fatalf("default view kept %+v", e)
		}
	}
	data, _ := json.Marshal(got)
	if strings.Contains(string(data), `"input"`) || strings.Contains(string(data), "body of the file") {
		t.Fatalf("json has input or output of a call that worked: %s", data)
	}
}

// A result that lands on a later page still joins its call, instead of showing up as a
// nameless tool event.
func TestToolResultOnALaterPageJoinsItsCall(t *testing.T) {
	first, pending := ProjectWith([]engine.Event{
		{Type: engine.TypeToolUse, Tool: "Bash", CallID: "x", Summary: "git log"},
		{Type: engine.TypeToolUse, Tool: "view", Input: json.RawMessage(`{"path":"a"}`)},
	}, ViewDefault, nil)
	if shortKinds(first) != "tool:pending tool:pending" || len(pending) != 2 {
		t.Fatalf("first page = %s, pending %d", shortKinds(first), len(pending))
	}
	second, pending := ProjectWith([]engine.Event{
		{Type: engine.TypeToolResult, CallID: "x", Output: "out", OutputBytes: 3},
		{Type: engine.TypeToolResult, Tool: "VIEW_FILE", Output: "A"},
	}, ViewDefault, pending)
	if len(pending) != 0 {
		t.Fatalf("still pending: %+v", pending)
	}
	if shortKinds(second) != "tool:ok tool:ok" {
		t.Fatalf("second page = %s", shortKinds(second))
	}
	if second[0].Tool != "Bash" || second[0].Summary != "git log" || second[0].OutputBytes != 3 {
		t.Fatalf("named call = %+v", second[0])
	}
	if second[1].Summary != "view a" {
		t.Fatalf("anonymous call = %+v", second[1])
	}
}

func TestChatViewIsOnlyTheConversation(t *testing.T) {
	got := Project(sample(), ViewChat)
	if want := "user assistant error"; shortKinds(got.Events) != want {
		t.Fatalf("events = %s, want %s", shortKinds(got.Events), want)
	}
}

func TestFullViewIsEverything(t *testing.T) {
	in := sample()
	got := Project(in, ViewFull)
	if len(got.Events) != len(in.Events) || string(got.Events[2].Input) == "" || got.Events[1].Type != engine.TypeThinking {
		t.Fatalf("full view = %s", shortKinds(got.Events))
	}
}

// A CLI that gives no call ID is matched in order.
func TestToolResultsWithoutIDsPairInOrder(t *testing.T) {
	got := Project(store.Transcript{Events: []engine.Event{
		{Type: engine.TypeToolUse, Tool: "view", Input: json.RawMessage(`{"path":"a"}`)},
		{Type: engine.TypeToolUse, Tool: "view", Input: json.RawMessage(`{"path":"b"}`)},
		{Type: engine.TypeToolResult, Tool: "VIEW_FILE", Output: "A", IsError: true},
		{Type: engine.TypeToolResult, Tool: "VIEW_FILE", Output: "B"},
	}}, ViewDefault)
	if want := "tool:failed tool:ok"; shortKinds(got.Events) != want || got.Events[0].Output != "A" || got.Events[1].Summary != "view b" {
		t.Fatalf("events = %+v", got.Events)
	}
}

func TestReadAppliesTheViewBeforeTail(t *testing.T) {
	h := newHarness(t)
	s := h.run("tools")
	h.waitFor(s.ID, StatusCompleted)
	ctx := t.Context()
	chat, err := h.manager.Read(ctx, ReadParams{ID: s.ID, View: ViewChat, Tail: 1})
	if err != nil || len(chat.Events) != 1 || chat.Events[0].Text != "all done" {
		t.Fatalf("chat tail = %+v, %v", chat.Events, err)
	}
	def, err := h.manager.Read(ctx, ReadParams{ID: s.ID})
	if err != nil {
		t.Fatal(err)
	}
	// user, tool Bash (ok), tool Read (failed), reply: thinking is gone.
	if want := "user tool:ok tool:failed assistant"; shortKinds(def.Events) != want {
		t.Fatalf("default = %s, want %s", shortKinds(def.Events), want)
	}
	if def.Events[1].Summary != "git log --oneline" || def.Events[2].Summary != "docs/x.md" || !strings.Contains(def.Events[2].Output, "FAIL: TestX") {
		t.Fatalf("tools = %+v", def.Events[1:3])
	}
	// What was stored was cut: the output was 13 KB of lines, and the call saved its size.
	full, err := h.manager.Read(ctx, ReadParams{ID: s.ID, View: ViewFull})
	if err != nil {
		t.Fatal(err)
	}
	var result engine.Event
	for _, e := range full.Events {
		if e.Type == engine.TypeToolResult && e.CallID == "t1" {
			result = e
		}
	}
	if result.OutputBytes < 10000 || len(result.Output) > 4300 || !strings.Contains(result.Output, "bytes omitted ...]") {
		t.Fatalf("stored output: %d bytes of %d: %.80q", len(result.Output), result.OutputBytes, result.Output)
	}
	if def.Next != full.Next || def.Next != chat.Next {
		t.Fatalf("cursors differ: %d %d %d", def.Next, full.Next, chat.Next)
	}
}
