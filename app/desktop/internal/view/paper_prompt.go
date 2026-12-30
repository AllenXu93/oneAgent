package view

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

type paperPromptKind int

const (
	paperPromptNote paperPromptKind = iota
	paperPromptLong
	paperPromptSplit
)

type paperPromptSection struct {
	group   string
	title   string
	preview string
	body    string
}

type paperPromptLayout struct {
	kind     paperPromptKind
	lead     string
	sections []paperPromptSection
	lines    int
}

const (
	paperNoteMaxRunes      = 220
	paperNoteMaxLines      = 7
	paperSplitMinRunes     = 160
	paperSplitMinLines     = 8
	paperLongCollapseRunes = 360
	paperLongCollapseLines = 10
	paperLongPreviewLines  = 5
)

func analyzePaperPrompt(body string, forceNote bool) paperPromptLayout {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return paperPromptLayout{kind: paperPromptNote, lead: body}
	}
	rawLines := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n")
	lineCount := len(rawLines)
	runeCount := utf8.RuneCountInString(trimmed)
	if forceNote {
		return paperPromptLayout{kind: paperPromptNote, lead: body, lines: lineCount}
	}
	if runeCount >= paperSplitMinRunes || lineCount >= paperSplitMinLines {
		if lead, sections := splitPromptSections(rawLines); len(sections) >= 2 {
			return paperPromptLayout{
				kind:     paperPromptSplit,
				lead:     lead,
				sections: sections,
				lines:    lineCount,
			}
		}
	}
	if runeCount > paperNoteMaxRunes || lineCount > paperNoteMaxLines {
		return paperPromptLayout{kind: paperPromptLong, lead: body, lines: lineCount}
	}
	return paperPromptLayout{kind: paperPromptNote, lead: body, lines: lineCount}
}

func splitPromptSections(lines []string) (string, []paperPromptSection) {
	type rawSection struct {
		title string
		lines []string
	}
	var lead []string
	var raw []rawSection
	inFence := false
	fenceChar := byte(0)

	for i, line := range lines {
		trim := strings.TrimSpace(line)
		if fence := fenceDelimiter(trim); fence != 0 {
			if !inFence {
				inFence, fenceChar = true, fence
			} else if fence == fenceChar {
				inFence, fenceChar = false, 0
			}
			if len(raw) == 0 {
				lead = append(lead, line)
			} else {
				raw[len(raw)-1].lines = append(raw[len(raw)-1].lines, line)
			}
			continue
		}
		if !inFence {
			if title, ok := parsePromptSectionTitle(line, nextNonEmptyLine(lines, i+1)); ok {
				raw = append(raw, rawSection{title: title})
				continue
			}
		}
		if len(raw) == 0 {
			lead = append(lead, line)
		} else {
			raw[len(raw)-1].lines = append(raw[len(raw)-1].lines, line)
		}
	}

	var sections []paperPromptSection
	pendingGroup := ""
	for _, sec := range raw {
		body := strings.TrimSpace(strings.Join(sec.lines, "\n"))
		if body == "" {
			if pendingGroup == "" {
				pendingGroup = sec.title
			}
			continue
		}
		sections = append(sections, paperPromptSection{
			group:   pendingGroup,
			title:   sec.title,
			preview: promptSectionPreview(body),
			body:    body,
		})
		pendingGroup = ""
	}
	if len(sections) < 2 {
		return "", nil
	}
	return strings.TrimSpace(strings.Join(lead, "\n")), sections
}

func fenceDelimiter(trimmed string) byte {
	if strings.HasPrefix(trimmed, "```") {
		return '`'
	}
	if strings.HasPrefix(trimmed, "~~~") {
		return '~'
	}
	return 0
}

func nextNonEmptyLine(lines []string, from int) string {
	for i := from; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) != "" {
			return lines[i]
		}
	}
	return ""
}

func parsePromptSectionTitle(line, next string) (string, bool) {
	if line == "" || line[0] == ' ' || line[0] == '\t' {
		return "", false
	}
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return "", false
	}
	// Markdown ATX headings: # .. ####
	if trimmed[0] == '#' {
		level := 0
		for level < len(trimmed) && trimmed[level] == '#' {
			level++
		}
		if level >= 1 && level <= 4 && level < len(trimmed) && (trimmed[level] == ' ' || trimmed[level] == '\t') {
			title := cleanSectionTitle(trimmed[level:])
			if title != "" && utf8.RuneCountInString(title) <= 60 {
				return title, true
			}
		}
		return "", false
	}
	// Standalone bold line: **Title**
	if strings.HasPrefix(trimmed, "**") && strings.HasSuffix(trimmed, "**") && len(trimmed) > 4 {
		inner := strings.TrimSpace(trimmed[2 : len(trimmed)-2])
		if inner != "" && !strings.Contains(inner, "**") && utf8.RuneCountInString(inner) <= 50 && !endsLikeSentence(inner) {
			return inner, true
		}
	}
	// Bare Chinese or numbered section heading followed by body content.
	if isNumberedSectionHeading(trimmed) && utf8.RuneCountInString(trimmed) <= 50 && !endsLikeSentence(trimmed) {
		nextTrim := strings.TrimSpace(next)
		// Avoid splitting a flat 1-line-per-item numbered list with no sub-content.
		if nextTrim != "" && !isNumberedSectionHeading(nextTrim) {
			return cleanSectionTitle(trimmed), true
		}
	}
	return "", false
}

func isNumberedSectionHeading(s string) bool {
	// Match "1、...", "2、...", "一、...", "二、...", "Step 1..."
	if idx := strings.Index(s, "、"); idx > 0 && idx <= 6 {
		prefix := s[:idx]
		rest := strings.TrimSpace(s[idx+len("、"):])
		if rest != "" && (allDigits(prefix) || isChineseNumeral(prefix)) {
			return true
		}
	}
	return false
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func isChineseNumeral(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		switch r {
		case '一', '二', '三', '四', '五', '六', '七', '八', '九', '十':
		default:
			return false
		}
	}
	return true
}

func endsLikeSentence(s string) bool {
	r, _ := utf8.DecodeLastRuneInString(s)
	switch r {
	case '.', '。', ';', '；', ',', '，':
		return true
	}
	return false
}

func cleanSectionTitle(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimRight(s, "# ")
	if strings.HasPrefix(s, "**") && strings.HasSuffix(s, "**") && len(s) > 4 {
		s = strings.TrimSpace(s[2 : len(s)-2])
	}
	return strings.TrimSpace(s)
}

func promptSectionPreview(body string) string {
	for _, line := range strings.Split(body, "\n") {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "```") || strings.HasPrefix(s, "~~~") {
			continue
		}
		for _, prefix := range []string{"- ", "* ", "• ", "+ ", "> "} {
			s = strings.TrimPrefix(s, prefix)
		}
		s = strings.TrimSpace(s)
		s = strings.ReplaceAll(s, "**", "")
		s = strings.ReplaceAll(s, "`", "")
		s = strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) {
				return ' '
			}
			return r
		}, s)
		s = strings.Join(strings.Fields(s), " ")
		if s == "" {
			continue
		}
		return oneLine(s, 56)
	}
	return ""
}

func (a *App) paperPromptSectionOpen(anchor string, index int) bool {
	if a.paper.promptSections == nil {
		return false
	}
	return a.paper.promptSections[anchor][index]
}

func (a *App) togglePaperPromptSection(anchor string, index int) {
	if a.paper.promptSections == nil {
		a.paper.promptSections = map[string]map[int]bool{}
	}
	if a.paper.promptSections[anchor] == nil {
		a.paper.promptSections[anchor] = map[int]bool{}
	}
	a.paper.promptSections[anchor][index] = !a.paper.promptSections[anchor][index]
}

func (a *App) setAllPaperPromptSections(anchor string, count int, open bool) {
	if a.paper.promptSections == nil {
		a.paper.promptSections = map[string]map[int]bool{}
	}
	if !open {
		delete(a.paper.promptSections, anchor)
		return
	}
	m := make(map[int]bool, count)
	for i := 0; i < count; i++ {
		m[i] = true
	}
	a.paper.promptSections[anchor] = m
}

func (a *App) allPaperPromptSectionsOpen(anchor string, count int) bool {
	if count == 0 || a.paper.promptSections == nil {
		return false
	}
	m := a.paper.promptSections[anchor]
	if len(m) < count {
		return false
	}
	for i := 0; i < count; i++ {
		if !m[i] {
			return false
		}
	}
	return true
}

func (a *App) paperPromptLongOpen(anchor string) bool {
	return a.paper.promptExpanded != nil && a.paper.promptExpanded[anchor]
}

func (a *App) togglePaperPromptLong(anchor string) {
	if a.paper.promptExpanded == nil {
		a.paper.promptExpanded = map[string]bool{}
	}
	a.paper.promptExpanded[anchor] = !a.paper.promptExpanded[anchor]
}

func (a *App) paperUserBlock(c *ui.Context, v transcriptView, b *model.Block, body string, images, files []string, parts []engine.MessagePart) string {
	t := c.Theme()
	colors := a.colors(c)
	hasNonTextParts := false
	for _, p := range parts {
		if p.Type != "text" {
			hasNonTextParts = true
			break
		}
	}
	layout := analyzePaperPrompt(body, v.paperPromptWidth || b.Streaming || hasNonTextParts)
	anchor := annotationAnchor(v, b)

	switch layout.kind {
	case paperPromptSplit:
		return a.paperPromptSplitView(c, v, b, anchor, layout, images, files)
	case paperPromptLong:
		return a.paperPromptLongView(c, v, b, anchor, layout, body, images, files, parts)
	default:
		var selected string
		ui.Row(c).FillWidth().Justify(ui.Start).Children(func() {
			sheet := ui.Column(c).MaxWidthPercent(72).Background(ui.Transparent).
				Padding(13, 17, 12, 16).Radius(12).Gap(6)
			if v.paperPromptWidth {
				sheet.FillWidth().MaxWidthPercent(100).Padding(16, 17, 12, 14)
			}
			sheet.Children(func() {
				ui.Box(c).Absolute().Top(3).Left(4).Bottom(-3).Right(4).Radius(15).
					Background(colors.paperBack).Rotate(-1.8).ZIndex(-2).IgnoreInput(true)
				ui.Box(c).Absolute().Top(0).Left(0).Bottom(0).Right(0).Radius(15).
					Background(colors.bubble).Rotate(-0.8).Shadow(0, 5, 12, -4, colors.paperShadow).ZIndex(-1).IgnoreInput(true)
				ui.Text(c, "你的提问").FontSize(11).TextColor(t.TextMuted)
				a.renderPromptAttachments(c, v, b, images, files, len(parts) == 0)
				selected = a.markdownParts(c, v, b, body, parts, false)
			})
		})
		return selected
	}
}

func (a *App) renderPromptAttachments(c *ui.Context, v transcriptView, b *model.Block, images, files []string, showImages bool) {
	t := c.Theme()
	if showImages && len(images) > 0 {
		a.messageImagesFrom(c, v.detail.Session, images, b.Streaming)
	}
	if len(files) > 0 {
		ui.Row(c).FillWidth().Wrap().Gap(6).Children(func() {
			for _, ref := range files {
				path, line := splitFileLine(ref)
				file := ui.Text(c, filepath.Base(path)).FontSize(12).
					TextColor(t.Text).Padding(3, 8).Radius(6).
					Background(t.SurfaceHover).Tooltip(ref)
				file.ContextMenu(func(m *ui.Menu) { a.messageFileMenu(c, m, v.detail.Session, "", path, line) })
				if file.Clicked() {
					a.openSessionFileAtLine(v.detail.Session, path, line)
				}
			}
		})
	}
}

// paperPromptSplitView renders Option B: a compact lead note card on top,
// followed by an aligned stack of straight collapsible section cards.
func (a *App) paperPromptSplitView(c *ui.Context, v transcriptView, b *model.Block, anchor string, layout paperPromptLayout, images, files []string) string {
	t := c.Theme()
	colors := a.colors(c)
	var selectedParts []string
	allOpen := a.allPaperPromptSectionsOpen(anchor, len(layout.sections))

	ui.Column(c).FillWidth().Gap(7).Children(func() {
		// Lead card: subtle -0.5° stationery feel when concise, straight when tall.
		leadShort := utf8.RuneCountInString(layout.lead) <= 180 && strings.Count(layout.lead, "\n") <= 3
		leadCard := ui.Column(c).FillWidth().Background(ui.Transparent).Padding(14, 19, 14, 19).Gap(7)
		leadCard.Children(func() {
			bg := ui.Box(c).Absolute().Top(0).Left(0).Bottom(0).Right(0).Radius(14).
				Background(colors.bubble).Border(1, colors.border).
				Shadow(0, 4, 12, -5, colors.paperShadow).ZIndex(-1).IgnoreInput(true)
			if leadShort {
				bg.Rotate(-0.5)
			}
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
				ui.Text(c, "你的提问").FontSize(11).TextColor(t.TextMuted).
					Padding(2, 8).Radius(6).Background(colors.hover)
				ui.Spacer(c)
				toggleLabel := fmt.Sprintf("展开全部 · %d 节", len(layout.sections))
				if allOpen {
					toggleLabel = "全部收起"
				}
				toggle := ui.Row(c).AlignItems(ui.Center).Gap(4).Padding(2, 8).Radius(6)
				if toggle.Hovered() {
					toggle.Background(colors.hover)
				}
				toggle.Children(func() {
					ui.Text(c, toggleLabel).FontSize(11).TextColor(t.TextMuted)
					arrow := chevronRightMark
					if allOpen {
						arrow = chevronDownMark
					}
					ui.Icon(c, arrow).Size(7, 7).TextColor(t.TextMuted)
				})
				if toggle.Clicked() {
					a.setAllPaperPromptSections(anchor, len(layout.sections), !allOpen)
				}
			})
			a.renderPromptAttachments(c, v, b, images, files, true)
			if layout.lead != "" {
				if sel := a.markdownMessage(c, v.md, anchor, anchor, 0, layout.lead, false); sel != "" {
					selectedParts = append(selectedParts, sel)
				}
			}
		})

		// Collapsible folder-tab section cards.
		ui.Column(c).FillWidth().Gap(6).Children(func() {
			for i, sec := range layout.sections {
				if sec.group != "" {
					ui.Text(c, sec.group).FontSize(11).FontWeight(600).TextColor(t.TextMuted).
						Padding(4, 6, 0, 6)
				}
				open := a.paperPromptSectionOpen(anchor, i)
				if open {
					card := ui.Column(c).FillWidth().Radius(12).Background(colors.bubble).
						Border(1, colors.border).Shadow(0, 3, 10, -5, colors.paperShadow)
					card.Children(func() {
						ui.Box(c).Absolute().Left(0).Top(8).Bottom(8).Width(3).Radius(2).
							Background(paperLight.fileInk).IgnoreInput(true)
						hdr := ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Padding(11, 18, 7, 18)
						if hdr.Hovered() {
							hdr.Background(tint(t.Text, 0.03))
						}
						hdr.Children(func() {
							ui.Text(c, sec.title).FontSize(13.5).FontWeight(600).TextColor(t.Text).
								Grow(1).MinWidth(0)
							ui.Icon(c, chevronDownMark).Size(8, 8).TextColor(t.TextMuted).Shrink(0)
						})
						if hdr.Clicked() {
							a.togglePaperPromptSection(anchor, i)
						}
						ui.Column(c).FillWidth().Padding(0, 18, 13, 18).Children(func() {
							if sel := a.markdownMessage(c, v.md, anchor, anchor, i+1, sec.body, false); sel != "" {
								selectedParts = append(selectedParts, sel)
							}
						})
					})
				} else {
					row := ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).
						Padding(10, 18).Radius(11).Background(colors.bubble).
						Border(1, colors.border).Shadow(0, 2, 7, -4, colors.paperShadow)
					if row.Hovered() {
						row.Background(colors.hover)
					}
					row.Children(func() {
						ui.Text(c, sec.title).FontSize(13).FontWeight(600).TextColor(t.Text).Shrink(0)
						if sec.preview != "" {
							ui.Text(c, sec.preview).FontSize(12).TextColor(t.TextMuted).
								SingleLine().Grow(1).MinWidth(0)
						} else {
							ui.Spacer(c)
						}
						ui.Icon(c, chevronRightMark).Size(8, 8).TextColor(t.TextMuted).Shrink(0)
					})
					if row.Clicked() {
						a.togglePaperPromptSection(anchor, i)
					}
				}
			}
		})
	})

	return strings.Join(selectedParts, "\n")
}

// paperPromptLongView renders a long unstructured prompt on a straight
// stationery card with generous padding and optional folding so text never clips.
func (a *App) paperPromptLongView(c *ui.Context, v transcriptView, b *model.Block, anchor string, layout paperPromptLayout, body string, images, files []string, parts []engine.MessagePart) string {
	t := c.Theme()
	colors := a.colors(c)
	collapsible := len(parts) == 0 && (layout.lines > paperLongCollapseLines || utf8.RuneCountInString(body) > paperLongCollapseRunes)
	open := !collapsible || a.paperPromptLongOpen(anchor)
	var selected string

	card := ui.Column(c).FillWidth().Radius(14).Background(colors.bubble).
		Border(1, colors.border).Padding(14, 19, 13, 19).Gap(7).
		Shadow(0, 4, 12, -5, colors.paperShadow)
	card.Children(func() {
		ui.Box(c).Absolute().Left(0).Top(10).Bottom(10).Width(3).Radius(2).
			Background(paperLight.fileInk).IgnoreInput(true)
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Text(c, "你的提问").FontSize(11).TextColor(t.TextMuted).
				Padding(2, 8).Radius(6).Background(colors.hover)
			ui.Spacer(c)
			if collapsible {
				label := fmt.Sprintf("展开全文 · %d 行", layout.lines)
				arrow := chevronRightMark
				if open {
					label = "收起"
					arrow = chevronDownMark
				}
				toggle := ui.Row(c).AlignItems(ui.Center).Gap(4).Padding(2, 8).Radius(6)
				if toggle.Hovered() {
					toggle.Background(colors.hover)
				}
				toggle.Children(func() {
					ui.Text(c, label).FontSize(11).TextColor(t.TextMuted)
					ui.Icon(c, arrow).Size(7, 7).TextColor(t.TextMuted)
				})
				if toggle.Clicked() {
					a.togglePaperPromptLong(anchor)
				}
			}
		})
		a.renderPromptAttachments(c, v, b, images, files, len(parts) == 0)
		if open {
			selected = a.markdownParts(c, v, b, body, parts, false)
		} else {
			preview := truncatePromptLines(body, paperLongPreviewLines)
			selected = a.markdownMessage(c, v.md, anchor, anchor, 0, preview, false)
		}
	})
	return selected
}

func truncatePromptLines(body string, maxLines int) string {
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(body), "\r\n", "\n"), "\n")
	if len(lines) <= maxLines {
		if utf8.RuneCountInString(body) > paperLongCollapseRunes {
			runes := []rune(strings.TrimSpace(body))
			return strings.TrimSpace(string(runes[:min(240, len(runes))])) + "…"
		}
		return body
	}
	return strings.TrimSpace(strings.Join(lines[:maxLines], "\n")) + "\n…"
}
