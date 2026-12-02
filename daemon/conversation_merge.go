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

// reconcileConversation matches only inside a managed turn's time window, with
// ordered, exact content matches. A later native turn with the same prompt is
// its own event. While the latest managed turn is open, its native copy waits
// for the worker to finish reporting it.
func reconcileConversation(native, worker []observedEvent, latest session.Session) []local.ConversationEvent {
	out := make([]local.ConversationEvent, 0, len(native)+len(worker))
	used := make([]bool, len(native))
	// covered marks the native rows of a turn the worker owns, by event kind.
	// The worker saw the same turn with complete text and call ids, so a native
	// row that did not match one-to-one (a truncated reply, a call the CLI did
	// not name) is the same event, not another one.
	covered := make([]bool, len(native))
	var start, end, activeFrom time.Time
	var turn string
	turnEnd := 0
	seek := 0
	nativeTurnEnd := -1
	byIdentity := make(map[string][]int)
	for i, item := range native {
		if id := eventMatch(item.event, latest.Engine); id != "" {
			byIdentity[id] = append(byIdentity[id], i)
		}
	}
	for i, item := range worker {
		e := item.event
		if i == 0 || e.TurnID != turn || (e.TurnID == "" && e.Type == engine.TypeUser) {
			turn, start, end = e.TurnID, e.Time, e.Time
			nativeTurnEnd = -1
			turnEnd = i + 1
			for j := i + 1; j < len(worker); j++ {
				next := worker[j].event
				if next.TurnID != turn || (turn == "" && next.Type == engine.TypeUser) {
					break
				}
				end = next.Time
				turnEnd = j + 1
			}
			if turn != "" && latest.TurnID == turn && (latest.Status == session.StatusInProgress || latest.Status == session.StatusHeld) {
				activeFrom = start
			}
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
		if id != "" && !e.Imported && !start.IsZero() {
			candidates := byIdentity[id]
			if e.Type == engine.TypeUser {
				candidates = nativePromptCandidates(native, candidates, worker[i:turnEnd], start, limit, seek, latest.Engine)
			} else if nativeTurnEnd < 0 {
				// A matching answer cannot attribute an entire CLI turn by itself.
				candidates = nil
			}
			for _, j := range candidates {
				at := native[j].event.Time
				if j < seek {
					continue
				}
				if nativeTurnEnd >= 0 {
					if j >= nativeTurnEnd {
						break
					}
				} else if at.Before(start) || at.After(limit) {
					continue
				}
				sources = append(sources, native[j].source)
				e.MessageID = native[j].event.MessageID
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
				if e.TurnID != "" {
					link = &store.CompletionLink{Offset: native[j].offset, Index: native[j].index, TurnID: e.TurnID, Turn: e.Turn}
				}
				used[j] = true
				if e.Type == engine.TypeUser {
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
					if _, images := engine.MessageParts(native[j].event.Text); len(images) > 0 {
						e.Text = native[j].event.Text
					}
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
				seek = j + 1
				break
			}
		}
		out = append(out, local.ConversationEvent{Sources: sources, Event: e, NativeLink: link})
	}
	for i, item := range native {
		if !used[i] && !covered[i] && (activeFrom.IsZero() || item.event.Time.Before(activeFrom)) {
			out = append(out, local.ConversationEvent{Sources: []string{item.source}, Event: item.event})
		}
	}
	slices.SortStableFunc(out, func(a, b local.ConversationEvent) int { return a.Event.Time.Compare(b.Event.Time) })
	return out
}

// A native prompt is linked by a shared native ID, or by one matching prompt
// accompanied by matching output before the next native prompt. Identical
// prompts in the same window remain independent even if one answer matches.
func nativePromptCandidates(native []observedEvent, candidates []int, turn []observedEvent, start, limit time.Time, seek int, engineID string) []int {
	prompt := turn[0].event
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
				return nil
			}
			exact = j
		}
		match = j
		count++
	}
	if exact >= 0 {
		return []int{exact}
	}
	if count != 1 {
		return nil
	}
	nativeText := native[match].event.Text
	if nativeHasImages := hasMessageImages(nativeText); prompt.Text != nativeText && (hasMessageImages(prompt.Text) || nativeHasImages) {
		// AGY's history can omit images from a prompt. Match a text-only copy
		// if the turn output below corroborates it, retaining the worker's images.
		if engineID != "agy" || nativeHasImages || messageMatchText(prompt.Text) != strings.TrimSpace(nativeText) {
			return nil
		}
	}
	evidence := map[string]bool{}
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
				evidence[key] = true
			}
		}
	}
	for _, entry := range native[match+1:] {
		if entry.event.Type == engine.TypeUser {
			break
		}
		if evidence[eventMatch(entry.event, engineID)] {
			return []int{match}
		}
	}
	return nil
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
			if text := strings.TrimSpace(e.Output); text != "" {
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
