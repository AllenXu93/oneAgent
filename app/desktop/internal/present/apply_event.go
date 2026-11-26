package present

import (
	"encoding/json"
	"slices"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/turnview"
)

// ApplyEvent folds one event into the live turn of d in place, following the
// same rules Detail applies to a whole transcript. It reports false when the
// event belongs elsewhere — an earlier or a new turn, or a tool result whose
// call the live turn does not hold — so the caller rebuilds from the window
// instead of guessing.
func ApplyEvent(d *model.Detail, e engine.Event) bool {
	if d == nil || len(d.Turns) == 0 || e.TurnID == "" || e.Imported {
		return false
	}
	t := d.Turns[len(d.Turns)-1]
	if t.ID != e.TurnID || t.Key != turnview.Key(e) {
		return false
	}
	if !turnview.Apply(t, e) {
		return false
	}
	if e.Time.After(t.Finished) {
		t.Finished = e.Time
	}
	if t.Status != "failed" && t.Status != "incomplete" {
		t.Status = turnview.Status(t)
	}
	d.Raw = appendRaw(d.Raw, e)
	applyAction(&d.Actions, e)
	return true
}

// StreamingBlock reports whether d's live turn still holds streamID as a block
// that is streaming, so the finished message can replace it in place.
func StreamingBlock(d *model.Detail, streamID string) bool {
	if d == nil || len(d.Turns) == 0 || streamID == "" {
		return false
	}
	for _, b := range d.Turns[len(d.Turns)-1].Blocks {
		if b.StreamID == streamID && b.Streaming {
			return true
		}
	}
	return false
}

// applyAction keeps the detail's pending actions in step with the notices a
// turn added, so an action card appears and clears with the transcript.
func applyAction(pending *[]engine.PendingAction, e engine.Event) {
	if e.Type != engine.TypeNotice || e.CallID == "" || e.TurnID == "" {
		return
	}
	switch e.Kind {
	case engine.ActionResolved:
		*pending = slices.DeleteFunc(*pending, func(p engine.PendingAction) bool {
			return p.ID == e.CallID
		})
	case engine.ActionRequested:
		var a engine.Action
		if json.Unmarshal(e.Input, &a) != nil || a.ID != e.CallID ||
			slices.ContainsFunc(*pending, func(p engine.PendingAction) bool { return p.ID == a.ID }) {
			return
		}
		*pending = append(*pending, engine.PendingAction{Action: a, TurnID: e.TurnID})
	}
}

// appendRaw adds one event's line to the raw log Detail builds.
func appendRaw(lines []string, e engine.Event) []string {
	return append(lines, rawEntry(e))
}
