package turnview

import (
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

// Steer keeps additional user messages in a folded turn. The last reply
// may precede a newly delivered prompt while the turn is still running.
type Steer struct {
	Watch       *Watch                `json:"watch,omitempty"`
	Text        string                `json:"text"`
	Parts       []engine.MessagePart  `json:"parts,omitempty"`
	MessageID   string                `json:"message_id,omitempty"`
	Time        time.Time             `json:"ts"`
	UserDisplay *engine.PromptDisplay `json:"user_display,omitempty"`
	AfterReply  bool                  `json:"after_reply,omitempty"`
}

// TurnView is a folded turn: what a list of turns shows without the blocks.
// A conversation shell renders every turn but the open one from these, so a
// tool result joining its call cannot change the number of rows on screen.
type TurnView struct {
	UserDisplay *engine.PromptDisplay `json:"user_display,omitempty"`

	Scheduled       *ScheduledTask       `json:"scheduled,omitempty"`
	Key             string               `json:"key"`
	ID              string               `json:"id,omitempty"`
	Index           int                  `json:"index"`
	Order           int                  `json:"order,omitempty"`
	Status          string               `json:"status"`
	User            string               `json:"user,omitempty"`
	UserParts       []engine.MessagePart `json:"user_parts,omitempty"`
	Steers          []Steer              `json:"steers,omitempty"`
	HasIntermediate bool                 `json:"has_intermediate,omitempty"`
	ReplyTruncated  bool                 `json:"reply_truncated,omitempty"`
	Reply           string               `json:"reply,omitempty"`
	ReplyParts      []engine.MessagePart `json:"reply_parts,omitempty"`
	Images          []engine.MessagePart `json:"images,omitempty"`
	UserFork        *ForkAction          `json:"user_fork,omitempty"`
	ReplyFork       *ForkAction          `json:"reply_fork,omitempty"`
	UserMessageID   string               `json:"user_message_id,omitempty"`
	ReplyMessageID  string               `json:"reply_message_id,omitempty"`
	ReplyNativeID   string               `json:"reply_native_id,omitempty"`
	Notices         []string             `json:"notices,omitempty"`
	Tools           int                  `json:"tools,omitempty"`
	Thinking        int                  `json:"thinking,omitempty"`
	Started         time.Time            `json:"started_at,omitzero"`
	Finished        time.Time            `json:"finished_at,omitzero"`
	Cost            CostSummary          `json:"cost"`
}

// SessionView is one session's folded turns and the state its row shows. The
// key is the one clients address the session by; LiveTurnID is the turn a
// delta would extend, empty when the session is not working.
type SessionView struct {
	Key        string     `json:"key"`
	Status     string     `json:"status,omitempty"`
	LiveTurnID string     `json:"live_turn_id,omitempty"`
	Turns      []TurnView `json:"turns"`
}

// SummaryTurn builds the row a list shows for one folded turn. The blocks are
// the prompt, the reply preview and the notices; the work itself stays on the
// server until a reader opens the row, which keeps a long conversation cheap to
// show. The counts are what the folded row says it holds.
func SummaryTurn(v TurnView) *Turn {
	t := &Turn{
		ID: v.ID, Key: v.Key, Index: v.Index, Order: v.Order, Status: v.Status,
		Started: v.Started, Finished: v.Finished, Cost: v.Cost,
		Scheduled: v.Scheduled, Summary: true, ToolCount: v.Tools, ThinkingCount: v.Thinking,
	}
	if v.User != "" || len(v.UserParts) > 0 {
		t.Blocks = append(t.Blocks, &Block{Kind: BlockUser, Text: v.User, Parts: v.UserParts, Fork: v.UserFork, MessageID: v.UserMessageID, Time: v.Started})
	}
	appendSteers := func(after bool) {
		for _, s := range v.Steers {
			if s.AfterReply == after {
				if s.Watch != nil {
					t.Blocks = append(t.Blocks, &Block{Kind: BlockWatch, Watch: s.Watch, Time: s.Time})
					continue
				}
				t.Blocks = append(t.Blocks, &Block{Kind: BlockUser, Text: s.Text, Parts: s.Parts, MessageID: s.MessageID, Time: s.Time})
			}
		}
	}
	appendSteers(false)
	if len(v.Images) > 0 {
		t.Blocks = append(t.Blocks, &Block{Kind: BlockAssistant, Parts: v.Images, Time: v.Finished})
	}
	if v.Reply != "" || len(v.ReplyParts) > 0 {
		t.Blocks = append(t.Blocks, &Block{Kind: BlockAssistant, Text: v.Reply, Parts: v.ReplyParts, NativeID: v.ReplyNativeID, Fork: v.ReplyFork, MessageID: v.ReplyMessageID, Time: v.Finished})
	}
	appendSteers(true)
	for _, notice := range v.Notices {
		t.Blocks = append(t.Blocks, &Block{Kind: BlockNotice, Text: notice, Time: v.Finished})
	}
	return t
}

// Summarize folds built turns into their summaries, keeping transcript order.
func Summarize(turns []*Turn) []TurnView {
	return SummarizePage(turns, false, 0)
}

// SummarizeWithLatestReply keeps the first page's newest reply complete,
// including when a newer turn is still waiting for its first reply.
func SummarizeWithLatestReply(turns []*Turn) []TurnView {
	return SummarizePage(turns, true, 0)
}

// SummarizePage spends replyBytes on whole final answers, newest first.
// The first page always keeps its latest answer, even with a zero budget.
// Tool logs and intermediate replies stay folded in either case.
func SummarizePage(turns []*Turn, keepLatest bool, replyBytes int) []TurnView {
	out := make([]TurnView, 0, len(turns))
	for _, t := range turns {
		if t != nil {
			out = append(out, view(t))
		}
	}
	for i := len(out) - 1; i >= 0; i-- {
		row := &out[i]
		if row.Reply == "" && len(row.ReplyParts) == 0 {
			continue
		}
		if keepLatest {
			keepLatest = false
			continue
		}
		size := len(row.Reply)
		for _, part := range row.ReplyParts {
			size += len(part.Text)
		}
		if size <= replyBytes {
			replyBytes -= size
		} else {
			row.previewReply()
		}
	}
	return out
}

// View is one turn's summary.
func View(t *Turn) TurnView {
	row := view(t)
	row.previewReply()
	return row
}

func (v *TurnView) previewReply() {
	if v.Reply == "" {
		return
	}
	text := strings.TrimSpace(v.Reply)
	v.Reply = preview(text)
	v.ReplyTruncated = v.Reply != text
	v.ReplyParts = previewParts(v.ReplyParts)
}

func view(t *Turn) TurnView {
	v := TurnView{
		Scheduled: t.Scheduled,
		Key:       t.Key,
		ID:        t.ID,
		Index:     t.Index,
		Order:     t.Order,
		Status:    viewStatus(t),
		Started:   t.Started,
		Finished:  t.Finished,
		Cost:      t.Cost,
	}
	var reply *Block
	beforeReply := 0
	for _, b := range t.Blocks {
		switch b.Kind {
		case BlockUser:
			if v.User == "" && len(v.UserParts) == 0 && len(v.Steers) == 0 {
				v.User, v.UserParts = blockText(b), b.Parts
				v.UserMessageID = b.MessageID
				v.UserFork = b.Fork
			} else {
				v.Steers = append(v.Steers, Steer{Text: blockText(b), Parts: b.Parts, MessageID: b.MessageID, Time: b.Time})
			}
		case BlockAssistant:
			beforeReply = len(v.Steers)
			if reply != nil && ImageOnly(reply) {
				v.Images = append(v.Images, reply.Parts...)
			} else if reply != nil {
				v.HasIntermediate = true
			}
			reply = b
			v.ReplyFork = nil
			v.ReplyNativeID, v.ReplyMessageID = "", ""
			if text := blockText(b); strings.TrimSpace(text) != "" {
				// The preview is the start of the final reply, so it stays
				// still while the reply streams.
				v.Reply, v.ReplyParts = text, b.Parts
				if !b.Streaming {
					v.ReplyFork = b.Fork
					v.ReplyNativeID, v.ReplyMessageID = b.NativeID, b.MessageID
				}
			} else if ImageOnly(b) {
				v.Reply = ""
				v.ReplyParts = b.Parts
			}
		case BlockThinking:
			v.Thinking++
		case BlockTool:
			v.Tools++
		case BlockWatch:
			if b.Watch != nil {
				v.Steers = append(v.Steers, Steer{Watch: b.Watch, Time: b.Time})
			}
		case BlockNotice, BlockCompact, BlockWriterWait, BlockError:
			if notice := noticeText(b); notice != "" {
				v.Notices = append(v.Notices, notice)
			}
		}
	}
	if reply != nil {
		for i := beforeReply; i < len(v.Steers); i++ {
			v.Steers[i].AfterReply = true
		}
	}
	return v
}

// ImageOnly identifies an assistant block that should stay visible when the
// surrounding tool steps and intermediate text are folded.
func ImageOnly(b *Block) bool {
	hasImage := false
	for _, part := range b.Parts {
		if part.Type == "image" {
			hasImage = true
		} else if strings.TrimSpace(part.Text) != "" {
			return false
		}
	}
	return hasImage
}

// previewParts keeps every attachment and caps the amount of text in the
// folded row. Cutting raw Markdown could cut off the image destination.
func previewParts(parts []engine.MessagePart) []engine.MessagePart {
	remaining := previewLimit
	preview := make([]engine.MessagePart, 0, len(parts))
	for _, part := range parts {
		if part.Type != "image" {
			if remaining == 0 {
				continue
			}
			runes := []rune(part.Text)
			if len(runes) > remaining {
				part.Text = string(runes[:remaining]) + "…"
			}
			remaining -= min(remaining, len(runes))
		}
		preview = append(preview, part)
	}
	return preview
}

// SessionOf summarizes a session's turns for a shell. A live turn the caller
// does not name is the last turn still running.
func SessionOf(key, status, liveTurnID string, turns []*Turn) SessionView {
	v := SessionView{Key: key, Status: status, LiveTurnID: liveTurnID, Turns: Summarize(turns)}
	if v.LiveTurnID == "" && len(v.Turns) > 0 {
		last := v.Turns[len(v.Turns)-1]
		if last.Status == "running" {
			v.LiveTurnID = last.ID
		}
	}
	return v
}

// CountTurns reports how many turns a transcript window holds. Paging uses it
// to keep a page from covering only one long turn, which adds no row for the
// reader to scroll into.
func CountTurns(events []engine.Event) int {
	n := 0
	last := ""
	for _, e := range events {
		if key := Key(e); n == 0 || key != last {
			n++
			last = key
		}
	}
	return n
}

// viewStatus agrees with Build: an explicit failure is kept, and anything
// else is read from the blocks so a live turn that was folded incrementally
// is classified the same way as a rebuilt one.
func viewStatus(t *Turn) string {
	if t.Status == "failed" || t.Status == "incomplete" {
		return t.Status
	}
	return Status(t)
}

func blockText(b *Block) string {
	if strings.TrimSpace(b.Text) != "" {
		return b.Text
	}
	var parts []string
	for _, part := range b.Parts {
		if strings.TrimSpace(part.Text) != "" {
			parts = append(parts, part.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func noticeText(b *Block) string {
	switch b.Kind {
	case BlockError:
		if b.Error != "" {
			return "error: " + b.Error
		}
		return "error: " + b.Text
	case BlockCompact:
		return "compact: " + b.Text
	case BlockWriterWait:
		return "writer_wait"
	default:
		return strings.TrimSpace(b.Text)
	}
}

// preview is the start of a reply, short enough for a folded row. It is cut
// on a rune boundary so a multibyte character is never split.
const previewLimit = 200

func preview(text string) string {
	text = strings.TrimSpace(text)
	runes := []rune(text)
	if len(runes) <= previewLimit {
		return text
	}
	return string(runes[:previewLimit]) + "…"
}
