package present

import (
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
)

// Summaries merges ordered rows with the live window by turn identity.
// Opened details are only a source of message text for legacy summaries.
func Summaries(d *model.Detail, rows []turnview.TurnView, loaded map[string]*model.Turn) {
	if d == nil {
		return
	}
	full := make(map[string]*model.Turn, len(d.Turns))
	byID := make(map[string]*model.Turn, len(d.Turns))
	for _, t := range d.Turns {
		if t == nil {
			continue
		}
		if t.Key != "" {
			full[t.Key] = t
		}
		if t.ID != "" {
			byID[t.ID] = t
		}
	}
	loadedByID := make(map[string]*model.Turn, len(loaded))
	for _, t := range loaded {
		if t != nil && t.ID != "" {
			loadedByID[t.ID] = t
		}
	}
	seen := make(map[string]bool, len(rows))
	seenIDs := make(map[string]bool, len(rows))
	turns := make([]*model.Turn, 0, len(rows)+len(d.Turns))
	starts := make(map[*model.Turn]time.Time, len(rows))
	for _, row := range rows {
		if row.Key == "" || seen[row.Key] {
			continue
		}
		// Two different keys naming the same turn would put it on screen
		// twice, so a row is matched by its ID when the keys disagree.
		if row.ID != "" && seenIDs[row.ID] {
			continue
		}
		seen[row.Key] = true
		if row.ID != "" {
			seenIDs[row.ID] = true
		}
		t := full[row.Key]
		if t == nil && row.ID != "" {
			t = byID[row.ID]
		}
		if len(row.Blocks) == 0 {
			if detail := loaded[row.Key]; detail != nil {
				t = detail
			} else if detail := loadedByID[row.ID]; detail != nil {
				t = detail
			}
		}
		if len(row.Blocks) > 0 {
			t = orderedTurn(row, t)
		} else if t == nil {
			t = turnview.SummaryTurn(row)
		} else if row.User != "" && !slices.ContainsFunc(t.Blocks, func(b *model.Block) bool {
			return b.Kind == model.BlockUser && (row.UserMessageID == "" || row.UserMessageID == b.MessageID)
		}) {
			summary := turnview.SummaryTurn(row)
			// The window can still hold the full final reply with its
			// images even when the prompt starts above the window.
			hasFinalReply := row.ReplyMessageID != "" && slices.ContainsFunc(t.Blocks, func(b *model.Block) bool {
				return b.Kind == model.BlockAssistant && !b.Streaming && b.MessageID == row.ReplyMessageID
			})
			if !hasFinalReply && !t.Finished.After(row.Finished) {
				t = summary
			} else {
				// The latest frame extended a turn whose prompt lives above
				// the event window. Keep its prompt and the new live blocks.
				live := *t
				prefix := []*model.Block{summary.Blocks[0]}
				// The tail may start after one or more intervening prompts.
				// Stop at the first overlap, preserving each message ID once.
				for _, b := range summary.Blocks[1:] {
					if b.Kind != model.BlockUser {
						continue
					}
					if b.MessageID == "" || slices.ContainsFunc(t.Blocks, func(live *model.Block) bool {
						return live.MessageID == b.MessageID
					}) {
						break
					}
					prefix = append(prefix, b)
				}
				live.Blocks = append(prefix, t.Blocks...)
				t = &live
			}
		}
		// A trailing window can begin after the scheduled instructions.
		if row.Scheduled != nil && (t.Scheduled == nil || t.Scheduled.Prompt == "" && row.Scheduled.Prompt != "") {
			schedule := *row.Scheduled
			if t.Scheduled != nil {
				schedule.Quiet = t.Scheduled.Quiet
			}
			t.Scheduled = &schedule
		}
		turns = append(turns, t)
		if !row.Started.IsZero() {
			// A clipped tail can only report the start of the fragment.
			starts[t] = row.Started
		}
	}
	for i, t := range d.Turns {
		if t == nil {
			continue
		}
		if t.Key != "" && seen[t.Key] {
			continue
		}
		if t.ID != "" && seenIDs[t.ID] {
			continue
		}
		if i == 0 && coveredTailFragment(t, rows) {
			continue
		}
		if t.Key != "" {
			seen[t.Key] = true
		}
		if t.ID != "" {
			seenIDs[t.ID] = true
		}
		turns = append(turns, t)
	}
	start := func(t *model.Turn) time.Time {
		if at, ok := starts[t]; ok {
			return at
		}
		return t.Started
	}
	if slices.ContainsFunc(turns, func(turn *model.Turn) bool { return turn.Order > 0 }) {
		slices.SortStableFunc(turns, func(a, b *model.Turn) int { return engine.CompareTranscriptPosition(a.Order, b.Order) })
	} else {
		slices.SortStableFunc(turns, func(a, b *model.Turn) int { return start(a).Compare(start(b)) })
	}
	d.Turns = turns
}

// A live window can start inside a long turn. Join at the first shared
// message ID so streaming a new reply does not remove the earlier prompts.
func orderedTurn(row turnview.TurnView, live *model.Turn) *model.Turn {
	if live == nil || !live.Finished.After(row.Finished) && !slices.ContainsFunc(live.Blocks, func(b *model.Block) bool { return b.Streaming }) {
		t := turnview.SummaryTurn(row)
		t.Summary = t.ToolCount > 0 || t.ThinkingCount > 0
		return t
	}
	ids := make(map[string]bool, len(live.Blocks))
	for _, b := range live.Blocks {
		if b.MessageID != "" {
			ids[b.MessageID] = true
		}
	}
	cut := slices.IndexFunc(row.Blocks, func(b *model.Block) bool { return ids[b.MessageID] })
	if cut < 0 {
		if len(live.Blocks) == 0 || !live.Blocks[0].Time.After(row.Finished) {
			return live
		}
		cut = len(row.Blocks)
	}
	if cut == 0 {
		return live
	}
	merged := *live
	prefix := turnview.SummaryTurn(row).Blocks[:cut:cut]
	merged.Summary = slices.ContainsFunc(prefix, func(b *model.Block) bool { return b.Steps != nil })
	merged.Blocks = append(prefix, live.Blocks...)
	return &merged
}

// An older transcript may have no native turn ID. If the event window starts
// inside such a turn, its synthetic key differs from the summary's. The same
// reply ID and time range identify a fragment already represented by that row.
func coveredTailFragment(t *model.Turn, rows []turnview.TurnView) bool {
	if !strings.HasPrefix(t.ID, "history_") || t.Started.IsZero() ||
		slices.ContainsFunc(t.Blocks, func(b *model.Block) bool { return b.Kind == model.BlockUser }) {
		return false
	}
	for _, row := range rows {
		if row.ReplyMessageID != "" && !row.Started.IsZero() &&
			t.Started.After(row.Started) && !t.Finished.After(row.Finished) &&
			slices.ContainsFunc(t.Blocks, func(b *model.Block) bool { return b.MessageID == row.ReplyMessageID }) {
			return true
		}
	}
	return false
}
