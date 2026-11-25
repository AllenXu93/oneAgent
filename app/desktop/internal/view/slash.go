package view

import (
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

// slashState is the command menu behind a command typed in a composer. index
// is the row Enter would take, query the command text that index belongs to,
// and active says the previous frame drew the menu. dismissed keeps Escape's
// choice until the command token goes away.
type slashState struct {
	index     int
	query     string
	active    bool
	dismissed bool
}

// slashItem is one row in the composer's command menu. A window command runs
// here and never reaches the agent; a skill is written into the draft for the
// agent's CLI to run, and has no run function.
type slashItem struct {
	name string
	desc string
	run  func(args string)
}

// slashItems puts the window's commands before the agent's skills. A command
// typed at the start of a message is a window action first: a skill with the
// same name stays reachable by its full name after the list, but the name the
// user just typed as a window command does not silently become agent input.
func slashItems(commands []slashItem, skills []store.Skill) []slashItem {
	items := make([]slashItem, 0, len(commands)+len(skills))
	items = append(items, commands...)
	for _, skill := range skills {
		items = append(items, slashItem{name: skill.Name, desc: skill.Description})
	}
	return items
}

// slashSpan finds the command token a draft is editing. A command may sit
// anywhere in a draft: the text before it is ordinary message text. The token
// runs to the end of the draft, because a space starts its arguments and
// closes the menu. A lone "/" keeps the list open after a space, so "/ " still
// offers every command instead of behaving like a finished name.
func slashSpan(draft string) (start int, query string, typing bool) {
	trimmed := strings.TrimRight(draft, " \t\r\n")
	if trimmed == "" {
		return 0, "", false
	}
	start = strings.LastIndexFunc(trimmed, unicode.IsSpace) + 1
	token := trimmed[start:]
	if !strings.HasPrefix(token, "/") {
		return 0, "", false
	}
	if len(trimmed) < len(draft) && token != "/" {
		// The name is complete and the draft has moved on to its arguments.
		return 0, "", false
	}
	return start, strings.ToLower(token[1:]), true
}

// slashMatches returns the commands the draft's command token can mean.
func slashMatches(items []slashItem, draft string) (query string, matches []slashItem, typing bool) {
	if len(items) == 0 {
		return "", nil, false
	}
	if _, query, typing = slashSpan(draft); !typing {
		return "", nil, false
	}
	type ranked struct {
		item  slashItem
		score int
	}
	var kept []ranked
	for _, item := range items {
		if score := slashScore(query, item.name); score >= 0 {
			kept = append(kept, ranked{item, score})
		}
	}
	// A name that starts with the query comes first, then one that contains
	// it, then a subsequence. The window's commands lead the list, so ties
	// keep the window command before a skill of the same name.
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].score < kept[j].score })
	// The menu shows the window's commands and the agent's skills as two
	// sections, so the rows are partitioned in the order the sections are
	// drawn: the ranking decides within a section, not across them. The
	// keyboard and the drawn list share this order.
	matches = make([]slashItem, 0, len(kept))
	for _, r := range kept {
		if r.item.run != nil {
			matches = append(matches, r.item)
		}
	}
	for _, r := range kept {
		if r.item.run == nil {
			matches = append(matches, r.item)
		}
	}
	return query, matches, true
}

// slashScore ranks a command name against the typed text: 0 for a prefix, 1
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

// slashCommandAt reports the window command a complete draft starts with and
// the text after it. Only an exact name counts: the composer falls back to
// sending the message whenever the first token is not one of its commands, so
// an agent command such as "/review main" still reaches the agent.
func slashCommandAt(commands []slashItem, draft string) (slashItem, string, bool) {
	if !strings.HasPrefix(draft, "/") {
		return slashItem{}, "", false
	}
	token, args := draft[1:], ""
	if i := strings.IndexFunc(token, unicode.IsSpace); i >= 0 {
		args, token = strings.TrimSpace(token[i:]), token[:i]
	}
	for _, command := range commands {
		if command.run != nil && strings.EqualFold(command.name, token) {
			return command, args, true
		}
	}
	return slashItem{}, "", false
}

// embeddedSlashCommand finds a window command anywhere in a draft: the text
// before it stays as the message it applies to, and the words after it are
// its arguments. Only an exact name counts, like slashCommandAt.
func embeddedSlashCommand(commands []slashItem, draft string) (slashItem, string, string, bool) {
	for start := 0; start < len(draft); {
		for start < len(draft) && unicode.IsSpace(rune(draft[start])) {
			start++
		}
		end := start
		for end < len(draft) && !unicode.IsSpace(rune(draft[end])) {
			end++
		}
		token := draft[start:end]
		if strings.HasPrefix(token, "/") {
			for _, command := range commands {
				if command.run != nil && strings.EqualFold(command.name, token[1:]) {
					args := strings.TrimSpace(draft[end:])
					rest := strings.TrimRight(draft[:start], " \t")
					return command, args, rest, true
				}
			}
		}
		start = end
	}
	return slashItem{}, "", "", false
}

// slashReplace writes a chosen command over the token it was typed as,
// keeping the message text before it. It returns the new draft and the caret
// position just after the command.
func slashReplace(draft string, start int, command string) (string, int) {
	text := draft[:start] + command
	return text, len([]rune(text))
}

// slashRemove deletes a command token from a draft, keeping the message text
// before it.
func slashRemove(draft string, start int) string {
	return strings.TrimRight(draft[:start], " \t")
}

// hoistSkill moves a known skill command to the start of a message: the
// agent's CLI only reads a slash command there. The text around it follows, so
// a skill chosen after a sentence still runs instead of being sent as prose.
func hoistSkill(text string, skills []store.Skill) string {
	if len(skills) == 0 || strings.HasPrefix(strings.TrimSpace(text), "/") {
		return text
	}
	for start := 0; start < len(text); {
		for start < len(text) && unicode.IsSpace(rune(text[start])) {
			start++
		}
		end := start
		for end < len(text) && !unicode.IsSpace(rune(text[end])) {
			end++
		}
		token := text[start:end]
		if strings.HasPrefix(token, "/") {
			for _, skill := range skills {
				if strings.EqualFold(skill.Name, token[1:]) {
					rest := strings.TrimSpace(strings.TrimRight(text[:start], " \t") + " " +
						strings.TrimLeft(text[end:], " \t"))
					if rest == "" {
						return token
					}
					return token + " " + rest
				}
			}
		}
		start = end
	}
	return text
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

// slashMenu draws the command menu for the command being typed in draft,
// hanging from the input it completes. Choosing a skill writes "/name " where
// the token was: the command goes to the agent's CLI as its own, so the skill
// runs with the CLI's rules rather than as pasted text. Choosing a window
// command runs it here and removes its token.
func (a *App) slashMenu(c *ui.Context, anchor ui.Element, agentName string, items []slashItem, draft *string) {
	start, query, typing := slashSpan(*draft)
	_, matches, _ := slashMatches(items, *draft)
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
			ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Padding(5, 8, 2, 8).Children(func() {
				ui.Text(c, "指令与技能").FontSize(9.5).FontWeight(600).TextColor(t.TextMuted).Grow(1)
				ui.Text(c, "↑↓ 选择 · Enter 运行 · Tab 补全").FontSize(9.5).TextColor(t.TextMuted)
			})
			// Two sections: the window's commands run here, the agent's skills
			// are written into the draft for its CLI to run.
			var commands, skills int
			for _, item := range matches {
				if item.run != nil {
					commands++
				} else {
					skills++
				}
			}
			// A machine can report many skills; the list scrolls rather than
			// pushing the panel past the window.
			list := ui.Scroll(c).FillWidth().MaxHeight(320)
			list.Children(func() {
				ui.Column(c).FillWidth().Gap(1).Children(func() {
					section := ""
					for i, item := range matches {
						group := "skill"
						if item.run != nil {
							group = "command"
						}
						if group != section {
							section = group
							label, hint := "技能", "由 agent 执行"
							n := skills
							if group == "command" {
								label, hint, n = "指令", "在窗口内运行", commands
							}
							if agentName != "" && group == "skill" {
								hint += " · " + agentName
							}
							ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Padding(7, 8, 1, 8).Children(func() {
								ui.Text(c, label).FontSize(9.5).FontWeight(600).TextColor(t.TextMuted)
								ui.Text(c, hint).FontSize(9.5).TextColor(t.TextMuted).Grow(1)
								ui.Text(c, strconv.Itoa(n)).FontSize(9.5).TextColor(t.TextMuted)
							})
						}
						row := ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Padding(5, 8).Radius(6)
						switch {
						case i == a.slash.index:
							row.Background(tint(t.Text, 0.055))
						case row.Hovered():
							row.Background(tint(t.Text, 0.035))
						}
						row.Children(func() {
							ui.Text(c, "/"+item.name).FontSize(11.5).FontWeight(600).SingleLine()
							if desc := item.desc; desc != "" {
								ui.Text(c, desc).FontSize(10.5).TextColor(t.TextMuted).
									SingleLine().Grow(1).Tooltip(desc)
							}
						})
						if row.Clicked() {
							a.slash = slashState{}
							a.invalidate()
							if item.run != nil {
								*draft = slashRemove(*draft, start)
							} else {
								cmd := "/" + item.name + " "
								*draft, a.slashCaret = slashReplace(*draft, start, cmd)
								anchor.Focus()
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

// slashKey is the keys the command menu claims while it is open. It reports
// whether it took the key, so Enter runs or inserts the highlighted row
// instead of sending a half-typed command. Tab only completes the name, so it
// cannot start a command that has a side effect by accident. Shift+Enter and
// Ctrl+Enter keep their composer meanings: a newline, and send-and-steer.
func (a *App) slashKey(k ui.TextKey, items []slashItem, draft *string) bool {
	if k.Mods != 0 {
		return false
	}
	start, _, _ := slashSpan(k.Text())
	query, matches, typing := slashMatches(items, k.Text())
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
	case ui.KeyTab:
		// Tab only completes the name. Running is Enter's job, so a command
		// with a side effect — compacting the context, closing the window — is
		// never started by a keystroke meant for completion.
		item := matches[index]
		a.slash = slashState{}
		cmd := "/" + item.name + " "
		text, caret := slashReplace(k.Text(), start, cmd)
		k.SetText(text)
		*draft = text
		a.slashCaret = caret
		return true
	case ui.KeyEnter:
		item := matches[index]
		a.slash = slashState{}
		if item.run != nil {
			text := slashRemove(k.Text(), start)
			k.SetText(text)
			*draft = text
			a.invalidate()
			item.run("")
			return true
		}
		cmd := "/" + item.name + " "
		text, caret := slashReplace(k.Text(), start, cmd)
		k.SetText(text)
		*draft = text
		a.slashCaret = caret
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

// invalidate asks for a frame when the command menu's selection changed
// between frames, as it does on an arrow key.
func (a *App) invalidate() {
	if a.win != nil {
		a.win.Invalidate()
	}
}
