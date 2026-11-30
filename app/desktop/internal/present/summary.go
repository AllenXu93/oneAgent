package present

import (
	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/turnview"
)

// Summaries folds the rows of the summary view into a detail. A turn the
// detail already holds — the live tail, or one the reader opened — is kept in
// full; every other row becomes a folded SummaryTurn that loads its blocks
// when opened. Rows stay in transcript order, and a turn the rows do not name
// is appended after them.
func Summaries(d *model.Detail, rows []turnview.TurnView, loaded map[string]*model.Turn) {
	if d == nil {
		return
	}
	full := make(map[string]*model.Turn, len(d.Turns)+len(loaded))
	byID := make(map[string]*model.Turn, len(d.Turns)+len(loaded))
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
	for key, t := range loaded {
		if t == nil {
			continue
		}
		full[key] = t
		if t.ID != "" {
			byID[t.ID] = t
		}
	}
	seen := make(map[string]bool, len(rows))
	seenIDs := make(map[string]bool, len(rows))
	turns := make([]*model.Turn, 0, len(rows)+len(d.Turns))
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
		if t, ok := full[row.Key]; ok {
			turns = append(turns, t)
			continue
		}
		// The rows and the live tail can name the same turn differently when
		// only one of them has the turn id. The id still identifies it.
		if row.ID != "" {
			if t, ok := byID[row.ID]; ok {
				turns = append(turns, t)
				continue
			}
		}
		turns = append(turns, turnview.SummaryTurn(row))
	}
	for _, t := range d.Turns {
		if t == nil {
			continue
		}
		if t.Key != "" && seen[t.Key] {
			continue
		}
		if t.ID != "" && seenIDs[t.ID] {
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
	d.Turns = turns
}
