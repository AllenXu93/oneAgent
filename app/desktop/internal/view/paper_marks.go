package view

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
)

type paperPrefs interface {
	PaperMarks() source.PaperMarks
	SetPaperMarks(source.PaperMarks) error
}

type paperReading struct {
	marks             source.PaperMarks
	revision          uint64
	row, jump, owner  string
	candidate         source.PaperPlace
	candidateExcerpt  string
	panel             paperBookmarkPanel
	pins              map[source.PaperPlace]bool
	promptSections    map[string]map[int]bool
	promptExpanded    map[string]bool
	targetY, distance float32
	viewport          ui.Rect
}

func newPaperReading(src source.Source) paperReading {
	var p paperReading
	if prefs, ok := src.(paperPrefs); ok {
		p.marks = prefs.PaperMarks()
		// Older previews kept a single pinned bookmark in the resume position.
		p.marks.Bookmarks = maps.Clone(p.marks.Bookmarks)
		if p.marks.Bookmarks == nil {
			p.marks.Bookmarks = map[string][]source.PaperBookmark{}
		}
		for session, place := range p.marks.Places {
			if place.Pinned && place.Message != "" && len(p.marks.Bookmarks[session]) == 0 {
				p.marks.Bookmarks[session] = []source.PaperBookmark{{Place: place}}
			}
		}
	}
	return p
}

func (a *App) savePaper(m source.PaperMarks) bool {
	if p, ok := a.src.(paperPrefs); ok {
		if err := p.SetPaperMarks(m); err != nil {
			a.uiErr = "保存阅读标记失败：" + err.Error()
			return false
		}
	}
	a.paper.marks = m
	a.paper.pins = nil
	return true
}

func (a *App) setPaperPlace(key string, place source.PaperPlace) bool {
	m := a.paper.marks
	if m.Places[key] == place {
		return true
	}
	m.Places = maps.Clone(m.Places)
	if m.Places == nil {
		m.Places = map[string]source.PaperPlace{}
	}
	if place.Message == "" {
		delete(m.Places, key)
	} else {
		m.Places[key] = place
	}
	return a.savePaper(m)
}

func (a *App) rememberPaperPlace() {
	p := &a.paper
	if a.theme == paperPalette && p.owner == a.selected && p.candidate.Message != "" && !p.marks.Places[p.owner].Pinned {
		a.setPaperPlace(p.owner, p.candidate)
	}
}

func paperRow(key any) string { return fmt.Sprintf("%#v", key) }

func (a *App) beginPaperList(c *ui.Context, count int, key func(int) any, feedKey string) {
	p := &a.paper
	if p.owner != a.selected || p.pins == nil {
		p.pins = make(map[source.PaperPlace]bool, len(p.marks.Bookmarks[a.selected]))
		for _, b := range p.marks.Bookmarks[a.selected] {
			p.pins[b.Place] = true
		}
	}
	p.owner = a.selected
	p.candidate = source.PaperPlace{}
	p.viewport = a.chat.Bounds(c)
	p.targetY = p.viewport.Y + min(70, p.viewport.H/4)
	p.distance = math.MaxFloat32
	if p.jump == "" || p.jump != a.selected || count == 0 {
		return
	}
	target := p.marks.Places[p.jump]
	for i := 0; i < count; i++ {
		if paperRow(key(i)) == target.Row {
			a.chat.FollowEnd = false
			a.chat.ScrollTo(i, ui.Start)
			// Resolving the paragraph is deferred to the visible row's build.
			return
		}
	}
	if feed := a.conversationFeed; feed != nil && feedKey == feed.key && (feed.loading || feed.summaryPending) {
		return
	}
	if feed := a.conversationFeed; feed != nil && feedKey == feed.key && feed.earlierAvailable() && feed.loadError == "" {
		if src, ok := a.src.(windowFollower); ok {
			if !feed.paging {
				a.loadEarlier(src, feed)
			}
			return
		}
	}
	p.jump = ""
	c.Toast("当前会话中找不到书签所在的轮次")
}

type paperParagraph struct {
	place  source.PaperPlace
	bounds ui.Rect
}

type paperPage struct {
	key, original, display string
	doc                    *parser.Document
	revision               uint64
	decorates              bool
	rootsKey               string
	fileChecks             map[string]fileCheck
	displayMap             []int
	paragraphs             map[int]paperParagraph
	fingerprints           map[int]string
	excerpts               map[int]string
	headingAliases         map[string]string
}

type fileCheck struct{ exists, dir bool }

// Recheck only the paths this page consulted, including negative results.
// A file appearing in another message must not rebuild the entire transcript.
func (p *paperPage) filesUnchanged(a *App) bool {
	for path, prev := range p.fileChecks {
		exists, dir := a.localFileStat(path)
		if prev.exists != exists || prev.dir != dir {
			return false
		}
	}
	return true
}

func (p *paperPage) prepare(a *App, anchor string, part int, text string) {
	p.prepareFor(a, anchor, part, text, nil)
}

func (p *paperPage) prepareFor(a *App, anchor string, part int, text string, roots []string) {
	key := fmt.Sprintf("%s\x00%d", anchor, part)
	decorates := a.theme == paperPalette
	rootsKey := strings.Join(roots, "\x00")
	if p.doc != nil && p.decorates == decorates && p.rootsKey == rootsKey && p.key == key && p.original == text && p.revision == a.paper.revision && p.filesUnchanged(a) {
		return
	}
	if p.doc == nil {
		p.doc = parser.New(parser.Default)
	}
	p.doc.Set(text)
	p.key, p.original, p.revision, p.rootsKey = key, text, a.paper.revision, rootsKey
	p.paragraphs = make(map[int]paperParagraph)
	p.fingerprints = make(map[int]string)
	p.excerpts = make(map[int]string)
	p.decorates = decorates
	var userHighlights []source.PaperRange
	if decorates {
		for _, r := range a.paper.marks.Highlights[key] {
			if r.Start >= 0 && r.End <= len(text) && r.Start < r.End && text[r.Start:r.End] == r.Text {
				userHighlights = append(userHighlights, r)
			}
		}
	}
	for i := 1; i < p.doc.Len(); i++ {
		b := p.doc.Block(i)
		if b.Kind == parser.Paragraph || b.Kind == parser.Heading {
			sum := sha256.Sum256([]byte(text[b.Start:b.End]))
			p.fingerprints[i] = fmt.Sprintf("%x", sum[:8])
			p.excerpts[i] = oneLine(parser.PlainText(p.doc.Inlines(i)), 96)
		}
	}
	clear(p.fileChecks)
	lookup := fileLookup(func(path string) (bool, bool) {
		exists, dir := a.localFileStat(path)
		if p.fileChecks == nil {
			p.fileChecks = make(map[string]fileCheck)
		}
		p.fileChecks[path] = fileCheck{exists, dir}
		return exists, dir
	})
	p.display, p.displayMap = lookup.buildPaperDisplay(text, p.doc, roots, decorates, userHighlights)
	p.headingAliases = nil
	if p.display != text && strings.Contains(p.display, "<mark>") {
		var marked *parser.Document
		for i := 1; i < p.doc.Len(); i++ {
			b := p.doc.Block(i)
			if b.Kind != parser.Heading {
				continue
			}
			if marked == nil {
				marked = parser.New(parser.Default)
				marked.Set(p.display)
			}
			if i >= marked.Len() || marked.Block(i).Kind != parser.Heading {
				continue
			}
			origSlug := markdown.Slug(parser.PlainText(p.doc.Inlines(i)))
			nextSlug := markdown.Slug(parser.PlainText(marked.Inlines(i)))
			if origSlug != nextSlug {
				if p.headingAliases == nil {
					p.headingAliases = map[string]string{}
				}
				p.headingAliases[origSlug] = nextSlug
			}
		}
	}
}

func (p *paperPage) view(c *ui.Context, a *App, o *markdown.Options) ui.Element {
	previous := o.Block
	o.Block = func(c *ui.Context, d *parser.Document, i int) bool {
		if previous != nil && previous(c, d, i) {
			return true
		}
		print, ok := p.fingerprints[i]
		if !ok {
			return false
		}
		tag := ui.Box(c).Absolute().Left(0).Top(0).Right(0).Bottom(0).IgnoreInput(true)
		place := source.PaperPlace{Row: a.paper.row, Message: p.key, Block: i, Fingerprint: print}
		rect := tag.Bounds()
		p.paragraphs[i] = paperParagraph{place, rect}
		read := &a.paper
		if rect.H > 0 && rect.Y+rect.H > read.viewport.Y && rect.Y < read.viewport.Y+read.viewport.H {
			distance := max(rect.Y-read.targetY, read.targetY-(rect.Y+rect.H), 0)
			if distance < read.distance {
				read.distance = distance
				read.candidate = place
				read.candidateExcerpt = p.excerpts[i]
			}
		}
		saved := read.marks.Places[a.selected]
		place.Pinned = saved.Pinned
		active := saved == place
		place.Pinned = true
		if read.pins[place] || (active && a.theme == paperPalette) {
			color := c.Theme().Accent
			if a.theme == paperPalette {
				color = ui.Hex("#C46676")
			}
			ui.Box(c).Absolute().Left(-10).Top(2).Width(4).Height(15).Radius(2).Background(color).IgnoreInput(true)
		}
		if active && read.jump == a.selected {
			tag.ScrollIntoView(ui.ScrollIntoViewOptions{Block: ui.ScrollStart})
			read.jump = ""
		}
		return false
	}
	defer func() { o.Block = previous }()
	original := o.Anchor
	if alias := p.headingAliases[strings.TrimPrefix(original, "#")]; original != "" && alias != "" {
		o.Anchor = alias
		defer func() {
			if o.Anchor == alias {
				o.Anchor = original
			}
		}()
	}
	return markdown.View(c, p.display, o)
}

func (p *paperPage) menu(c *ui.Context, m *ui.Menu, a *App, box ui.Element, click annotationSelection) {
	if click.boxID != box.ID() {
		return
	}
	x, y := box.LocalToWindow(click.point.X, click.point.Y)
	var para paperParagraph
	for _, v := range p.paragraphs {
		r := v.bounds
		if x >= r.X && x < r.X+r.W && y >= r.Y && y < r.Y+r.H {
			para = v
			break
		}
	}
	if para.place.Message == "" {
		return
	}
	place := para.place
	place.Pinned = true
	a.bookmarkMenu(c, m, source.PaperBookmark{Place: place, Excerpt: p.excerpts[place.Block]})

	if a.theme != paperPalette {
		m.Separator()
		return
	}
	selection := box.SelectedTexts()
	strokes := p.selectedParagraphs(para.place.Block, selection)
	if len(strokes) > 0 {
		if m.Item("荧光笔标记").Chosen() {
			a.changePaperHighlight(p.key, strokes, false)
		}
	}
	block := p.doc.Block(para.place.Block)
	var existing []source.PaperRange
	for _, r := range a.paper.marks.Highlights[p.key] {
		if r.Start >= block.Start && r.End <= block.End {
			existing = append(existing, r)
		}
	}
	if len(existing) > 0 && m.Item("清除此段高亮").Chosen() {
		a.changePaperHighlight(p.key, existing, true)
	}
	m.Separator()
}

// Match the entire selection against consecutive visible paragraphs. When
// identical paragraphs admit multiple matches, leave the source untouched.
func (p *paperPage) selectedParagraphs(clicked int, sel []ui.SelectedText) []source.PaperRange {
	if len(sel) == 1 {
		return p.selectionStrokes(clicked, sel[0])
	}
	if len(sel) == 0 {
		return nil
	}
	indices := slices.Sorted(maps.Keys(p.paragraphs))
	pivot, ok := slices.BinarySearch(indices, clicked)
	if !ok {
		return nil
	}
	var found []source.PaperRange
	for start := max(0, pivot-len(sel)+1); start <= pivot && start+len(sel) <= len(indices); start++ {
		var candidate []source.PaperRange
		for j, part := range sel {
			r := p.selectionStrokes(indices[start+j], part)
			if len(r) == 0 {
				candidate = nil
				break
			}
			candidate = append(candidate, r...)
		}
		if len(candidate) > 0 {
			if found != nil {
				return nil
			}
			found = candidate
		}
	}
	return found
}

func (p *paperPage) selectionStrokes(block int, s ui.SelectedText) []source.PaperRange {
	in := p.doc.Inlines(block)
	if parser.PlainText(in) != s.Text || s.Start < 0 || s.Start >= s.End {
		return nil
	}
	var ranges []source.PaperRange
	offset := 0
	for _, n := range in {
		switch n.Kind {
		case parser.SoftBreak, parser.LineBreak:
			offset++
			continue
		case parser.Text, parser.Code, parser.Mention, parser.Reference, parser.Math, parser.HTML:
		default:
			continue
		}
		r := []rune(n.Text)
		start, end := max(0, s.Start-offset), min(len(r), s.End-offset)
		offset += len(r)
		if end <= start {
			continue
		}
		if n.Kind != parser.Text || p.original[n.Start:n.End] != n.Text {
			return nil
		}
		from := n.Start + len(string(r[:start]))
		to := from + len(string(r[start:end]))
		ranges = append(ranges, source.PaperRange{Start: from, End: to, Text: p.original[from:to]})
	}
	return ranges
}

func (a *App) changePaperHighlight(key string, strokes []source.PaperRange, remove bool) {
	m := a.paper.marks
	old := m.Highlights[key]
	next := slices.Clone(old)
	if remove {
		next = slices.DeleteFunc(next, func(r source.PaperRange) bool { return slices.Contains(strokes, r) })
	} else {
		for _, r := range strokes {
			if !slices.Contains(next, r) {
				next = append(next, r)
			}
		}
	}
	if slices.Equal(old, next) {
		return
	}
	m.Highlights = maps.Clone(m.Highlights)
	if m.Highlights == nil {
		m.Highlights = map[string][]source.PaperRange{}
	}
	if len(next) == 0 {
		delete(m.Highlights, key)
	} else {
		m.Highlights[key] = next
	}
	if a.savePaper(m) {
		a.paper.revision++
	}
}
