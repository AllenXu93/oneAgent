package turnview

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/pricing"
)

// Build folds a transcript into turns. Events are expected in transcript
// order; turns are kept in the order they first appear.
func Build(events []engine.Event, fallbackModel, fallbackEffort string) []*Turn {
	turns := map[string]*Turn{}
	turnEvents := map[string][]engine.Event{}
	var order []string

	for _, e := range events {
		// Every stored event carries its turn; Canonicalize assigned one to
		// transcripts whose CLI recorded none. A legacy row without either
		// still groups under Turn 0 instead of being guessed at here.
		key := Key(e)
		t, ok := turns[key]
		if !ok {
			t = &Turn{
				ID:     e.TurnID,
				Key:    key,
				Index:  cmp.Or(e.TurnOrder, len(order)+1),
				Order:  e.TurnOrder,
				Status: "done",
			}
			turns[key] = t
			order = append(order, key)
		}
		if t.Order == 0 && e.TurnOrder > 0 {
			t.Order, t.Index = e.TurnOrder, e.TurnOrder
		}
		turnEvents[key] = append(turnEvents[key], e)
		if t.Started.IsZero() {
			t.Started = e.TurnStarted
			if t.Started.IsZero() {
				t.Started = e.Time
			}
		}
		t.Finished = e.Time
		if !Apply(t, e) && engine.NormalizeType(e.Type) == engine.TypeToolResult {
			// A result whose call is not in this turn still belongs to the
			// transcript: show it as a card of its own rather than lose the
			// output. A live frame refuses it instead, so the window can
			// rebuild where the call actually is.
			t.Blocks = append(t.Blocks, resultOnly(e))
		}
	}

	out := make([]*Turn, 0, len(order))
	for _, key := range order {
		t := turns[key]
		t.Cost = Sum(turnEvents[key], fallbackModel)
		if t.Model == "" {
			t.Model = firstModel(turnEvents[key], fallbackModel)
		}
		if t.Effort == "" {
			t.Effort = fallbackEffort
		}
		if t.Status != "failed" && t.Status != "incomplete" {
			t.Status = Status(t)
		}
		out = append(out, t)
	}
	slices.SortStableFunc(out, func(a, b *Turn) int { return engine.CompareTranscriptPosition(a.Order, b.Order) })
	return out
}

// Apply places one event in a turn, following the same rules for a whole
// transcript and for a live frame. It reports false when the turn cannot hold
// the event.
func Apply(t *Turn, e engine.Event) bool {
	if t == nil {
		return false
	}
	switch engine.NormalizeType(e.Type) {
	case engine.TypeUser:
		e.Text = engine.StripTaskContext(e.Text)
		if strings.TrimSpace(e.Text) == "" && len(e.Parts) == 0 {
			return true
		}
		if watch, ok := WatchNotice(e.Text); ok {
			// A watch notification is a message the daemon wrote, not one
			// the user sent: show the outcome rather than its fixed text.
			t.Blocks = append(t.Blocks, &Block{
				Kind: BlockWatch, Time: e.Time, Text: e.Text, Watch: watch,
			})
			return true
		}
		t.Blocks = append(t.Blocks, &Block{
			Kind: BlockUser, Time: e.Time, Text: e.Text,
			Parts: e.Parts, NativeID: e.NativeMessageID, MessageID: e.MessageID,
		})
		return true

	case engine.TypeAssistant:
		if e.Kind == engine.AssistantUpdate || e.Kind == engine.AssistantNoUpdate {
			if t.Scheduled == nil {
				t.Scheduled = &ScheduledTask{Name: e.Summary}
			}
			t.Scheduled.Quiet = e.Kind == engine.AssistantNoUpdate
		}
		if e.StreamID != "" {
			if b := streamBlock(t, BlockAssistant, e.StreamID); b != nil {
				b.Text, b.Streaming, b.Time, b.Parts = e.Text, false, e.Time, e.Parts
				b.StreamID, b.MessageID = e.StreamID, e.MessageID
				if e.NativeMessageID != "" {
					b.NativeID = e.NativeMessageID
				}
				return true
			}
		}
		if strings.TrimSpace(e.Text) == "" && len(e.Parts) == 0 {
			return true
		}
		t.Blocks = append(t.Blocks, &Block{
			Kind: BlockAssistant, Time: e.Time, Text: e.Text,
			Parts: e.Parts, NativeID: e.NativeMessageID, MessageID: e.MessageID, StreamID: e.StreamID,
		})
		return true

	case engine.TypeThinking:
		if b := streamBlock(t, BlockThinking, e.StreamID); b != nil {
			b.Text, b.Streaming, b.Time = e.Text, false, e.Time
			b.StreamID = e.StreamID
			return true
		}
		if strings.TrimSpace(e.Text) == "" {
			return true
		}
		t.Blocks = append(t.Blocks, &Block{
			Kind: BlockThinking, Time: e.Time, Text: e.Text, StreamID: e.StreamID,
		})
		return true

	case engine.TypeAssistantDelta, engine.TypeThinkingDelta:
		return ApplyDelta(t, e)

	case engine.TypeToolUse:
		t.Blocks = append(t.Blocks, &Block{
			Kind: BlockTool, Time: e.Time, Tool: tool(e), NativeID: e.NativeMessageID,
		})
		return true

	case engine.TypeToolResult:
		b := toolBlock(t, e.CallID)
		if b == nil {
			return false
		}
		applyResult(b.Tool, e)
		b.Time = e.Time
		if e.NativeMessageID != "" {
			// The result is a later native message than the call, and a
			// branch taken after it keeps the result too.
			b.NativeID = e.NativeMessageID
		}
		return true

	case engine.TypeNotice:
		if e.Kind == engine.NoticeScheduledTask {
			t.Scheduled = &ScheduledTask{Name: e.Summary, Prompt: e.Text}
			return true
		}
		if e.Kind == engine.NoticeAttachedFile && len(t.Blocks) > 0 && e.Text != "" {
			if b := t.Blocks[len(t.Blocks)-1]; b.Kind == BlockUser {
				if !slices.Contains(b.Files, e.Text) {
					b.Files = append(b.Files, e.Text)
				}
				return true
			}
		}
		if strings.TrimSpace(e.Text) == "" {
			return true
		}
		if before, after, ok := CompactNotice(e); ok {
			t.Blocks = append(t.Blocks, &Block{
				Kind: BlockCompact, Time: e.Time, Text: e.Text,
				TokensBefore: before, TokensAfter: after,
			})
			return true
		}
		kind := BlockNotice
		if e.Kind == engine.NoticeWriterBusy {
			kind = BlockWriterWait
		}
		t.Blocks = append(t.Blocks, &Block{Kind: kind, Time: e.Time, Text: e.Text})
		return true

	case engine.TypeError:
		// A refused start is a turn that never ran, not a broken session or a
		// failed reply; the caller could send it again once the writer is free.
		// New events carry the kind; older transcripts only have the text.
		kind := e.ErrorKind
		if kind == "" {
			kind = engine.ErrorKindOfText(e.Text)
		}
		if kind == engine.ErrorKindBusy {
			t.Status = "incomplete"
		} else {
			t.Status = "failed"
		}
		if strings.TrimSpace(e.Text) == "" {
			return true
		}
		t.Blocks = append(t.Blocks, &Block{
			Kind: BlockError, Time: e.Time, Text: e.Text, Error: e.Text, ErrorKind: kind,
		})
		return true
	}
	return false
}

// ApplyDelta extends the stream's block in one turn without rebuilding the
// conversation. It reports false when the turn cannot take the delta in place
// — a different turn, or a delta that cannot say where it belongs.
func ApplyDelta(t *Turn, e engine.Event) bool {
	kind := ""
	switch engine.NormalizeType(e.Type) {
	case engine.TypeAssistantDelta:
		kind = BlockAssistant
	case engine.TypeThinkingDelta:
		kind = BlockThinking
	}
	if kind == "" || e.StreamID == "" || t == nil {
		return false
	}
	if e.TurnID != "" && t.ID != "" && e.TurnID != t.ID {
		return false
	}
	block := streamBlock(t, kind, e.StreamID)
	if block == nil {
		block = &Block{Kind: kind, Time: e.Time, Streaming: true, StreamID: e.StreamID}
		t.Blocks = append(t.Blocks, block)
	}
	if e.DeltaSnapshot {
		block.Text = e.Text
	} else {
		block.Text += e.Text
	}
	block.Streaming = true
	block.Time = e.Time
	if e.Time.After(t.Finished) {
		t.Finished = e.Time
	}
	return true
}

// MergeWindowEvent folds one window event into events. A delta accumulates on
// the draft it extends; a finished assistant or thinking message replaces its
// draft, and a late delta for an already finished stream is dropped.
func MergeWindowEvent(events []engine.Event, event engine.Event) []engine.Event {
	kind := engine.NormalizeType(event.Type)
	delta := kind == engine.TypeAssistantDelta || kind == engine.TypeThinkingDelta
	if event.StreamID == "" || (!delta && kind != engine.TypeAssistant && kind != engine.TypeThinking) {
		return append(events, event)
	}
	for i := len(events) - 1; i >= 0; i-- {
		previous := events[i]
		if previous.StreamID != event.StreamID {
			continue
		}
		if isDelta(previous) {
			if delta && !event.DeltaSnapshot {
				event.Text = previous.Text + event.Text
			}
			events[i] = event
			return events
		}
		if delta {
			return events
		}
		break
	}
	return append(events, event)
}

// Find returns the turn key names. It accepts the summary's Key, the turn's
// own ID, or the same ID with the prefix, so a client can hand back whichever
// one it kept.
func Find(turns []*Turn, key string) *Turn {
	for _, turn := range turns {
		if turn.Key == key || turn.ID == key || turn.ID != "" && "id:"+turn.ID == key {
			return turn
		}
	}
	return nil
}

// Key groups events of one turn. TurnID is preferred; older transcripts have
// only Turn, and a session-level event with neither gets a turn of its own.
// The window uses the same key to match a turn's whole-session price.
func Key(e engine.Event) string {
	if e.TurnID != "" {
		return "id:" + e.TurnID
	}
	return fmt.Sprintf("n:%d", e.Turn)
}

// Status says what the turn is doing: a pending tool or a user message
// without a reply is still running; an explicit error made it failed.
func Status(t *Turn) string {
	for _, b := range t.Blocks {
		if b.Kind == BlockTool && b.Tool != nil && b.Tool.Status == "pending" {
			return "running"
		}
	}
	if n := len(t.Blocks); n > 0 && t.Blocks[n-1].Kind == BlockUser {
		return "running"
	}
	if len(t.Blocks) == 0 {
		return "running"
	}
	return "done"
}

func isDelta(e engine.Event) bool {
	switch engine.NormalizeType(e.Type) {
	case engine.TypeAssistantDelta, engine.TypeThinkingDelta:
		return true
	}
	return false
}

// streamBlock finds the last block of a kind for a stream, so a delta extends
// the block its stream already opened.
func streamBlock(t *Turn, kind, streamID string) *Block {
	if streamID == "" {
		return nil
	}
	for i := len(t.Blocks) - 1; i >= 0; i-- {
		if b := t.Blocks[i]; b.Kind == kind && b.StreamID == streamID {
			return b
		}
	}
	return nil
}

// toolBlock finds the call a result belongs to, the last one when a transcript
// repeats its call id.
func toolBlock(t *Turn, callID string) *Block {
	if callID == "" {
		return nil
	}
	for i := len(t.Blocks) - 1; i >= 0; i-- {
		b := t.Blocks[i]
		if b.Kind == BlockTool && b.Tool != nil && b.Tool.CallID == callID {
			return b
		}
	}
	return nil
}

// tool builds a tool card from a canonical tool_use event. The Kind, Summary
// and argument fields were fixed when the event was stored, so this does not
// translate any CLI's names.
func tool(e engine.Event) *Tool {
	t := &Tool{
		CallID:  e.CallID,
		Name:    e.Tool,
		Kind:    e.Kind,
		Summary: e.Summary,
		Command: e.Command,
		Path:    e.Path,
		Pattern: e.Pattern,
		OldText: e.OldText,
		NewText: e.NewText,
		Input:   Pretty(e.Input),
		Status:  "pending",
	}
	if t.Name == "" {
		t.Name = "tool"
	}
	if t.Kind == "" {
		t.Kind = ToolOther
	}
	if t.Summary == "" {
		t.Summary = t.Name
	}
	return t
}

// resultOnly builds the card for a result with no call in this turn.
func resultOnly(e engine.Event) *Block {
	t := &Tool{CallID: e.CallID, Name: e.Tool, Kind: ToolOther, Status: "ok"}
	if t.Name == "" {
		t.Name = "tool"
	}
	applyResult(t, e)
	return &Block{Kind: BlockTool, Time: e.Time, Tool: t}
}

func applyResult(t *Tool, e engine.Event) {
	t.Output = e.Output
	t.OutputParts = e.Parts
	t.OutputBytes = e.OutputBytes
	if t.OutputBytes == 0 {
		t.OutputBytes = len(e.Output)
	}
	t.IsError = e.IsError
	if e.IsError {
		t.Status = "failed"
	} else {
		t.Status = "ok"
	}
	if e.Tool != "" && t.Name == "" {
		t.Name = e.Tool
	}
}

// Pretty indents a tool's input for the details panel.
func Pretty(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return string(raw)
	}
	return string(b)
}

func firstModel(events []engine.Event, fallback string) string {
	for _, e := range events {
		if e.Usage != nil && e.Usage.Model != "" {
			return e.Usage.Model
		}
	}
	return fallback
}

// watchHeader starts every message `oneagent watch` delivers.
const watchHeader = "[oneAgent session notification]"

// WatchNotice reads a session notification. The daemon writes one fixed text
// for every watch, so a message that does not carry it is an ordinary prompt
// that happens to be quoted, not a notification.
func WatchNotice(text string) (*Watch, bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(text), watchHeader)
	if !found {
		return nil, false
	}
	w := &Watch{}
	lines := strings.Split(strings.TrimSpace(rest), "\n")
fields:
	for i, line := range lines {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch key {
		case "session":
			w.Session = value
		case "turn":
			w.Turn = value
		case "status":
			w.Status = value
		case "error":
			// The error is the rest of the message; it may span lines, and a
			// line inside it is not another field.
			w.Error = strings.TrimSpace(strings.Join(append([]string{value}, lines[i+1:]...), "\n"))
			break fields
		}
	}
	if w.Session == "" {
		return nil, false
	}
	return w, true
}

// CompactNotice reads a compaction notice and the context sizes it reported.
// Every driver writes the counts as "compacted: before → after tokens" (pi
// marks its estimate with ~), and codex only says "context compacted". A
// transcript written before notices carried a kind is recognized by its text.
func CompactNotice(e engine.Event) (before, after int64, ok bool) {
	if e.Kind != "" && e.Kind != engine.NoticeCompact {
		return 0, 0, false
	}
	before, after = compactCounts(e.Text)
	return before, after, e.Kind == engine.NoticeCompact || before > 0 || e.Text == "context compacted"
}

func compactCounts(text string) (int64, int64) {
	rest, found := strings.CutPrefix(text, "compacted: ")
	if !found {
		return 0, 0
	}
	beforeText, rest, found := strings.Cut(rest, " → ")
	if !found {
		return 0, 0
	}
	afterText, found := strings.CutSuffix(rest, " tokens")
	if !found {
		return 0, 0
	}
	before, err := strconv.ParseInt(beforeText, 10, 64)
	if err != nil {
		return 0, 0
	}
	after, err := strconv.ParseInt(strings.TrimPrefix(afterText, "~"), 10, 64)
	if err != nil {
		return 0, 0
	}
	return before, after
}

// Sum prices a transcript's usage events, falling back to fallbackModel when an
// event's usage names no model. A nonempty UsageID counts once: the same API
// call may appear in more than one transcript after a resume or fork.
func Sum(events []engine.Event, fallbackModel string) CostSummary {
	var sum CostSummary
	seen := map[string]bool{}
	byModel := map[string]*ModelUsage{}
	unpriced := map[string]bool{}

	for _, e := range events {
		if e.Usage == nil {
			continue
		}
		if e.UsageID != "" {
			if seen[e.UsageID] {
				continue
			}
			seen[e.UsageID] = true
		}
		u := *e.Usage
		name := strings.TrimSpace(u.Model)
		if name == "" {
			name = strings.TrimSpace(fallbackModel)
		}
		if name == "" {
			name = "unknown"
		}

		sum.Input += u.Input
		sum.Output += u.Output
		sum.CacheRead += u.CacheRead
		sum.CacheWrite += u.CacheWrite

		m := byModel[name]
		if m == nil {
			m = &ModelUsage{Model: name}
			byModel[name] = m
		}
		m.Input += u.Input
		m.Output += u.Output
		m.CacheRead += u.CacheRead
		m.CacheWrite += u.CacheWrite

		usd, ok := pricing.CostAt(engine.TokenUsage{
			Model:      name,
			Input:      u.Input,
			Output:     u.Output,
			CacheRead:  u.CacheRead,
			CacheWrite: u.CacheWrite,
		}, e.Time)
		if !ok {
			m.Unpriced = true
			unpriced[name] = true
			continue
		}
		m.CostUSD += usd
		sum.CostUSD += usd
	}

	for name := range unpriced {
		sum.Unpriced = append(sum.Unpriced, name)
	}
	slices.Sort(sum.Unpriced)

	sum.ByModel = make([]ModelUsage, 0, len(byModel))
	for _, m := range byModel {
		sum.ByModel = append(sum.ByModel, *m)
	}
	slices.SortFunc(sum.ByModel, func(a, b ModelUsage) int {
		if c := cmp.Compare(b.CostUSD, a.CostUSD); c != 0 {
			return c
		}
		return cmp.Compare(a.Model, b.Model)
	})
	return sum
}
