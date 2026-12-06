package turnview

import (
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

// TurnView is a folded turn: what a list of turns shows without the blocks.
// A conversation shell renders every turn but the open one from these, so a
// tool result joining its call cannot change the number of rows on screen.
type TurnView struct {
	Key            string      `json:"key"`
	ID             string      `json:"id,omitempty"`
	Index          int         `json:"index"`
	Order          int         `json:"order,omitempty"`
	Status         string      `json:"status"`
	User           string      `json:"user,omitempty"`
	Reply          string      `json:"reply,omitempty"`
	UserFork       *ForkAction `json:"user_fork,omitempty"`
	ReplyFork      *ForkAction `json:"reply_fork,omitempty"`
	UserMessageID  string      `json:"user_message_id,omitempty"`
	ReplyMessageID string      `json:"reply_message_id,omitempty"`
	ReplyNativeID  string      `json:"reply_native_id,omitempty"`
	Notices        []string    `json:"notices,omitempty"`
	Tools          int         `json:"tools,omitempty"`
	Thinking       int         `json:"thinking,omitempty"`
	Started        time.Time   `json:"started_at,omitzero"`
	Finished       time.Time   `json:"finished_at,omitzero"`
	Cost           CostSummary `json:"cost"`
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
		Summary: true, ToolCount: v.Tools, ThinkingCount: v.Thinking,
	}
	if v.User != "" {
		t.Blocks = append(t.Blocks, &Block{Kind: BlockUser, Text: v.User, Fork: v.UserFork, MessageID: v.UserMessageID, Time: v.Started})
	}
	if v.Reply != "" {
		t.Blocks = append(t.Blocks, &Block{Kind: BlockAssistant, Text: v.Reply, NativeID: v.ReplyNativeID, Fork: v.ReplyFork, MessageID: v.ReplyMessageID, Time: v.Finished})
	}
	for _, notice := range v.Notices {
		t.Blocks = append(t.Blocks, &Block{Kind: BlockNotice, Text: notice, Time: v.Finished})
	}
	return t
}

// Summarize folds built turns into their summaries, keeping transcript order.
func Summarize(turns []*Turn) []TurnView {
	out := make([]TurnView, 0, len(turns))
	for _, t := range turns {
		if t == nil {
			continue
		}
		out = append(out, View(t))
	}
	return out
}

// View is one turn's summary.
func View(t *Turn) TurnView {
	v := TurnView{
		Key:      t.Key,
		ID:       t.ID,
		Index:    t.Index,
		Order:    t.Order,
		Status:   viewStatus(t),
		Started:  t.Started,
		Finished: t.Finished,
		Cost:     t.Cost,
	}
	for _, b := range t.Blocks {
		switch b.Kind {
		case BlockUser:
			if v.User == "" {
				v.User = blockText(b)
				v.UserMessageID = b.MessageID
				v.UserFork = b.Fork
			}
		case BlockAssistant:
			v.ReplyFork = nil
			v.ReplyNativeID, v.ReplyMessageID = "", ""
			if text := blockText(b); strings.TrimSpace(text) != "" {
				// The preview is the start of the final reply, so it stays
				// still while the reply streams.
				v.Reply = preview(text)
				if !b.Streaming {
					v.ReplyFork = b.Fork
					v.ReplyNativeID, v.ReplyMessageID = b.NativeID, b.MessageID
				}
			}
		case BlockThinking:
			v.Thinking++
		case BlockTool:
			v.Tools++
		case BlockNotice, BlockCompact, BlockWatch, BlockWriterWait, BlockError:
			if notice := noticeText(b); notice != "" {
				v.Notices = append(v.Notices, notice)
			}
		}
	}
	return v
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
	case BlockWatch:
		if b.Watch == nil {
			return ""
		}
		text := "watch: " + b.Watch.Status
		if b.Watch.Error != "" {
			text += ": " + b.Watch.Error
		}
		return text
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
func preview(text string) string {
	text = strings.TrimSpace(text)
	const limit = 200
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}
