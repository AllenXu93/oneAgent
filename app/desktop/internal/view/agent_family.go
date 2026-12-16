package view

import (
	"fmt"
	"slices"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/egoist/mygo/ui"
)

func familyLinks(current model.Session, sessions []model.Session) (model.Session, []model.Session) {
	parents := tree.ParentKeys(sessions)
	var mainKey string
	for parent := parents[current.Key]; parent != ""; parent = parents[parent] {
		mainKey = parent
	}
	var main model.Session
	var children []model.Session
	for _, candidate := range sessions {
		if candidate.Key == mainKey {
			main = candidate
		}
		if parents[candidate.Key] == current.Key {
			children = append(children, candidate)
		}
	}
	slices.SortStableFunc(children, func(a, b model.Session) int { return b.Updated.Compare(a.Updated) })
	return main, children
}

func childSummary(total, btw int) string {
	switch {
	case total == 0:
		return ""
	case btw == 0:
		return fmt.Sprintf("子 Agent %d", total)
	case btw == total:
		return fmt.Sprintf("BTW %d", btw)
	default:
		return fmt.Sprintf("子 Agent %d · BTW %d", total-btw, btw)
	}
}

func (a *App) agentFamily(c *ui.Context, current model.Session) {
	main, children := familyLinks(current, a.sessions)
	if current.ParentThreadID == "" && len(children) == 0 {
		return
	}
	t := c.Theme()
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		if current.ParentThreadID != "" {
			label := "子 " + tree.AgentLabel(current)
			if current.BTW {
				label = "BTW"
			}
			ui.Text(c, label).FontSize(11.5).TextColor(t.TextMuted).SingleLine()
			if main.Key != "" {
				parent := ui.Row(c).Padding(4, 8).Radius(7).Border(1, t.Border).
					Tooltip(main.Title)
				if parent.Hovered() {
					parent.Background(t.SurfaceHover)
				}
				parent.Children(func() {
					ui.Text(c, "返回主会话").FontSize(11.5).TextColor(t.Text).SingleLine()
				})
				if parent.Clicked() {
					a.openSession(main.Key)
				}
			} else {
				ui.Text(c, "主会话暂未同步").FontSize(11.5).TextColor(t.TextMuted).SingleLine()
			}
		}
		if len(children) > 0 {
			options := make([]pickOption, 0, len(children))
			btw := 0
			for _, child := range children {
				if child.BTW {
					btw++
				}
				options = append(options, pickOption{label: tree.AgentLabel(child), value: child.Key, tip: child.Title})
			}
			a.pickChip(c, "agent-family:"+current.Key, childSummary(len(children), btw), "查看子会话",
				pickSpec{min: 180, max: 320, search: len(options) > 8, sections: []pickSection{{options: options}}},
				func(key string) { a.openSession(key) })
		}
	})
}
