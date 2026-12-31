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

type familyCache struct {
	key      string
	rev      uint64
	main     model.Session
	children []model.Session
}

// The header and transcript share the current detail for this frame. Opening
// an uncached relative clears it until the new session's first page arrives.
func (a *App) openFamilySession(key string) {
	open := func() { a.openSession(key) }
	if a.win != nil {
		a.win.Update(open)
	} else {
		a.queueMain(open)
	}
}

func (a *App) agentFamily(c *ui.Context, current model.Session) {
	if a.family.key != current.Key || a.family.rev != a.sessionsRev {
		a.family.key, a.family.rev = current.Key, a.sessionsRev
		a.family.main, a.family.children = familyLinks(current, a.sessions)
	}
	main, children := a.family.main, a.family.children
	if current.ParentThreadID == "" && len(children) == 0 {
		return
	}
	t := c.Theme()
	ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
		if current.ParentThreadID != "" {
			label := "子 " + tree.AgentLabel(current)
			if current.BTW {
				label = "BTW"
			}
			ui.Text(c, label).FontSize(11.5).TextColor(t.TextMuted).SingleLine()
			if main.Key != "" {
				parent := iconAction(c, backMark, "返回主会话", "返回主会话 · "+main.Title)
				if parent.Clicked() {
					a.openFamilySession(main.Key)
				}
			} else {
				ui.Text(c, "主会话暂未同步").FontSize(11.5).TextColor(t.TextMuted).SingleLine()
			}
		}
		if len(children) > 0 {
			options := make([]pickOption, 0, len(children))
			btw, waiting := 0, 0
			var first model.Session
			for _, child := range children {
				if child.BTW {
					btw++
				}
				state := agentStateLabel(child)
				if state == "待回答" {
					if waiting == 0 {
						first = child
					}
					waiting++
				}
				options = append(options, pickOption{note: state, label: tree.AgentLabel(child), value: child.Key, tip: child.Title})
			}
			a.pickChip(c, "agent-family:"+current.Key, childSummary(len(children), btw), "查看子会话",
				pickSpec{min: 220, max: 320, search: len(options) > 8, sections: []pickSection{{options: options}}},
				a.openFamilySession)
			if waiting > 0 && ui.Button(c, fmt.Sprintf("%d 待回答", waiting)).FontSize(11.5).Padding(4, 8).TextColor(t.Warning).Tooltip("打开待回答的子会话 · "+tree.AgentLabel(first)).Clicked() {
				a.openFamilySession(first.Key)
			}
		}
	})
}
