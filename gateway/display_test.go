//go:build darwin || linux

package gateway

import (
	"testing"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/AllenXu93/oneAgent/session"
)

func TestDisplayEventsPreserveRawPrompt(t *testing.T) {
	raw := `<send_user_message_question_reply>[{"questionItemId":"[\"request_user_input_async\",\"call_1\",0]","question":"语言？","answer":"中文"}]</send_user_message_question_reply>`
	parts := []engine.MessagePart{{Type: "text", Text: raw}, {Type: "image", AttachmentID: "img_1"}}
	events := []engine.Event{{Type: engine.TypeUser, Text: raw, Parts: parts}, {Type: engine.TypeAssistant, Text: raw}}
	out := displayEvents("codex", events)
	d := out[0].UserDisplay
	if d == nil || d.Text != "> 语言？\n\n中文" || d.Parts[1] != parts[1] || d.Parts[0].Text != d.Text {
		t.Fatalf("%+v", d)
	}
	if events[0].UserDisplay != nil || events[0].Parts[0].Text != raw || out[0].Text != raw || out[1].UserDisplay != nil {
		t.Fatal("raw content changed")
	}
	rows := []turnview.TurnView{{User: raw, Steers: []turnview.Steer{{Text: raw, Parts: parts}}}}
	displayRows("codex", rows)
	turn := turnview.SummaryTurn(rows[0])
	displayTurn("codex", turn)
	for _, display := range []*engine.PromptDisplay{rows[0].UserDisplay, rows[0].Steers[0].UserDisplay, turn.Blocks[0].UserDisplay, turn.Blocks[1].UserDisplay} {
		if display == nil || display.Text != d.Text {
			t.Fatalf("projection mismatch: %+v", display)
		}
	}
	w := streamWatch{view: session.ViewFull}
	w.ref.Engine = "codex"
	msg := streamMessage{Events: events, Updates: []streamUpdate{{Event: events[0]}}}
	w.decoratePrompts(&msg)
	if msg.Events[0].UserDisplay != nil {
		t.Fatal("decorated raw transcript")
	}
	w.view = session.ViewDefault
	w.decoratePrompts(&msg)
	if msg.Events[0].UserDisplay == nil || msg.Updates[0].Event.UserDisplay == nil {
		t.Fatal("missing display on watch")
	}
}
