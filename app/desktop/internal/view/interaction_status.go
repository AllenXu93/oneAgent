package view

import (
	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

// The open transcript can lead the list refresh, including for workers that
// predate list-level action metadata. Never change the session lifecycle.
func displaySession(s model.Session, d *model.Detail) model.Session {
	if !runningStatus(s.Status) || d == nil || d.Session.Key != s.Key || d.Session.Status != "in_progress" || len(d.Turns) == 0 {
		return s
	}
	last := d.Turns[len(d.Turns)-1]
	for _, p := range d.Actions {
		if p.TurnID != last.ID {
			continue
		}
		if p.Kind != "input" {
			s.IncompleteReason = store.ReasonApprovalRequired
			return s
		}
		s.IncompleteReason = store.ReasonInputRequired
	}
	if len(d.Actions) == 0 && waitLabel(s) != "" {
		for i := len(last.Blocks) - 1; i >= 0; i-- {
			if b := last.Blocks[i]; b.Action != nil {
				if b.ActionKind == engine.ActionResolved {
					s.IncompleteReason = ""
				}
				break
			}
		}
	}
	return s
}

func waitLabel(s model.Session) string {
	if runningStatus(s.Status) {
		switch s.IncompleteReason {
		case store.ReasonApprovalRequired:
			return "待审批"
		case store.ReasonInputRequired:
			return "待回答"
		}
	}
	return ""
}

func turnWait(d *model.Detail, t *model.Turn) string {
	if d == nil || len(d.Turns) == 0 || d.Turns[len(d.Turns)-1] != t || t.Status == "failed" || t.Status == "incomplete" {
		return ""
	}
	return waitLabel(displaySession(d.Session, d))
}
