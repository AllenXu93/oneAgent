package turnview

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

func TestConversationPageKeepsMessageOrderAndOnlyExecutionStats(t *testing.T) {
	for _, driver := range []string{"codex", "claude", "agy", "grok", "pi"} {
		t.Run(driver, func(t *testing.T) {
			now := time.Now().UTC()
			events := []engine.Event{
				{Type: "user", Text: "ask", MessageID: "u"},
				{Type: "thinking", Text: "hidden reasoning", Time: now},
				{Type: "tool_use", Tool: "exec", Kind: "shell", CallID: "a", Input: json.RawMessage(`{"command":"hidden command"}`), Time: now},
				{Type: "tool_result", CallID: "a", IsError: true, Output: "hidden output", Time: now.Add(time.Second)},
				{Type: "assistant", Text: "progress", MessageID: "m", Parts: []engine.MessagePart{{Type: "text", Text: "progress"}, {Type: "image", AttachmentID: "img_a"}}},
				{Type: "user", Kind: engine.UserSteer, Text: "steer", MessageID: "s"},
				{Type: "notice", Kind: engine.ActionRequested, Input: json.RawMessage(`{"id":"ask1","kind":"questions","questions":[{"id":"q","question":"ok?"}]}`)},
				{Type: "tool_use", Tool: "read", CallID: "b"},
				{Type: "assistant", Text: "done", MessageID: "d"},
			}
			for i := range events {
				events[i].TurnID = "t"
				events[i].TurnOrder = 1
			}
			turns := Build(events, "", "")
			rows := ConversationPage(turns, driver, false)
			if len(rows) != 1 || rows[0].Tools != 2 || rows[0].Thinking != 1 {
				t.Fatal(rows)
			}
			raw, err := json.Marshal(rows)
			if err != nil || strings.Contains(string(raw), "hidden") {
				t.Fatalf("trace leaked: %v %s", err, raw)
			}
			b := SummaryTurn(rows[0]).Blocks
			if len(b) != 7 || b[0].Text != "ask" || b[2].Text != "progress" || b[2].Parts[1].AttachmentID != "img_a" ||
				b[3].Text != "steer" || b[4].Action == nil || b[4].Action.ID != "ask1" || b[6].Text != "done" {
				t.Fatal(string(raw))
			}
			g := b[1].Steps
			if g == nil || g.From != 1 || g.To != 3 || g.Thinking != 1 || g.Tools != 1 || g.Failed != 1 || g.DurationMS != 1000 ||
				b[5].Steps == nil || b[5].Steps.Pending != 1 || b[5].Steps.From != 6 {
				t.Fatal(string(raw))
			}
			if turns[0].Blocks[2].Tool.Output != "hidden output" {
				t.Fatal("summary modified detail")
			}
		})
	}
}
