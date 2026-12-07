//go:build darwin || linux

package daemon

import (
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

type nativeEvidence struct {
	queueClientID func(int64) string
	sameAgyImages func(worker, native string) bool
}

// reconcileConversation links user messages by their shared client ID when
// available. Older transcripts still use ordered matching inside a turn's time
// window.
func reconcileConversation(native, worker []observedEvent, latest session.Session, evidence *nativeEvidence) []local.ConversationEvent {
	out := make([]local.ConversationEvent, 0, len(native)+len(worker))
	used := make([]bool, len(native))
	// covered marks the native rows of a turn the worker owns, by event kind.
	// The worker saw the same turn with complete text and call ids, so a native
	// row that did not match one-to-one (a truncated reply, a call the CLI did
	// not name) is the same event, not another one.
	covered := make([]bool, len(native))
	var start, end, activeFrom time.Time
	// A Codex queue worker observes a turn owned by the native writer. It
	// cannot hide later native turns just because its own submission is pending.
	observingQueue := latest.Active != nil && latest.Active.CodexQueue != nil
	var turn string
	turnEnd := 0
	seek := 0
	nativeTurnEnd, nativeSeek := -1, 0
	queueDeliveryConfirmed := false
	byIdentity := make(map[string][]int)
	byClientID := make(map[string][]int)
	for i, item := range native {
		if e := item.event; e.Type == engine.TypeUser && e.ClientMessageID != "" {
			byClientID[e.ClientMessageID] = append(byClientID[e.ClientMessageID], i)
		}
		if id := eventMatch(item.event, latest.Engine); id != "" {
			byIdentity[id] = append(byIdentity[id], i)
		}
	}
	for i, item := range worker {
		e := item.event
		if e.Type == engine.TypeUser && e.ClientMessageID != "" {
			e.MessageID = store.MessageIdentity("client/" + e.ClientMessageID)
		}
		if i == 0 || e.TurnID != turn || (e.TurnID == "" && e.Type == engine.TypeUser) {
			turn, start, end = e.TurnID, e.Time, e.Time
			nativeTurnEnd = -1
			queueDeliveryConfirmed = false
			turnEnd = i + 1
			for j := i + 1; j < len(worker); j++ {
				next := worker[j].event
				if next.TurnID != turn || (turn == "" && next.Type == engine.TypeUser) {
					break
				}
				end = next.Time
				turnEnd = j + 1
			}
			if !observingQueue && turn != "" && latest.TurnID == turn && (latest.Status == session.StatusInProgress || latest.Status == session.StatusHeld) {
				activeFrom = start
			}
		}
		if queueDeliveryConfirmed && e.Type == engine.TypeError && e.Text == engine.CodexQueueUnconfirmed {
			continue
		}
		sources := []string{item.source}
		var link *store.CompletionLink
		id := eventMatch(e, latest.Engine)
		limit := end
		if turn != "" && latest.TurnID == turn && latest.Updated.After(end) {
			limit = latest.Updated
		}
		// A steer inside a managed turn is not a boundary in the native file;
		// only a new turn resets the window, which the block above already does.
		if !e.Imported && !start.IsZero() {
			candidates := byIdentity[id]
			matchedQueueID := false
			if e.Type == engine.TypeUser {
				clientID := e.ClientMessageID
				queued := latest.Engine == "codex" && isCodexQueuedPrompt(worker[i:turnEnd])
				if clientID == "" && queued {
					clientID = engine.CodexClientMessageID(e.TurnID)
				}
				exact := byClientID[clientID]
				switch {
				case len(exact) == 1:
					candidates, matchedQueueID = exact, true
				case len(exact) > 1 || e.ClientMessageID != "" && queued:
					candidates = nil
				default:
					var legacyID string
					if queued {
						legacyID = clientID
					}
					candidates, matchedQueueID = nativePromptCandidates(native, candidates, worker[i:turnEnd], start, limit, seek, latest.Engine, legacyID, evidence)
				}
			} else if nativeTurnEnd < 0 {
				// A matching answer cannot attribute an entire CLI turn by itself.
				candidates = nil
			}
			for _, j := range candidates {
				at := native[j].event.Time
				if used[j] {
					continue
				}
				if !matchedQueueID {
					if nativeTurnEnd >= 0 {
						if j >= nativeTurnEnd {
							break
						}
						if j < nativeSeek {
							continue
						}
					} else if j < seek || at.Before(start) || at.After(limit) {
						continue
					}
				}
				sources = append(sources, native[j].source)
				if !matchedQueueID || e.ClientMessageID == "" {
					e.MessageID = native[j].event.MessageID
				}
				// Older workers did not preserve Codex's native turn boundary.
				// Enrich the matched reply without changing its managed turn ID.
				if latest.Engine == "codex" && e.NativeMessageID == "" {
					e.NativeMessageID = native[j].event.NativeMessageID
				}
				// A CLI may stream an assistant line with zeroed usage and write
				// the real counts to its own transcript. The native copy is the
				// same API call, so its usage fills the worker's event instead of
				// disappearing with the duplicate.
				if e.Usage == nil && native[j].event.Usage != nil {
					e.Usage = native[j].event.Usage
					if e.UsageID == "" {
						e.UsageID = native[j].event.UsageID
					}
				}
				if latest.Engine == "agy" && e.Type == engine.TypeToolResult && hasMessageImages(native[j].event.Output) {
					e.Output = nativePromptImages(e.Output, native[j].event.Output)
				}
				if e.TurnID != "" {
					link = &store.CompletionLink{Offset: native[j].offset, Index: native[j].index, TurnID: e.TurnID, Turn: e.Turn}
				}
				used[j] = true
				if e.Type == engine.TypeUser {
					queueDeliveryConfirmed = queueDeliveryConfirmed || matchedQueueID
					// Once the prompt is matched, the original file may
					// timestamp its reply after the worker has finished.
					// The next native prompt is the boundary in that file.
					nativeTurnEnd = len(native)
					for k := j + 1; k < len(native); k++ {
						if native[k].event.Type == engine.TypeUser {
							nativeTurnEnd = k
							break
						}
					}
					e.Text = nativePromptImages(e.Text, native[j].event.Text)
					// Every kind of event the worker recorded for this turn is
					// already in the output, so a native row of that kind — a
					// truncated reply, an unnamed call — is its duplicate. A kind
					// the worker turn lacks came only from the CLI and stays.
					owned := make(map[string]bool, turnEnd-i)
					for _, item := range worker[i:turnEnd] {
						owned[item.event.Type] = true
					}
					for k := j; k < nativeTurnEnd; k++ {
						covered[k] = owned[native[k].event.Type]
					}
				}
				nativeSeek = j + 1
				seek = max(seek, nativeSeek)
				break
			}
		}
		out = append(out, local.ConversationEvent{Sources: sources, Event: e, NativeLink: link})
	}
	for i, item := range native {
		if !used[i] && !covered[i] && (activeFrom.IsZero() || item.event.Time.Before(activeFrom)) {
			e := item.event
			if latest.Engine == "codex" && strings.HasPrefix(e.ClientMessageID, "oneagent-") && len(byClientID[e.ClientMessageID]) == 1 {
				e.MessageID = store.MessageIdentity("client/" + e.ClientMessageID)
			}
			out = append(out, local.ConversationEvent{Sources: []string{item.source}, Event: e})
		}
	}
	slices.SortStableFunc(out, func(a, b local.ConversationEvent) int { return a.Event.Time.Compare(b.Event.Time) })
	return out
}

// isCodexQueuedPrompt also recognizes journals from builds that did not save
// the outgoing ID on the prompt.
func isCodexQueuedPrompt(turn []observedEvent) bool {
	if turn[0].event.TurnID == "" {
		return false
	}
	for _, next := range turn[1:] {
		e := next.event
		if e.Type == engine.TypeUser {
			break
		}
		if e.Kind == engine.NoticeWriterBusy && strings.HasPrefix(e.Text, "已加入 Codex 队列，") ||
			e.Type == engine.TypeError && e.Text == engine.CodexQueueUnconfirmed {
			return true
		}
	}
	return false
}

// Older native prompts are linked by their ID or by one matching prompt and
// matching output inside the turn window.
func nativePromptCandidates(native []observedEvent, candidates []int, turn []observedEvent, start, limit time.Time, seek int, engineID, queuedID string, evidence *nativeEvidence) ([]int, bool) {
	prompt := turn[0].event
	if queuedID != "" && evidence != nil && evidence.queueClientID != nil {
		var matches []int
		var unknown []int
		for _, j := range candidates {
			if j < seek {
				continue
			}
			id := native[j].event.ClientMessageID
			if id == "" {
				id = evidence.queueClientID(native[j].offset)
			}
			switch id {
			case queuedID:
				matches = append(matches, j)
			case "":
				unknown = append(unknown, j)
			}
		}
		switch len(matches) {
		case 0:
			candidates = unknown
		case 1:
			return matches, true
		default:
			return nil, false
		}
	}
	exact := -1
	match := -1
	count := 0
	for _, j := range candidates {
		e := native[j].event
		if j < seek || e.Time.Before(start) || e.Time.After(limit) {
			continue
		}
		if prompt.NativeMessageID != "" && e.NativeMessageID == prompt.NativeMessageID {
			if exact >= 0 {
				return nil, false
			}
			exact = j
		}
		match = j
		count++
	}
	if exact >= 0 {
		return []int{exact}, false
	}
	if count != 1 {
		return nil, false
	}
	nativeText := native[match].event.Text
	if nativeHasImages := hasMessageImages(nativeText); prompt.Text != nativeText && (hasMessageImages(prompt.Text) || nativeHasImages) {
		// Codex's rollout writes Markdown image references, while the worker
		// lists attachment paths. Both can point to the same cached images.
		sameCodexImages := engineID == "codex" && sameImageSources(prompt.Text, nativeText)
		// AGY can omit images from its history. Keep the worker's attachments
		// when the text-only copy is corroborated by the turn output below.
		agyTextCopy := engineID == "agy" && !nativeHasImages && messageMatchText(prompt.Text) == strings.TrimSpace(nativeText)
		// Newer Agy rows save copies of the same images under new paths.
		sameAgyImages := engineID == "agy" && nativeHasImages && evidence != nil && evidence.sameAgyImages != nil && evidence.sameAgyImages(prompt.Text, nativeText)
		if !sameCodexImages && !agyTextCopy && !sameAgyImages {
			return nil, false
		}
	}
	seen := map[string]bool{}
	for _, entry := range turn[1:] {
		// A steer sent while the turn runs is a worker-only user message; the
		// CLI does not write it to its transcript as a new prompt. It must not
		// end the evidence that links the opening prompt to its native copy.
		if entry.event.Type == engine.TypeUser {
			continue
		}
		// Thinking counts: a CLI that truncates a long reply in its own
		// transcript keeps the reasoning whole, so it still links the prompt to
		// the copy the worker recorded.
		if entry.event.Type == engine.TypeAssistant || entry.event.Type == engine.TypeThinking || entry.event.CallID != "" {
			if key := eventMatch(entry.event, engineID); key != "" {
				seen[key] = true
			}
		}
	}
	for _, entry := range native[match+1:] {
		if entry.event.Type == engine.TypeUser {
			break
		}
		if seen[eventMatch(entry.event, engineID)] {
			return []int{match}, false
		}
	}
	return nil, false
}

func nativePromptImages(worker, native string) string {
	_, images := engine.MessageParts(native)
	if len(images) == 0 {
		return worker
	}
	if messageMatchText(worker) == messageMatchText(native) {
		return native
	}
	const note = "\n\nLocal image files, to read with the Read tool:\n"
	text, _, hasAttachments := strings.Cut(worker, note)
	if refs := messageImages.FindAllString(native, -1); hasAttachments && len(refs) == len(images) {
		return text + "\n\n" + strings.Join(refs, "\n\n")
	}
	return worker
}

func sameImageSources(workerText, nativeText string) bool {
	_, worker := engine.MessageParts(workerText)
	_, native := engine.MessageParts(nativeText)
	return len(worker) > 0 && slices.EqualFunc(worker, native, func(a, b engine.MessageImage) bool {
		return a.Source != "" && a.Source == b.Source
	})
}

func hasMessageImages(text string) bool {
	return messageImages.MatchString(text) || strings.Contains(text, "Local image files, to read with the Read tool:")
}

func messageMatchText(text string) string {
	if before, _, ok := strings.Cut(text, "\n\nLocal image files, to read with the Read tool:"); ok {
		text = before
	}
	return strings.TrimSpace(messageImages.ReplaceAllString(text, ""))
}

func eventMatch(e engine.Event, engineID string) string {
	switch e.Type {
	case engine.TypeUser:
		text := messageMatchText(e.Text)
		if text == "" && hasMessageImages(e.Text) {
			text = "[images]"
		}
		if text != "" {
			return e.Type + "/" + text
		}
	case engine.TypeAssistant, engine.TypeThinking, engine.TypeNotice:
		if text := strings.TrimSpace(e.Text); text != "" {
			return e.Type + "/" + text
		}
	case engine.TypeToolResult:
		// agy names a call neither in its live steps nor in its native history,
		// so the tool's own output is what identifies the same call on both sides.
		if engineID == "agy" {
			if text := messageMatchText(e.Output); text != "" {
				return e.Type + "/" + text
			}
		}
		fallthrough
	case engine.TypeToolUse:
		if e.CallID != "" {
			return e.Type + "/" + e.CallID
		}
	case engine.TypeUsage:
		if e.UsageID != "" {
			return e.Type + "/" + e.UsageID
		}
	}
	return ""
}
