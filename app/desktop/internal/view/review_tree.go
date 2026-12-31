package view

import (
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

type linkedReview struct {
	task  handoff.Task
	child model.Session
}

type reviewGroup struct {
	source   model.Session
	sessions []model.Session
	reviews  []linkedReview
}

// reviewGroups joins the handoff receipts to the current session list. A session
// may hand off again, so follow its incoming edge to keep one overview for the chain.
func (a *App) reviewGroups() (map[store.Ref]*reviewGroup, map[string]store.Ref) {
	groups := map[store.Ref]*reviewGroup{}
	membership := map[string]store.Ref{}
	if len(a.reviews.tasks) == 0 {
		return groups, membership
	}
	byNative := map[store.Ref]model.Session{}
	byManaged := map[store.Ref]model.Session{}
	for _, task := range a.reviews.tasks {
		byNative[task.Source] = model.Session{}
		if task.Child == nil {
			continue
		}
		if task.Child.NativeID != "" {
			byNative[store.Ref{Machine: task.Machine, Engine: task.Engine, NativeID: task.Child.NativeID}] = model.Session{}
		}
		if task.Child.ID != "" {
			byManaged[store.Ref{Machine: task.Machine, Engine: task.Engine, NativeID: task.Child.ID}] = model.Session{}
		}
	}
	for _, s := range a.sessions {
		native := reviewRef(s, s.NativeID)
		if _, needed := byNative[native]; needed {
			byNative[native] = s
		}
		managed := reviewRef(s, s.ManagedID)
		if _, needed := byManaged[managed]; needed {
			byManaged[managed] = s
		}
	}
	reviews := make([]linkedReview, 0, len(a.reviews.tasks))
	parents := map[store.Ref]store.Ref{}
	for _, task := range a.reviews.tasks {
		var child model.Session
		if task.Child != nil {
			ref := store.Ref{Machine: task.Machine, Engine: task.Engine, NativeID: task.Child.ID}
			child = byManaged[ref]
			ref.NativeID = task.Child.NativeID
			if child.Key == "" {
				child = byNative[ref]
			}
			if child.NativeID != "" {
				ref.NativeID = child.NativeID
			}
			if ref.NativeID != "" && ref != task.Source {
				parents[ref] = task.Source
			}
		}
		reviews = append(reviews, linkedReview{task: task, child: child})
	}
	for _, review := range reviews {
		root := review.task.Source
		for hops := 0; hops < len(parents); hops++ {
			parent, ok := parents[root]
			if !ok {
				break
			}
			root = parent
		}
		group := groups[root]
		if group == nil {
			group = &reviewGroup{source: byNative[root]}
			groups[root] = group
		}
		for _, s := range []model.Session{group.source, byNative[review.task.Source], review.child} {
			if s.Key == "" {
				continue
			}
			if _, seen := membership[s.Key]; !seen {
				group.sessions = append(group.sessions, s)
				membership[s.Key] = root
			}
		}
		group.reviews = append(group.reviews, review)
	}
	for _, group := range groups {
		rootKey := group.source.Key
		slices.SortStableFunc(group.sessions, func(a, b model.Session) int {
			if a.Key == rootKey && b.Key != rootKey {
				return -1
			}
			if b.Key == rootKey && a.Key != rootKey {
				return 1
			}
			if cmp := reviewSessionTime(a).Compare(reviewSessionTime(b)); cmp != 0 {
				return cmp
			}
			if cmp := a.Updated.Compare(b.Updated); cmp != 0 {
				return cmp
			}
			return strings.Compare(a.Key, b.Key)
		})
	}
	return groups, membership
}

func reviewRef(s model.Session, id string) store.Ref {
	return store.Ref{Machine: s.Machine, Engine: s.Engine, NativeID: id}
}

// groupReviewRows replaces the first visible member in a workspace with the
// task and orders its visible member sessions by when they started. The tree
// it walks is cached across frames, so it returns a copy with the changed
// workspaces and copies each row it moves.
func groupReviewRows(roots []*tree.Node, groups map[store.Ref]*reviewGroup, membership map[string]store.Ref) []*tree.Node {
	if len(membership) == 0 {
		return roots
	}
	out := roots
	copied := false
	for i, root := range roots {
		if !root.Workspace {
			continue
		}
		tasks := map[store.Ref]*tree.Node{}
		rows := make([]*tree.Node, 0, len(root.Children))
		grouped := false
		for _, row := range root.Children {
			if row.Session == nil {
				rows = append(rows, row)
				continue
			}
			ref, linked := membership[row.Session.Key]
			if !linked {
				rows = append(rows, row)
				continue
			}
			group := tasks[ref]
			if group == nil {
				title := groups[ref].source.Title
				if title == "" {
					title, _, _ = strings.Cut(strings.TrimSpace(groups[ref].reviews[0].task.Instruction), "\n")
				}
				if title == "" {
					title = row.Name
				}
				group = &tree.Node{Key: "handoff:" + ref.String(), Name: title, Task: &ref, Depth: row.Depth}
				tasks[ref] = group
				rows = append(rows, group)
			}
			moved := *row
			moved.Depth++
			group.Children = append(group.Children, &moved)
			group.Count++
			grouped = true
		}
		for _, task := range tasks {
			slices.SortStableFunc(task.Children, func(a, b *tree.Node) int {
				if cmp := reviewSessionTime(*b.Session).Compare(reviewSessionTime(*a.Session)); cmp != 0 {
					return cmp
				}
				return b.Session.Updated.Compare(a.Session.Updated)
			})
		}
		nodeUpdated := func(n *tree.Node) time.Time {
			if n.Session != nil {
				return n.Session.Updated
			}
			var latest time.Time
			for _, ch := range n.Children {
				if ch.Session != nil && ch.Session.Updated.After(latest) {
					latest = ch.Session.Updated
				}
			}
			return latest
		}
		nodePinned := func(n *tree.Node) bool {
			if n.Session != nil {
				return n.Session.Pinned
			}
			for _, ch := range n.Children {
				if ch.Session != nil && ch.Session.Pinned {
					return true
				}
			}
			return false
		}
		slices.SortStableFunc(rows, func(a, b *tree.Node) int {
			if a.Session == nil && a.Task == nil {
				return 0
			}
			if b.Session == nil && b.Task == nil {
				return 0
			}
			if pa, pb := nodePinned(a), nodePinned(b); pa != pb {
				if pa {
					return -1
				}
				return 1
			}
			return nodeUpdated(b).Compare(nodeUpdated(a))
		})
		if !grouped {
			continue
		}
		if !copied {
			out = slices.Clone(roots)
			copied = true
		}
		clone := *root
		clone.Children = rows
		out[i] = &clone
	}
	return out
}

func reviewSessionTime(s model.Session) time.Time {
	if !s.Started.IsZero() {
		return s.Started
	}
	return s.Updated
}

func (a *App) reviewTaskRow(c *ui.Context, item ui.TreeItemParts, n *tree.Node, open *bool, groups map[store.Ref]*reviewGroup) {
	t := c.Theme()
	row := item.Row.FillWidth().Clip().Gap(7).AlignItems(ui.Center).
		Padding(6, 8).PaddingStart(sessionRowInset(n.Depth)).Radius(7)
	selected := a.reviews.overview == *n.Task
	if selected {
		row.Background(tint(t.Text, 0.055))
	} else if row.Hovered() {
		row.Background(tint(t.Text, 0.035))
	}
	toggle := false
	row.Children(func() {
		arrow := chevronRightMark
		tip := "展开会话"
		if *open {
			arrow, tip = chevronDownMark, "收起会话"
		}
		button := ui.Row(c).Size(14, 16).Shrink(0).Justify(ui.Center).AlignItems(ui.Center).Tooltip(tip)
		button.Children(func() { ui.Icon(c, arrow).Size(9, 9).TextColor(t.TextMuted) })
		toggle = button.Clicked()
		title := ui.Text(c, n.Name).FontSize(12.5).FontWeight(550).SingleLine().Grow(1).Shrink(1).MinWidth(0).
			Tooltip("任务总览 · " + n.Name)
		if selected {
			title.FontWeight(600)
		}
	})
	if toggle {
		*open = !*open
	} else if row.Clicked() {
		if a.openReviewGroup(*n.Task, groups[*n.Task]) {
			*open = true
		}
	}
}

func (a *App) openReviewGroup(ref store.Ref, group *reviewGroup) bool {
	a.closeBoard()
	if group == nil || len(group.sessions) == 0 {
		return false
	}
	key := group.sessions[0].Key
	if slices.ContainsFunc(group.sessions, func(s model.Session) bool { return s.Key == a.selected }) {
		key = a.selected
	}
	if a.selected != key || a.detail == nil {
		a.openSession(key)
	} else {
		a.leaveNewChat()
		a.assistant = nil
		a.recap = nil
	}
	if a.reviews.overview != ref {
		a.reviews.histories = nil
		a.scrollToLast = true
	}
	a.reviews.overview = ref
	return true
}
