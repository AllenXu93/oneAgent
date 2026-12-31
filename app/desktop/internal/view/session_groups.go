package view

import (
	"fmt"
	"slices"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/egoist/mygo/ui"
)

// Built once per filtered snapshot. Only parents need extra state. Keep the
// original sessions intact so previews, read marks and sends target one row.
type sessionBranches map[string]*sessionBranch
type sessionBranch struct {
	children           []*model.Session
	latest             time.Time
	btw, waiting       int
	firstWaiting, lead *model.Session
}

func (groups sessionBranches) updated(s *model.Session) time.Time {
	if g := groups[s.Key]; g != nil {
		return g.latest
	}
	return s.Updated
}

func (groups sessionBranches) lead(s *model.Session) *model.Session {
	if g := groups[s.Key]; g != nil {
		return g.lead
	}
	return s
}

// ParentKeys already checks machine, engine and cycles. Never bury a matching
// child under an absent or filtered-out parent.
func groupSessions(rows []*model.Session, parents map[string]string, now time.Time) ([]*model.Session, sessionBranches) {
	if len(parents) == 0 {
		return rows, nil
	}
	visible := make(map[string]bool, len(rows))
	for _, s := range rows {
		visible[s.Key] = true
	}
	groups := sessionBranches{}
	roots := make([]*model.Session, 0, len(rows))
	for _, s := range rows {
		parent := parents[s.Key]
		if parent == "" || !visible[parent] {
			roots = append(roots, s)
			continue
		}
		if groups[parent] == nil {
			groups[parent] = &sessionBranch{}
		}
		g := groups[parent]
		g.children = append(g.children, s)
		if s.BTW {
			g.btw++
		}
	}
	byRecent := func(a, b *model.Session) int { return groups.updated(b).Compare(groups.updated(a)) }
	var collect func(*model.Session)
	collect = func(s *model.Session) {
		g := groups[s.Key]
		if g == nil {
			return
		}
		g.latest, g.lead = s.Updated, s
		for _, child := range g.children {
			collect(child)
			if at := groups.updated(child); at.After(g.latest) {
				g.latest = at
			}
			if sub := groups[child.Key]; sub != nil {
				g.waiting += sub.waiting
				if h := sub.firstWaiting; h != nil && (g.firstWaiting == nil || h.Updated.After(g.firstWaiting.Updated)) {
					g.firstWaiting = h
				}
			}
			if sidebarStatusMatches("待回答", *child, now) {
				g.waiting++
				if g.firstWaiting == nil || child.Updated.After(g.firstWaiting.Updated) {
					g.firstWaiting = child
				}
			}
			lead := groups.lead(child)
			if boardColumn(*lead, now) < boardColumn(*g.lead, now) {
				g.lead = lead
			}
		}
		if g.firstWaiting != nil && !sidebarStatusMatches("待回答", *s, now) {
			g.lead = g.firstWaiting
		}
		slices.SortStableFunc(g.children, byRecent)
	}
	for _, root := range roots {
		collect(root)
	}
	slices.SortStableFunc(roots, byRecent)
	return roots, groups
}

func (g *sessionBranch) toggle(c *ui.Context, key string, expanded map[string]bool, compact bool) {
	t := c.Theme()
	mark := chevronRightMark
	if expanded[key] {
		mark = chevronDownMark
	}
	label := childSummary(len(g.children), g.btw)
	if g.btw > 0 && g.btw < len(g.children) {
		label = fmt.Sprintf("子会话 %d", len(g.children))
	}
	fold := ui.ButtonBase(c).Label("展开或收起子会话 · "+key).Expanded(expanded[key]).Gap(3).AlignItems(ui.Center).Padding(2, 4).Radius(5).Background(tint(t.TextMuted, .08))
	if compact {
		fold.Height(20).Padding(0, 4).Tooltip(childSummary(len(g.children), g.btw))
		if g.waiting > 0 {
			label = fmt.Sprint(len(g.children))
		}
	}
	fold.Children(func() {
		ui.Icon(c, mark).Size(10, 10).TextColor(t.TextMuted)
		ui.Text(c, label).FontSize(11).TextColor(t.TextMuted).SingleLine()
	})
	if fold.Clicked() {
		expanded[key] = !expanded[key]
		c.Invalidate()
	}
}

func (g *sessionBranch) waitingButton(c *ui.Context, key string) bool {
	if g.firstWaiting == nil {
		return false
	}
	ink := c.Theme().Warning
	return ui.Button(c, fmt.Sprintf("%d 待回答", g.waiting)).Label("待回答子会话 · "+key).FontSize(11).FontWeight(600).Padding(2, 5).Radius(5).TextColor(ink).Background(tint(ink, .11)).Tooltip(boardTitle(*g.firstWaiting)).Clicked()
}
