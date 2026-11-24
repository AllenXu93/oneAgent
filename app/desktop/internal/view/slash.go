package view

import (
	"sort"
	"strings"
	"unicode"

	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

// slashState is the skill menu behind a command typed at the start of a
// composer. index is the row Enter would take, query the command text that
// index belongs to, and active says the previous frame drew the menu.
// dismissed keeps Escape's choice until the command token goes away.
type slashState struct {
	index     int
	query     string
	active    bool
	dismissed bool
}

// slashMatches returns the skills a draft's leading command token can mean.
// A command is "/" at the very start of the draft followed by a name with no
// space: once a space is typed the command is complete and the menu closes,
// leaving the rest of the line as its arguments.
func slashMatches(skills []store.Skill, draft string) (query string, matches []store.Skill, typing bool) {
	if len(skills) == 0 || !strings.HasPrefix(draft, "/") {
		return "", nil, false
	}
	token := draft[1:]
	if strings.IndexFunc(token, unicode.IsSpace) >= 0 {
		return "", nil, false
	}
	query = strings.ToLower(token)
	type ranked struct {
		skill store.Skill
		score int
	}
	var kept []ranked
	for _, skill := range skills {
		if score := slashScore(query, skill.Name); score >= 0 {
			kept = append(kept, ranked{skill, score})
		}
	}
	// A name that starts with the query comes first, then one that contains
	// it, then a subsequence. The skill list is already by name, so ties keep
	// their order.
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].score < kept[j].score })
	matches = make([]store.Skill, len(kept))
	for i, r := range kept {
		matches[i] = r.skill
	}
	return query, matches, true
}

// slashScore ranks a skill name against the command text: 0 for a prefix, 1
// for a substring and 2 for the query's characters in order, -1 for no match.
func slashScore(query, name string) int {
	name = strings.ToLower(name)
	if query == "" {
		return 0
	}
	if strings.HasPrefix(name, query) {
		return 0
	}
	if strings.Contains(name, query) {
		return 1
	}
	q := []rune(query)
	i := 0
	for _, r := range name {
		if r == q[i] {
			i++
			if i == len(q) {
				return 2
			}
		}
	}
	return -1
}

// engineSkills is the skills one agent reports and its display name, for the
// composer's command menu. A conversation runs one agent, so another agent's
// skills are not offered.
func (a *App) engineSkills(id string) ([]store.Skill, string) {
	if info, ok := a.engineInfo(id); ok {
		return info.Skills, info.Name
	}
	return nil, engineLabel(id)
}

// newChatSkills is engineSkills for the agent the new-conversation window
// chose, which may be a remote machine's catalog.
func (a *App) newChatSkills(nc *newChatState) ([]store.Skill, string) {
	if info, ok := a.newChatEngineInfo(nc, nc.Engine); ok {
		return info.Skills, info.Name
	}
	return nil, engineLabel(nc.Engine)
}

// slashMenu draws the skill menu for the command being typed at the start of
// draft, hanging from the input it completes. Choosing a row writes
// "/name " into the draft: the command goes to the agent's CLI as its own,
// so the skill runs with the CLI's rules rather than as pasted text.
func (a *App) slashMenu(c *ui.Context, anchor ui.Element, agentName string, skills []store.Skill, draft *string) {
	query, matches, typing := slashMatches(skills, *draft)
	if !typing || len(matches) == 0 {
		a.slash = slashState{}
		return
	}
	if !a.slash.active || a.slash.query != query {
		// A new command, or typing narrowed it: Enter takes the first row.
		a.slash.index = 0
	}
	a.slash.query, a.slash.active = query, true
	if a.slash.dismissed {
		return
	}
	a.slash.index = max(0, min(a.slash.index, len(matches)-1))

	t := c.Theme()
	open := true
	ui.PopoverBase(c, anchor, &open, func(panel ui.Element) {
		panel.Width(360).Padding(4).Gap(1).Radius(10).
			Background(t.Surface).Border(1, t.Border).
			Shadow(0, 6, 18, 0, ui.RGBA(0, 0, 0, 0.12))
		panel.Children(func() {
			head := "Skill"
			if agentName != "" {
				head = "Skill · " + agentName
			}
			ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Padding(5, 8, 2, 8).Children(func() {
				ui.Text(c, head).FontSize(9.5).FontWeight(600).TextColor(t.TextMuted).Grow(1)
				ui.Text(c, "↑↓ 选择 · Enter 插入").FontSize(9.5).TextColor(t.TextMuted)
			})
			// A machine can report many skills; the list scrolls rather than
			// pushing the panel past the window.
			list := ui.Scroll(c).FillWidth().MaxHeight(320)
			list.Children(func() {
				ui.Column(c).FillWidth().Gap(1).Children(func() {
					for i, skill := range matches {
						row := ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Padding(5, 8).Radius(6)
						switch {
						case i == a.slash.index:
							row.Background(tint(t.Text, 0.055))
						case row.Hovered():
							row.Background(tint(t.Text, 0.035))
						}
						row.Children(func() {
							ui.Text(c, "/"+skill.Name).FontSize(11.5).FontWeight(600).SingleLine()
							if desc := skill.Description; desc != "" {
								ui.Text(c, desc).FontSize(10.5).TextColor(t.TextMuted).
									SingleLine().Grow(1).Tooltip(desc)
							}
						})
						if row.Clicked() {
							cmd := "/" + skill.Name + " "
							*draft = cmd
							a.slashCaret = len([]rune(cmd))
							a.slash = slashState{}
							anchor.Focus()
							if a.win != nil {
								a.win.Invalidate()
							}
						}
					}
				})
			})
		})
	})
	if !open {
		// A press outside the panel closed it: keep it closed for this
		// command until the token itself changes.
		a.slash.dismissed = true
	}
}

// slashKey is the keys the skill menu claims while it is open. It reports
// whether it took the key, so Enter inserts the highlighted skill instead of
// sending a half-typed command. Shift+Enter and Ctrl+Enter keep their
// composer meanings: a newline, and send-and-steer.
func (a *App) slashKey(k ui.TextKey, skills []store.Skill) bool {
	if k.Mods != 0 {
		return false
	}
	query, matches, typing := slashMatches(skills, k.Text())
	if !typing || len(matches) == 0 {
		return false
	}
	if k.Key == ui.KeyEscape {
		a.slash.dismissed = true
		a.invalidate()
		return true
	}
	if a.slash.dismissed {
		return false
	}
	index := a.slash.index
	if a.slash.query != query {
		index = 0
	}
	index = max(0, min(index, len(matches)-1))
	switch k.Key {
	case ui.KeyUp:
		if index > 0 {
			index--
		}
		a.slash.index, a.slash.query, a.slash.active = index, query, true
		a.invalidate()
		return true
	case ui.KeyDown:
		if index < len(matches)-1 {
			index++
		}
		a.slash.index, a.slash.query, a.slash.active = index, query, true
		a.invalidate()
		return true
	case ui.KeyEnter, ui.KeyTab:
		cmd := "/" + matches[index].Name + " "
		k.SetText(cmd)
		a.slashCaret = len([]rune(cmd))
		a.slash = slashState{}
		return true
	}
	return false
}

// applySlashCaret puts the caret after a command the menu inserted, so the
// arguments the user types next follow it instead of landing in the middle.
func (a *App) applySlashCaret(ta ui.Element) ui.Element {
	if a.slashCaret <= 0 {
		return ta
	}
	at := a.slashCaret
	a.slashCaret = 0
	return ta.SetTextSelection(at, at)
}

// invalidate asks for a frame when the slash menu's selection changed between
// frames, as it does on an arrow key.
func (a *App) invalidate() {
	if a.win != nil {
		a.win.Invalidate()
	}
}
