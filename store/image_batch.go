package store

import (
	"slices"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
)

// EffectiveImageEvents returns the final accepted event at each batch position,
// in first-accepted order. CWD changes must ignore conflicting replays and
// superseded image parts. Normalize incoming events as the backend stores them.
func EffectiveImageEvents(events []Event, generation int64,
	lookup func(int64, int) (engine.Event, int64, bool),
	normalize func(engine.Event) engine.Event,
) ([]engine.Event, func([2]int64) bool) {
	if len(events) == 0 {
		return nil, func([2]int64) bool { return false }
	}
	type entry struct {
		index int
		gen   int64
	}
	accepted := make(map[[2]int64]entry, len(events))
	final := make([]engine.Event, 0, len(events))
	for _, item := range events {
		pos := [2]int64{item.Offset, int64(item.Index)}
		next := item.Event
		if normalize != nil {
			next = normalize(next)
		}
		prev, seen := accepted[pos]
		var old engine.Event
		var exists bool
		if seen {
			old, exists = final[prev.index], true
		} else {
			old, prev.gen, exists = lookup(item.Offset, item.Index)
		}
		if exists {
			higher := generation > prev.gen
			if SameEventContent(old, next) {
				old.Parts = MergeEventPartsAtGen(old.Parts, next.Parts, old, true, higher, nil)
				next = old
			} else if !higher {
				continue
			}
		}
		if !seen {
			prev.index = len(final)
			final = append(final, next)
		} else {
			final[prev.index] = next
		}
		prev.gen = max(prev.gen, generation)
		accepted[pos] = prev
	}
	return final, func(pos [2]int64) bool {
		_, ok := accepted[pos]
		return ok
	}
}

// CWDImageChanges tracks references affected by a change of working directory.
// A relative image without a turn may be linked later by a stored image or summary.
type CWDImageChanges struct {
	Fresh       map[string]TurnImage
	Missing     map[string]bool
	Unassigned  map[string]bool
	explicit    map[string]map[string]bool
	nonRelative map[[2]string]bool
}

func (c *CWDImageChanges) RecordNonRelative(ev engine.Event, relative map[string]bool) {
	if ev.TurnID == "" {
		return
	}
	for _, p := range ev.Parts {
		if p.Type == "image" && p.AttachmentID != "" && !relative[p.AttachmentID] {
			if c.nonRelative == nil {
				c.nonRelative = make(map[[2]string]bool)
			}
			c.nonRelative[[2]string{p.AttachmentID, ev.TurnID}] = true
		}
	}
}

func (c *CWDImageChanges) Invalidate(id, turn string) {
	if c.Missing == nil {
		c.Missing = make(map[string]bool)
		c.Unassigned = make(map[string]bool)
		c.explicit = make(map[string]map[string]bool)
	}
	c.Missing[id] = true
	if turn == "" {
		c.Unassigned[id] = true
		return
	}
	if c.explicit[id] == nil {
		c.explicit[id] = make(map[string]bool)
	}
	c.explicit[id][turn] = true
}

// A known relative reference takes precedence. For an unassigned reference,
// use the old owner only when compatible, then fall back to a unique summary.
func (c *CWDImageChanges) affectsSummary(id, turn, oldOwner string, summaryCount int) bool {
	if c.explicit[id][turn] {
		return true
	}
	if !c.Unassigned[id] || c.nonRelative[[2]string{id, turn}] {
		return false
	}
	if oldOwner != "" && !c.nonRelative[[2]string{id, oldOwner}] {
		return turn == oldOwner
	}
	return len(c.explicit[id]) == 0 && summaryCount <= 1
}

// SummaryAsset reconciles a turn's reference without overwriting a versioned
// summary with an unversioned upload or invalidating a different turn.
func (c *CWDImageChanges) SummaryAsset(a turnresult.Asset, turn, oldOwner string, revision int64, summaryCount int) turnresult.Asset {
	if fresh, ok := c.Fresh[a.ID]; ok {
		if revision != 0 || fresh.SummaryRevision != 0 || fresh.SourceCWD != "" ||
			(fresh.TurnID != "" && fresh.TurnID != turn) || summaryCount > 1 {
			return a
		}
		if a.Name == "" {
			a.Name = fresh.Asset.Name
		}
		a.Status, a.Version = fresh.Asset.Status, fresh.Asset.Version
		a.MIME, a.Size = fresh.Asset.MIME, fresh.Asset.Size
	} else if a.Status != "missing" && c.affectsSummary(a.ID, turn, oldOwner, summaryCount) {
		a.Status, a.Version, a.MIME, a.Size = "missing", "", "", 0
	}
	return a
}

// MergedParts applies CWD changes after merging a replay with stored parts.
func (c *CWDImageChanges) MergedParts(ev engine.Event, parts []engine.MessagePart) []engine.MessagePart {
	parts = DowngradeRelativeImageParts(ev, parts, c.Missing)
	if len(c.Fresh) == 0 || len(parts) == 0 {
		return parts
	}
	ev.Parts = parts
	relative := RelativeImageAttachmentIDs(ev)
	var updated []engine.MessagePart
	for i, p := range parts {
		if _, ok := c.Fresh[p.AttachmentID]; ok && p.Type == "image" && p.Status != "ready" && relative[p.AttachmentID] {
			if updated == nil {
				updated = slices.Clone(parts)
			}
			updated[i].Status = "ready"
		}
	}
	if updated != nil {
		return updated
	}
	return parts
}
