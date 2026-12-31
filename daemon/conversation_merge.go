//go:build darwin || linux

package daemon

import (
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/engine/driver/message"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

func nativeEventAfterNextChain(at, _ /* rootCreated */, nextChainAt time.Time) bool {
	if nextChainAt.IsZero() || at.IsZero() {
		return false
	}
	return !at.Before(nextChainAt)
}

func reconcileConversationBounded(native, worker []observedEvent, latest session.Session, rootCreated, nextChainAt time.Time, evidence *nativeEvidence) []local.ConversationEvent {
	if !nextChainAt.IsZero() {
		bounded := make([]observedEvent, 0, len(native))
		for _, item := range native {
			if !nativeEventAfterNextChain(item.event.Time, rootCreated, nextChainAt) {
				bounded = append(bounded, item)
			}
		}
		native = bounded
	}
	return reconcileConversation(native, worker, latest, evidence)
}

type nativeEvidence struct {
	queueClientID func(int64) string
	sameAgyImages func(worker, native string) bool
}

// promptClockSkew tolerates small timestamp differences between a worker
// logging an outgoing prompt and a file-ordered CLI stamping CreatedAt.
const promptClockSkew = 2 * time.Second

type mergedBlock struct {
	start  time.Time
	events []local.ConversationEvent
}

// reconcileConversation anchors matched worker turns onto their native slots in
// file order instead of resorting every event globally by timestamp. Native
// turns stay contiguous, steered native prompts extend the matched turn instead
// of duplicating its tail, and unmatched worker turns slot cleanly between turns.
func reconcileConversation(native, worker []observedEvent, latest session.Session, evidence *nativeEvidence) []local.ConversationEvent {
	caps := engine.CapabilitiesOf(latest.Engine)
	used := make([]bool, len(native))
	// covered marks native rows of a turn the worker owns, by event kind.
	// The worker saw the same turn with complete text and call ids, so a native
	// row that did not match one-to-one (a truncated reply, an unnamed tool) is
	// the same event, not another one.
	covered := make([]bool, len(native))
	var activeFrom time.Time
	activeNativeStart := -1
	// A Codex queue worker observes a turn owned by the native writer. It
	// cannot hide later native turns just because its own submission is pending.
	observingQueue := latest.Active != nil && latest.Active.CodexQueue != nil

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

	type matchedTurn struct {
		turnID      string
		turn        int
		nativeStart int
		nativeEnd   int
		events      []local.ConversationEvent
	}
	matchedByStart := make(map[int]*matchedTurn)
	var unmatched []mergedBlock

	seek := 0
	for i := 0; i < len(worker); {
		turnID := worker[i].event.TurnID
		turnNo := worker[i].event.Turn
		start, end := worker[i].event.Time, worker[i].event.Time
		turnEnd := i + 1
		for j := i + 1; j < len(worker); j++ {
			next := worker[j].event
			if next.TurnID != turnID || (turnID == "" && next.Type == engine.TypeUser) {
				break
			}
			if next.Time.After(end) {
				end = next.Time
			}
			turnEnd = j + 1
		}
		limit := end
		if turnID != "" && latest.TurnID == turnID && latest.Updated.After(end) {
			limit = latest.Updated
		}

		// Collect event types owned by this worker turn so covered native rows
		// across the opening prompt and any steered AGY prompt are suppressed.
		owned := make(map[string]bool, turnEnd-i)
		for _, item := range worker[i:turnEnd] {
			// A window gauge from the running CLI is not billing
			// evidence. Keep the native usage deltas for this turn.
			if item.event.Type == engine.TypeUsage && item.event.Kind == engine.ContextSnapshotKind && item.event.Usage == nil {
				continue
			}
			owned[item.event.Type] = true
		}

		nativeStart, nativeTurnEnd, nativeSeek := -1, -1, 0
		queueDeliveryConfirmed := false
		turnEvents := make([]local.ConversationEvent, 0, turnEnd-i)
		var workerAtNative map[int]int
		if caps.NativeFileOrder {
			workerAtNative = make(map[int]int)
		}

		for idx := i; idx < turnEnd; idx++ {
			item := worker[idx]
			e := item.event
			if e.Type == engine.TypeUser && e.ClientMessageID != "" {
				e.MessageID = store.MessageIdentity("client/" + e.ClientMessageID)
			}
			if queueDeliveryConfirmed && e.Type == engine.TypeError && e.Text == engine.CodexQueueUnconfirmed {
				continue
			}
			sources := []string{item.source}
			var link *store.CompletionLink
			id := eventMatch(e, latest.Engine)
			if !e.Imported && !start.IsZero() {
				candidates := byIdentity[id]
				matchedQueueID := false
				isUser := e.Type == engine.TypeUser
				if isUser {
					clientID := e.ClientMessageID
					queued := latest.Engine == "codex" && isCodexQueuedPrompt(worker[idx:turnEnd])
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
						minStart := start
						if caps.NativeFileOrder {
							minStart = start.Add(-promptClockSkew)
						}
						searchFrom := seek
						if nativeTurnEnd >= 0 {
							searchFrom = max(searchFrom, nativeTurnEnd)
						}
						candidates, matchedQueueID = nativePromptCandidates(native, candidates, worker[idx:turnEnd], minStart, limit, searchFrom, latest.Engine, caps, legacyID, evidence)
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
						if isUser {
							minStart := start
							if caps.NativeFileOrder {
								minStart = start.Add(-promptClockSkew)
							}
							searchFrom := seek
							if nativeTurnEnd >= 0 {
								searchFrom = max(searchFrom, nativeTurnEnd)
							}
							if j < searchFrom || at.Before(minStart) || at.After(limit) {
								continue
							}
						} else if nativeTurnEnd >= 0 {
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
					if workerAtNative != nil {
						workerAtNative[j] = len(turnEvents)
					}
					if isUser {
						queueDeliveryConfirmed = queueDeliveryConfirmed || matchedQueueID
						if nativeStart < 0 {
							nativeStart = j
						}
						// Once the prompt is matched, the original file may
						// timestamp its reply after the worker has finished.
						// The next native prompt is the boundary in that file.
						nextEnd := len(native)
						for k := j + 1; k < len(native); k++ {
							if native[k].event.Type == engine.TypeUser && native[k].event.Kind != engine.UserSteer {
								nextEnd = k
								break
							}
						}
						if nextEnd > nativeTurnEnd {
							nativeTurnEnd = nextEnd
						}
						e.Text = nativePromptImages(e.Text, native[j].event.Text)
						for k := j; k < nativeTurnEnd; k++ {
							ne := native[k].event
							covered[k] = owned[ne.Type] && ne.Kind != engine.UserSteer
						}
					}
					nativeSeek = j + 1
					seek = max(seek, nativeSeek)
					break
				}
			}
			turnEvents = append(turnEvents, local.ConversationEvent{Sources: sources, Event: e, NativeLink: link})
		}

		if !observingQueue && turnID != "" && latest.TurnID == turnID &&
			(latest.Status == session.StatusInProgress || latest.Status == session.StatusHeld) {
			activeFrom = start
			if caps.NativeFileOrder {
				activeNativeStart = nativeStart
				if !activeFrom.IsZero() {
					activeFrom = activeFrom.Add(-promptClockSkew)
				}
			}
		}

		if nativeStart >= 0 {
			// Only suppress an actual echo of a worker steer. The opening
			// prompt alone does not own all mid-turn user messages.
			var steers map[string]int
			for _, item := range turnEvents[1:] {
				if item.Event.Type == engine.TypeUser {
					if steers == nil {
						steers = map[string]int{}
					}
					steers[item.Event.Text]++
				}
			}
			// Any native row inside the matched turn slice that was neither
			// directly matched nor covered (for example a native-only usage or
			// notice row) belongs to this turn and stays inside its boundary.
			var merged []local.ConversationEvent
			nextWorker := 0
			for k := nativeStart; k < nativeTurnEnd; k++ {
				// A matched row anchors the worker prefix so native extras can
				// keep their file positions without reordering worker events.
				if anchor, ok := workerAtNative[k]; ok && anchor >= nextWorker {
					merged = append(merged, turnEvents[nextWorker:anchor+1]...)
					nextWorker = anchor + 1
				}
				if used[k] || covered[k] {
					continue
				}
				ne := native[k].event
				if ne.Kind == engine.UserSteer && steers[ne.Text] > 0 {
					steers[ne.Text]--
					continue
				}
				if turnID != "" && ne.TurnID == "" {
					ne.TurnID = turnID
					if turnNo != 0 && ne.Turn == 0 {
						ne.Turn = turnNo
					}
				}
				merged = append(merged, local.ConversationEvent{Sources: []string{native[k].source}, Event: ne})
				used[k] = true
			}
			if caps.NativeFileOrder {
				turnEvents = append(merged, turnEvents[nextWorker:]...)
			} else if len(merged) > 0 {
				turnEvents = mergeTurnExtras(turnEvents, merged)
			}
			matchedByStart[nativeStart] = &matchedTurn{
				turnID:      turnID,
				turn:        turnNo,
				nativeStart: nativeStart,
				nativeEnd:   nativeTurnEnd,
				events:      turnEvents,
			}
		} else {
			unmatched = append(unmatched, mergedBlock{start: start, events: turnEvents})
		}
		i = turnEnd
	}

	// Build native-ordered blocks: matched worker turns occupy their native
	// turn slots, while unmatched native rows remain in exact native file order.
	var blocks []mergedBlock
	var currentNative *mergedBlock
	flushNative := func() {
		if currentNative != nil {
			blocks = append(blocks, *currentNative)
			currentNative = nil
		}
	}
	for k := 0; k < len(native); {
		if mt, ok := matchedByStart[k]; ok {
			flushNative()
			var bStart time.Time
			if len(mt.events) > 0 {
				bStart = mt.events[0].Event.Time
			}
			blocks = append(blocks, mergedBlock{start: bStart, events: mt.events})
			k = mt.nativeEnd
			continue
		}
		item := native[k]
		beforeActive := activeFrom.IsZero() || item.event.Time.Before(activeFrom)
		if activeNativeStart >= 0 {
			beforeActive = k < activeNativeStart
		}
		if !used[k] && !covered[k] && beforeActive {
			e := item.event
			if latest.Engine == "codex" && strings.HasPrefix(e.ClientMessageID, "oneagent-") && len(byClientID[e.ClientMessageID]) == 1 {
				e.MessageID = store.MessageIdentity("client/" + e.ClientMessageID)
			}
			if e.Type == engine.TypeUser && e.Kind != engine.UserSteer && currentNative != nil {
				flushNative()
			}
			if currentNative == nil {
				currentNative = &mergedBlock{start: e.Time}
			}
			currentNative.events = append(currentNative.events, local.ConversationEvent{Sources: []string{item.source}, Event: e})
		}
		k++
	}
	flushNative()

	// Drivers with NativeFileOrder keep native transcript file order
	// authoritative because step-start timestamps can skew against live flushes.
	// Other drivers preserve turn-level chronological order without splitting turns.
	if !caps.NativeFileOrder {
		slices.SortStableFunc(blocks, func(a, b mergedBlock) int {
			return a.start.Compare(b.start)
		})
	}

	// Worker turns without a native anchor use start time to slot between
	// turn blocks, without splitting any existing turn.
	for _, uw := range unmatched {
		pos := len(blocks)
		if !uw.start.IsZero() {
			for idx, b := range blocks {
				if !b.start.IsZero() && uw.start.Before(b.start) {
					pos = idx
					break
				}
			}
		}
		blocks = slices.Insert(blocks, pos, uw)
	}

	out := make([]local.ConversationEvent, 0, len(native)+len(worker))
	for _, b := range blocks {
		out = append(out, b.events...)
	}
	return out
}

// mergeTurnExtras places native-only rows (such as usage or notices) into their
// matched worker turn in timestamp order without moving anything before the
// turn's opening user prompt.
func mergeTurnExtras(workerEvents, extras []local.ConversationEvent) []local.ConversationEvent {
	if len(workerEvents) == 0 {
		return extras
	}
	head := 0
	if workerEvents[0].Event.Type == engine.TypeUser {
		head = 1
	}
	tail := make([]local.ConversationEvent, 0, len(workerEvents)-head+len(extras))
	tail = append(tail, workerEvents[head:]...)
	tail = append(tail, extras...)
	slices.SortStableFunc(tail, func(a, b local.ConversationEvent) int {
		return a.Event.Time.Compare(b.Event.Time)
	})
	out := make([]local.ConversationEvent, 0, len(workerEvents)+len(extras))
	out = append(out, workerEvents[:head]...)
	out = append(out, tail...)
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
func nativePromptCandidates(native []observedEvent, candidates []int, turn []observedEvent, start, limit time.Time, seek int, engineID string, caps engine.Capabilities, queuedID string, evidence *nativeEvidence) ([]int, bool) {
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
		if e.Kind == engine.UserSteer || j < seek || e.Time.Before(start) || e.Time.After(limit) {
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
		// Native image blocks are cached by content. Match the worker's
		// references only in the same order and with corroborating output.
		sameImages := engineID != "agy" && sameImageSources(prompt.Text, nativeText)
		// AGY can omit images from its history. Keep the worker's attachments
		// when the text-only copy is corroborated by the turn output below.
		agyTextCopy := engineID == "agy" && !nativeHasImages && messageMatchText(prompt.Text) == strings.TrimSpace(nativeText)
		// Newer Agy rows save copies of the same images under new paths.
		sameAgyImages := engineID == "agy" && nativeHasImages && evidence != nil && evidence.sameAgyImages != nil && evidence.sameAgyImages(prompt.Text, nativeText)
		if !sameImages && !agyTextCopy && !sameAgyImages {
			return nil, false
		}
	}
	seen := map[string]bool{}
	for _, entry := range turn[1:] {
		// A steer may also appear in the native transcript. It must not
		// end the evidence that links the opening prompt to native.
		if entry.event.Type == engine.TypeUser {
			continue
		}
		// Thinking counts: a CLI that truncates a long reply in its own
		// transcript keeps the reasoning whole, so it still links the prompt to
		// the copy the worker recorded.
		if entry.event.Type == engine.TypeAssistant || entry.event.Type == engine.TypeThinking || entry.event.CallID != "" ||
			(caps.NativeToolCallIDMissing && entry.event.Type == engine.TypeToolUse) {
			if key := eventMatch(entry.event, engineID); key != "" {
				seen[key] = true
			}
			if caps.NativeToolCallIDMissing && entry.event.Type == engine.TypeToolUse {
				if key := unnamedToolMatch(entry.event); key != "" {
					seen[key] = true
				}
			}
		}
	}
	for _, entry := range native[match+1:] {
		if entry.event.Type == engine.TypeUser && entry.event.Kind != engine.UserSteer {
			break
		}
		if seen[eventMatch(entry.event, engineID)] {
			return []int{match}, false
		}
		if caps.NativeToolCallIDMissing && entry.event.Type == engine.TypeToolUse && seen[unnamedToolMatch(entry.event)] {
			return []int{match}, false
		}
	}
	return nil, false
}

// unnamedToolMatch builds a call-ID-independent signature for drivers whose
// native transcripts omit call IDs on tool_use rows.
func unnamedToolMatch(e engine.Event) string {
	if e.Type != engine.TypeToolUse || e.Tool == "" {
		return ""
	}
	detail := e.Summary
	if detail == "" {
		detail = e.Command
	}
	if detail == "" {
		detail = e.Path
	}
	return "unnamed_tool/" + e.Tool + "/" + strings.TrimSpace(detail)
}

func nativePromptImages(worker, native string) string {
	_, images := engine.MessageParts(native)
	if len(images) == 0 {
		return worker
	}
	if messageMatchText(worker) == messageMatchText(native) {
		return native
	}
	text, paths := message.SplitImages(worker)
	if refs := messageImages.FindAllString(native, -1); len(paths) > 0 && len(refs) == len(images) {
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
	_, paths := message.SplitImages(text)
	return messageImages.MatchString(text) || len(paths) > 0
}

func messageMatchText(text string) string {
	text, _ = message.SplitImages(text)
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
		// Drivers whose native history omits call IDs identify the same tool
		// result on both sides by its output text.
		if engine.CapabilitiesOf(engineID).NativeToolCallIDMissing {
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
