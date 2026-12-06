package turnview

import "testing"

// A driver that copies history instead of forking natively needs the reply
// before a prompt, not just the prompt, to know where its branch stops.
func TestForkMessagesCarriesThePreviousReply(t *testing.T) {
	turns := []*Turn{{
		Status: "done",
		Blocks: []*Block{
			{Kind: BlockUser, MessageID: "u1"},
			{Kind: BlockAssistant, MessageID: "a1"},
			{Kind: BlockTool, MessageID: "t1"},
			{Kind: BlockUser, MessageID: "u2"},
			{Kind: BlockAssistant, MessageID: "a2"},
			{Kind: BlockUser, MessageID: "u3"},
		},
	}}
	got := map[string]string{}
	for _, message := range ForkMessages(turns, false) {
		got[message.MessageID] = message.PreviousReply
	}
	want := map[string]string{"u1": "", "a1": "", "u2": "a1", "a2": "a1", "u3": "a2"}
	for id, reply := range want {
		if got[id] != reply {
			t.Errorf("%s previous reply = %q, want %q", id, got[id], reply)
		}
	}
}
