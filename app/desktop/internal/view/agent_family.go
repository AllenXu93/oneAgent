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

func (a *App) agentFamily(c *ui.Context, current model.Session) {
	main, children := familyLinks(current, a.sessions)
	if current.ParentThreadID == "" && len(children) == 0 {
		return
	}
	t := c.Theme()
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		if current.ParentThreadID != "" {
			ui.Text(c, "子 "+tree.AgentLabel(current)).FontSize(11.5).TextColor(t.TextMuted).SingleLine()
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
			for _, child := range children {
				options = append(options, pickOption{label: tree.AgentLabel(child), value: child.Key, tip: child.Title})
			}
			a.pickChip(c, "agent-family:"+current.Key, fmt.Sprintf("子 Agent · %d", len(children)), "查看子 Agent 会话",
				pickSpec{min: 180, max: 320, search: len(options) > 8, sections: []pickSection{{options: options}}},
				func(key string) { a.openSession(key) })
		}
	})
}
