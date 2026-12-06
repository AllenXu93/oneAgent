package turnview

import (
	"iter"

	"github.com/AllenXu93/oneAgent/engine"
)

type ForkAction = engine.ForkAction

// ForkMessages describes boundaries in visible transcript order. Source-side
// revalidation uses the same final-reply and previous-message rules as the UI.
func ForkMessages(turns []*Turn, running bool) iter.Seq2[*Block, engine.ForkMessage] {
	return func(yield func(*Block, engine.ForkMessage) bool) {
		previous, previousReply := "", ""
		for i, t := range turns {
			var final *Block
			for _, b := range t.Blocks {
				if b.Kind == BlockAssistant {
					final = b
				}
			}
			completed := t.Status != "failed" && t.Status != "incomplete" && !(running && i == len(turns)-1)
			for _, b := range t.Blocks {
				message := engine.ForkMessage{Role: b.Kind, MessageID: b.MessageID, NativeID: b.NativeID, PreviousNative: previous, PreviousReply: previousReply, Final: b == final, Completed: completed}
				if b.NativeID != "" {
					previous = b.NativeID
				}
				if b.Kind == BlockAssistant && b.MessageID != "" {
					previousReply = b.MessageID
				}
				if !b.Streaming && (b.Kind == BlockUser || b.Kind == BlockAssistant) && !yield(b, message) {
					return
				}
			}
		}
	}
}

func ForkActions(name string, turns []*Turn, running bool) map[*Block]ForkAction {
	actions := make(map[*Block]ForkAction)
	driver, err := engine.Lookup(name)
	for b, m := range ForkMessages(turns, running) {
		if b.Fork != nil {
			actions[b] = *b.Fork
			continue
		}
		if err == nil {
			if action, ok := engine.MessageFork(driver, m); ok {
				actions[b] = action
			}
		}
	}
	return actions
}

func AttachForkActions(name string, turns []*Turn, running bool) {
	for b, action := range ForkActions(name, turns, running) {
		b.Fork = &action
	}
}
