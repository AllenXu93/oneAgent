package view

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

func (a *App) markdownMessage(c *ui.Context, options *markdown.Options, anchor, paperKey string, part int, text string, streaming bool, origins ...model.Session) string {
	box := ui.Column(c).FillWidth().Selectable()
	state := ui.Local(box, "math-copy", func() mathCopyState { return mathCopyState{} })
	click := ui.Local(box, "quote-click", func() annotationSelection { return annotationSelection{} })
	boxID := box.ID()
	var page *paperPage
	renderText := text
	var displayMap []int
	s, hasSession := a.sessionForMarkdownOptions(options)
	if len(origins) == 1 {
		s = origins[0]
		hasSession = s.Key != "" && !s.Remote
	}
	if hasSession && options.LinkMenu == nil {
		a.bindMessageLinks(c, options, s)
	}
	if !streaming {
		page = ui.Local(box, "paper-page", func() paperPage { return paperPage{} })
		var roots []string
		if hasSession {
			roots = a.sessionFileRoots(s)
		}
		page.prepareFor(a, paperKey, part, text, roots)
		renderText = page.display
		displayMap = page.displayMap
	}
	width := box.LayoutBounds().W
	if width <= 0 {
		width = 280
		if !state.measureRequested {
			state.measureRequested = true
			c.Invalidate()
		}
	}
	sanitized := state.prepare(text, renderText, streaming, options, markdownOptionSize(options, c), width, displayMap)
	box.CopyData(func(parts []ui.SelectedText) transfer.Data {
		return transfer.TextData(state.selectionText(parts))
	})
	box.ObserveInput(func(ev ui.InputEvent) {
		if ev.Kind == ui.InputPointerDown {
			*click = annotationSelection{}
			if ev.Button == 1 {
				*click = annotationSelection{boxID: boxID, point: ui.Point{X: ev.X, Y: ev.Y}}
			}
		}
	})
	box.ContextMenu(func(m *ui.Menu) {
		isAssistant := len(origins) > 0
		if page != nil && !isAssistant {
			page.menu(c, m, a, box, *click)
		}
		if selected := strings.TrimSpace(state.selectionText(box.SelectedTexts())); selected != "" {
			if isAssistant {
				if m.Item("引用到助理").Disabled(a.assistant == nil).Chosen() {
					a.assistant.quote(selected)
				}
			} else if m.Item("引用到会话").Disabled(a.inflight[a.selected]).Chosen() {
				a.addQuote(anchor, selected)
				a.annotations.selection = *click
				*click = annotationSelection{}
			}
			m.Separator()
		}
		m.EditItems()
	})
	box.Children(func() {
		previousBlock := options.Block
		options.Block = state.wrapBlock(previousBlock)
		var el ui.Element
		if streaming {
			el = markdown.Stream(c, sanitized.text, options)
		} else {
			display := page.display
			page.display = sanitized.text
			el = page.view(c, a, options)
			page.display = display
		}
		options.Block = previousBlock
		el.FillWidth()
		if a.annotations.open && a.annotations.selection.boxID == boxID && a.annotations.anchor == anchor {
			a.selectionAnnotation(c, box, anchor)
		}
	})
	return strings.TrimSpace(state.selectionText(box.SelectedTexts()))
}

type draftQuote struct {
	Source  string
	Anchor  string
	Text    string
	Comment string
}

type annotationPanel struct {
	open      bool
	anchor    string
	editor    draftQuote
	selection annotationSelection
}

type annotationSelection struct {
	boxID uint64
	point ui.Point
}

func annotationAnchor(v transcriptView, block *model.Block) string {
	turn := v.turn.ID
	if turn == "" {
		turn = v.turn.Started.Format(time.RFC3339Nano)
	}
	index := 0
	for _, item := range v.turn.Blocks {
		if item == block {
			break
		}
		if item.Kind == block.Kind {
			index++
		}
	}
	return fmt.Sprintf("%s\x00%s\x00%s\x00%d", v.detail.Session.Key, turn, block.Kind, index)
}

func (a *App) openAnnotation(anchor, text string) {
	key := anchor + "\x00" + text
	if a.annotations.anchor == anchor && a.annotations.editor.Source == key {
		a.annotations.open = true
		a.annotations.selection = annotationSelection{}
		return
	}
	if i := quoteIndex(a.quotes, key); i >= 0 {
		a.annotations = annotationPanel{open: true, anchor: anchor, editor: a.quotes[i]}
		return
	}
	a.annotations = annotationPanel{open: true, anchor: anchor, editor: draftQuote{Source: key, Anchor: anchor, Text: text}}
}

func (a *App) addQuote(anchor, text string) {
	a.openAnnotation(anchor, text)
	a.quotes = appendQuotes(a.quotes, a.annotations.editor)
}

func (a *App) toggleAnnotationList(anchor string) {
	a.annotations = annotationPanel{open: !a.annotations.open || a.annotations.anchor != anchor, anchor: anchor}
}

func (a *App) messageAnnotations(c *ui.Context, anchor, selected, text string) {
	t := c.Theme()
	sending := a.inflight[a.selected]
	label, target := "评论", strings.TrimSpace(text)
	if selected != "" {
		label, target = "评论选中文本", selected
	}
	if target == "" {
		return
	}
	action := ui.Button(c, label).FontSize(9.5).TextColor(t.TextMuted).
		Padding(2, 3).Radius(4).Background(ui.Color{}).Border(0, ui.Color{}).Disabled(sending)
	if action.Clicked() {
		a.openAnnotation(anchor, target)
	}
	count := 0
	for _, quote := range a.quotes {
		if quote.Anchor == anchor {
			count++
		}
	}
	if count > 0 {
		badge := ui.Button(c, fmt.Sprintf("%d 条评论", count)).FontSize(9.5).TextColor(t.Accent).
			Padding(2, 5).Radius(5)
		if badge.Clicked() {
			a.toggleAnnotationList(anchor)
		}
	}
	if a.annotations.selection.boxID == 0 {
		a.annotationPopover(c, action, anchor, sending, 0)
	}
}

func (a *App) annotationSummary(c *ui.Context, sending bool) {
	if len(a.quotes) == 0 {
		if a.annotations.anchor == "" {
			a.annotations = annotationPanel{}
		}
		return
	}
	button := ui.Button(c, fmt.Sprintf("%d 条注释", len(a.quotes))).AlignSelf(ui.Start).
		FontSize(11).Padding(5, 9).Radius(7)
	if button.Clicked() {
		a.toggleAnnotationList("")
	}
	a.annotationPopover(c, button, "", sending, 0)
}

const (
	annotationPadding         = 10
	annotationGap             = 8
	annotationContentGap      = 7
	annotationFooterHeight    = 34
	annotationPreferredHeight = 368
)

func (a *App) selectionAnnotation(c *ui.Context, box ui.Element, key string) {
	viewport := a.chat.Bounds(c)
	if viewport.H <= 2*annotationGap {
		return
	}
	point := a.annotations.selection.point
	_, y := box.LocalToWindow(point.X, point.Y)
	top, bottom := viewport.Y, viewport.Y+viewport.H
	anchorY := min(max(y, top), bottom)
	marker := ui.Box(c).Absolute().Left(point.X).Top(point.Y+(anchorY-y)).Size(1, 1).IgnoreInput(true)
	above, below := anchorY-top-annotationGap, bottom-anchorY-annotationGap-1
	if below < annotationPreferredHeight && above > below {
		a.annotationPopover(c, marker, key, a.inflight[a.selected], above).
			AttachTo(marker, ui.AnchorTopStart, ui.AnchorBottomStart).Margin(0, 0, annotationGap)
	} else {
		a.annotationPopover(c, marker, key, a.inflight[a.selected], below).Margin(annotationGap, 0, 0)
	}
}

func (a *App) annotationPopover(c *ui.Context, anchor ui.Element, key string, sending bool, availableHeight float32) ui.Element {
	state := &a.annotations
	if !state.open || state.anchor != key {
		return ui.Element{}
	}
	t := c.Theme()
	return ui.PopoverBase(c, anchor, &state.open, func(panel ui.Element) {
		panel.Width(344).Padding(annotationPadding).Gap(annotationContentGap).Radius(10).
			Background(t.Surface).Border(1, t.Border).Shadow(0, 6, 18, 0, ui.RGBA(0, 0, 0, 0.12))
		panel.Children(func() {
			if state.editor.Source != "" {
				panel.Width(388)
				a.annotationEditor(c, sending, availableHeight)
			} else {
				a.annotationList(c, key, sending)
				if a.sendErr != "" {
					ui.Text(c, a.sendErr).FontSize(10).TextColor(t.Danger).FillWidth()
				}
			}
		})
	})
}

func (a *App) annotationEditor(c *ui.Context, sending bool, availableHeight float32) {
	state := &a.annotations
	editor := &state.editor
	t := c.Theme()
	save := func() {
		text := strings.TrimSpace(editor.Text)
		if !state.open || sending || text == "" {
			return
		}
		editor.Text = text
		editor.Comment = strings.TrimSpace(editor.Comment)
		if i := quoteIndex(a.quotes, editor.Source); i >= 0 {
			a.quotes[i] = *editor
		} else {
			a.quotes = append(a.quotes, *editor)
		}
		state.open = false
		state.editor = draftQuote{}
	}
	saveOnEnter := func(k ui.TextKey, value *string) bool {
		if k.Key != ui.KeyEnter || k.Mods != 0 {
			return false
		}
		*value = k.Text()
		save()
		return true
	}
	var fields ui.Element
	if availableHeight > 0 {
		maxFieldsHeight := availableHeight - 2*(annotationPadding+1) - annotationFooterHeight - annotationContentGap
		fields = ui.Scroll(c).MaxHeight(max(1, maxFieldsHeight))
	} else {
		fields = ui.Column(c)
	}
	fields.FillWidth().Gap(annotationContentGap).Children(func() {
		ui.Text(c, "原文片段").FontSize(10).TextColor(t.TextMuted)
		ui.TextArea(c, &editor.Text).Lines(2, 4).FillWidth().Label("编辑原文片段").Disabled(sending).
			OnTextKey(func(k ui.TextKey) bool { return saveOnEnter(k, &editor.Text) })
		ui.Text(c, "评论（可选）").FontSize(10).TextColor(t.TextMuted)
		ui.TextArea(c, &editor.Comment).Lines(2, 4).FillWidth().Label("评论内容").
			Placeholder("添加可选评论…").Disabled(sending).AutoFocus().
			OnTextKey(func(k ui.TextKey) bool { return saveOnEnter(k, &editor.Comment) })
	})
	ui.Row(c).FillWidth().Height(annotationFooterHeight).Shrink(0).Justify(ui.End).Gap(6).Children(func() {
		closeLabel := "取消"
		if quoteIndex(a.quotes, editor.Source) >= 0 {
			closeLabel = "关闭"
		}
		if ui.Button(c, closeLabel).Disabled(sending).Clicked() {
			state.open = false
			state.editor = draftQuote{}
		}
		ready := strings.TrimSpace(editor.Text) != ""
		if ui.PrimaryButton(c, "保存注释").Disabled(sending || !ready).
			Tooltip("Enter 保存 · Shift+Enter 换行").Clicked() {
			save()
		}
	})
}

func (a *App) annotationList(c *ui.Context, anchor string, sending bool) {
	t := c.Theme()
	var remove string
	ui.Scroll(c).FillWidth().MaxHeight(320).Children(func() {
		ui.Column(c).FillWidth().Gap(7).Children(func() {
			for _, quote := range a.quotes {
				if anchor != "" && quote.Anchor != anchor {
					continue
				}
				c.Key(quote.Source)
				ui.Column(c).FillWidth().Padding(8).Gap(5).Radius(7).Background(tint(t.Text, 0.04)).Children(func() {
					ui.Text(c, oneLine(quote.Text, 85)).SingleLine().FillWidth().FontSize(10).
						TextColor(t.TextMuted).Tooltip(quote.Text)
					if quote.Comment != "" {
						ui.Text(c, oneLine(quote.Comment, 100)).SingleLine().FillWidth().FontSize(11).Tooltip(quote.Comment)
					}
					ui.Row(c).FillWidth().Justify(ui.End).Gap(5).Children(func() {
						if ui.Button(c, "编辑").Disabled(sending).Clicked() {
							a.annotations.editor = quote
						}
						if ui.Button(c, "单独发送").Disabled(sending || a.reviews.key == a.selected).Clicked() {
							a.sendAnnotation(quote)
						}
						if ui.Button(c, "移除").Disabled(sending).Clicked() {
							remove = quote.Source
						}
					})
				})
			}
		})
	})
	if remove != "" {
		a.removeQuote(remove)
	}
}

func (a *App) removeQuote(source string) {
	if i := quoteIndex(a.quotes, source); i >= 0 {
		anchor := a.quotes[i].Anchor
		a.quotes = slices.Delete(a.quotes, i, i+1)
		if a.annotations.anchor == anchor && !slices.ContainsFunc(a.quotes, func(quote draftQuote) bool {
			return quote.Anchor == anchor
		}) {
			a.annotations = annotationPanel{}
		}
	}
}

func quoteIndex(quotes []draftQuote, source string) int {
	return slices.IndexFunc(quotes, func(quote draftQuote) bool { return quote.Source == source })
}

func appendQuotes(quotes []draftQuote, more ...draftQuote) []draftQuote {
	for _, quote := range more {
		if quoteIndex(quotes, quote.Source) < 0 {
			quotes = append(quotes, quote)
		}
	}
	return quotes
}

func composeMessage(quotes []draftQuote, text string) string {
	var blocks []string
	hasComment := false
	for _, quote := range quotes {
		block := strings.TrimRight(formatQuote(quote.Text), "\n")
		if block == "" {
			continue
		}
		if comment := strings.TrimSpace(quote.Comment); comment != "" {
			hasComment = true
			block += "\n\n评论：" + comment
		}
		blocks = append(blocks, block)
	}
	text = strings.TrimSpace(text)
	// A command has to start the message for the agent's CLI to read it as
	// one; the quoted context follows it as the material it acts on.
	if strings.HasPrefix(text, "/") && len(blocks) > 0 {
		return text + "\n\n" + strings.Join(blocks, "\n\n")
	}
	if text != "" {
		blocks = append(blocks, text)
	} else if len(blocks) > 0 && !hasComment {
		blocks = append(blocks, "请只处理上面引用的内容。")
	}
	return strings.Join(blocks, "\n\n")
}

// selectedPlain joins the selected parts of a message, in the order they
// were built.
func selectedPlain(parts []ui.SelectedText) string {
	return strings.TrimSpace(selectionText(parts))
}

func selectionText(parts []ui.SelectedText) string {
	var b strings.Builder
	for _, p := range parts {
		runes := []rune(p.Text)
		if p.Start < 0 {
			p.Start = 0
		}
		if p.End > len(runes) {
			p.End = len(runes)
		}
		if p.Start >= p.End {
			continue
		}
		text := string(runes[p.Start:p.End])
		// The Markdown renderer inserts an object and a word joiner for the icon.
		text = strings.ReplaceAll(text, "\uFFFC\u2060", "")
		if p.Start > 0 && runes[p.Start-1] == '\uFFFC' {
			text = strings.TrimPrefix(text, "\u2060")
		}
		if p.End < len(runes) && runes[p.End] == '\u2060' {
			text = strings.TrimSuffix(text, "\uFFFC")
		}
		if text == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(text)
	}
	return b.String()
}

// formatQuote is text as a Markdown block quote, with a blank line after it
// for the message that follows.
func formatQuote(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = "> " + line
	}
	return strings.Join(lines, "\n") + "\n\n"
}
