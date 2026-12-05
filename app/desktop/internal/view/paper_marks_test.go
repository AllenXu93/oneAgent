package view

import (
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown/parser"
)

type markedSource struct {
	*fakeSource
	marks source.PaperMarks
}

func (s *markedSource) PaperMarks() source.PaperMarks           { return s.marks }
func (s *markedSource) SetPaperMarks(m source.PaperMarks) error { s.marks = m; return nil }

func TestPaperMarkAndBookmarkFromReadingMenu(t *testing.T) {
	src := &markedSource{fakeSource: newFakeSource(t)}
	src.theme = paperPalette
	src.rows[0].Status = "completed"
	line := "回到这一段继续核对节点"
	src.events["m:a"] = []engine.Event{
		{Type: engine.TypeUser, Turn: 1, TurnID: "test", Text: "记录进度"},
		{Type: engine.TypeAssistant, Turn: 1, TurnID: "test", Text: strings.Repeat("上文。\n\n", 32) + line + "\n\n" + strings.Repeat("下文。\n\n", 32)},
	}
	a := New(src)
	a.chat.FollowEnd = false
	a.scrollToLast = false
	w := ui.NewTester(a.View, 1200, 780)
	locate := func() ui.Rect {
		t.Helper()
		w.Frame()
		r, ok := w.Find(line)
		if !ok {
			t.Fatal("missing paragraph")
		}
		return r
	}
	r := locate()
	if r.Y > 480 {
		w.Scroll(910, 400, 0, r.Y-390)
		w.Frame()
		r = locate()
	}
	if r.Y < 160 || r.Y > 625 {
		t.Fatalf("target offscreen %+v", r)
	}
	x, y := r.X+8, r.Y+r.H/2
	w.Press(r.X+1, y)
	w.Move(r.X+69, y)
	w.Release(r.X+69, y)
	w.Frame()
	w.RightClickAt(x, y)
	w.Frame()
	if err := w.Click("荧光笔标记"); err != nil {
		t.Fatalf("highlight action: %v; %v", err, w.Texts())
	}
	if len(src.marks.Highlights) != 1 || len(a.quotes) != 0 || a.draft != "" {
		t.Fatalf("highlight altered draft or did not persist: %+v", src.marks)
	}
	w.ClickAt(x, y)
	w.RightClickAt(x, y)
	w.Frame()
	if err := w.Click("添加书签"); err != nil {
		t.Fatalf("bookmark: %v", err)
	}
	w.Frame()
	if err := w.Click("保存书签"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	w.ClickAt(350, 180)
	w.Frame()
	if !src.marks.Places["m:a"].Pinned {
		t.Fatalf("missing bookmark: %+v", src.marks)
	}
	a.openSession(src.rows[1].Key)
	if a.selected != src.rows[1].Key {
		t.Fatal("session switch failed")
	}
	w.Frame()
	a.openSession("m:a")
	w.Frame()
	r = locate()
	if r.Y < 30 || r.Y > 630 {
		t.Fatalf("switch did not restore paragraph: %+v", r)
	}
	a = New(src)
	w = ui.NewTester(a.View, 1200, 780)
	w.Frame()
	r = locate()
	if r.Y < 30 || r.Y > 630 {
		t.Fatalf("restart did not restore paragraph: %+v", r)
	}
	w.RightClickAt(r.X+8, r.Y+r.H/2)
	w.Frame()
	if err := w.Click("清除此段高亮"); err != nil {
		t.Fatal(err)
	}
	if len(src.marks.Highlights) != 0 {
		t.Fatal("highlight survived removal")
	}
	w.RightClickAt(r.X+8, r.Y+r.H/2)
	w.Frame()
	if err := w.Click("移除书签"); err != nil {
		t.Fatal(err)
	}
	if src.marks.Places["m:a"].Pinned {
		t.Fatal("bookmark survived removal")
	}
}

func TestPaperHighlightKeepsReferenceLinksAndCode(t *testing.T) {
	a := New(&markedSource{fakeSource: newFakeSource(t)})
	a.theme = paperPalette
	original := "## 阅读位置\n\n看 [报告.md][] 和 `[报告.md][]`。\n\n[报告.md]: /work/report.md"
	var p paperPage
	p.prepare(a, "msg", 0, original)
	rendered := parser.New(parser.Default)
	rendered.Set(p.display)
	var links, codes int
	for i := 1; i < rendered.Len(); i++ {
		for _, n := range rendered.Inlines(i) {
			switch n.Kind {
			case parser.Link:
				links++
				if n.Dest != "/work/report.md" {
					t.Fatal(n.Dest)
				}
			case parser.Code:
				codes++
				if n.Text != "[报告.md][]" {
					t.Fatal(n.Text)
				}
			}
		}
	}
	if links != 1 || codes != 1 || !strings.Contains(p.display, "<mark>") {
		t.Fatal(p.display)
	}
}

func TestPaperSelectionAcrossParagraphsAndBold(t *testing.T) {
	a := New(newFakeSource(t))
	a.theme = paperPalette
	var p paperPage
	p.prepare(a, "msg", 0, "苹果和**梨**。\n\n苹果在桌上。")
	p.paragraphs = map[int]paperParagraph{1: {}, 2: {}}
	sel := []ui.SelectedText{{Text: "苹果和梨。", Start: 2, End: 5}, {Text: "苹果在桌上。", Start: 0, End: 2}}
	r := p.selectedParagraphs(2, sel)
	if len(r) != 4 || r[0].Text != "和" || r[1].Text != "梨" || r[2].Text != "。" || r[3].Text != "苹果" {
		t.Fatalf("%+v", r)
	}
	a.changePaperHighlight(p.key, r, false)
	p.prepare(a, "msg", 0, "苹果和**梨**。\n\n苹果在桌上。")
	if !strings.Contains(p.display, "**<mark>梨</mark>**") {
		t.Fatal(p.display)
	}
}

func TestPaperBookmarkPickerJumpsToChosenParagraph(t *testing.T) {
	src := &markedSource{fakeSource: newFakeSource(t)}
	src.theme = paperPalette
	src.rows[0].Status = "completed"
	first, second := "第一处要核对的节点", "第二处记录验证结果"
	src.events["m:a"] = []engine.Event{
		{Type: engine.TypeUser, Turn: 1, TurnID: "multi", Text: "逐段阅读"},
		{Type: engine.TypeAssistant, Turn: 1, TurnID: "multi", Text: first + "\n\n" + strings.Repeat("中间的段落。\n\n", 42) + second},
	}
	a := New(src)
	a.scrollToLast = false
	w := ui.NewTester(a.View, 1200, 780)
	click := func(s string) {
		t.Helper()
		if err := w.Click(s); err != nil {
			t.Fatal(s, err)
		}
		w.Frame()
	}
	show := func(s string) ui.Rect {
		t.Helper()
		w.Frame()
		r, ok := w.Find(s)
		if !ok {
			t.Fatal(s)
		}
		if r.Y < 170 || r.Y > 585 {
			w.Scroll(930, 370, 0, r.Y-430)
			w.Frame()
			r, _ = w.Find(s)
		}
		return r
	}
	add := func(s, note string) {
		t.Helper()
		r := show(s)
		w.RightClickAt(r.X+8, r.Y+r.H/2)
		w.Frame()
		click("添加书签")
		click("书签备注内容")
		w.Type(note)
		click("保存书签")
		if a.paper.panel.editor.Place.Message != "" {
			t.Fatal("editor still open")
		}
		w.ClickAt(350, 180)
		w.Frame()
	}
	add(first, "检查候选节点")
	add(second, "保留复测依据")
	if list := src.marks.Bookmarks["m:a"]; len(list) != 2 || list[0].Note != "检查候选节点" || list[1].Excerpt != second {
		t.Fatalf("bookmarks %+v", list)
	}
	a = New(src)
	w = ui.NewTester(a.View, 1200, 780)
	w.Frame()
	for _, target := range []struct{ note, excerpt string }{{"检查候选节点", first}, {"保留复测依据", second}} {
		clickAccess(t, w, "书签")
		click("跳转到：" + target.note)
		r, _ := w.Find(target.excerpt)
		if a.paper.panel.open || r.Y < 30 || r.Y > 625 {
			t.Fatalf("jump to %s at %+v, picker open %v", target.note, r, a.paper.panel.open)
		}
	}
	a.openSession(src.rows[1].Key)
	if a.selected != src.rows[1].Key {
		t.Fatal("session switch failed")
	}
	w.Frame()
	clickAccess(t, w, "书签")
	if w.HasText("检查候选节点") || w.HasText("保留复测依据") {
		t.Fatal("another session's bookmarks leaked")
	}
	a.openSession("m:a")
	w.Frame()
	clickAccess(t, w, "书签")
	click("备注")
	click("书签备注内容")
	w.Type("！")
	click("保存书签")
	if len(src.marks.Bookmarks["m:a"]) != 2 || !strings.Contains(src.marks.Bookmarks["m:a"][1].Note, "！") {
		t.Fatalf("edit %+v", src.marks.Bookmarks)
	}
	click("移除")
	if list := src.marks.Bookmarks["m:a"]; len(list) != 1 || list[0].Note != "检查候选节点" {
		t.Fatalf("removal %+v", list)
	}
	if a.draft != "" || len(a.quotes) != 0 {
		t.Fatal("bookmark changed the conversation draft")
	}
}

func TestLegacyPinnedBookmarkIsKeptAlongsideNewOne(t *testing.T) {
	legacy := source.PaperPlace{Row: "old", Message: "old-msg", Block: 1, Pinned: true}
	auto := source.PaperPlace{Row: "auto", Message: "auto-msg"}
	src := &markedSource{fakeSource: newFakeSource(t), marks: source.PaperMarks{Places: map[string]source.PaperPlace{"m:a": legacy, "m:b": auto}}}
	a := New(src)
	if got := a.paper.marks.Bookmarks["m:a"]; len(got) != 1 || got[0].Place != legacy || len(a.paper.marks.Bookmarks["m:b"]) != 0 {
		t.Fatalf("migration %+v", a.paper.marks)
	}
	a.writeBookmark(source.PaperBookmark{Place: source.PaperPlace{Row: "next", Message: "new", Pinned: true}, Note: "新备注"}, false)
	a = New(src)
	if got := a.paper.marks.Bookmarks["m:a"]; len(got) != 2 || got[0].Place != legacy || got[1].Note != "新备注" {
		t.Fatalf("reload %+v", got)
	}
}

func TestBookmarkWithOptionalNoteAcrossAppearances(t *testing.T) {
	themes := []string{defaultPalette, "enconvo-dark", paperPalette}
	for i, theme := range themes {
		t.Run(theme, func(t *testing.T) {
			src := &markedSource{fakeSource: newFakeSource(t)}
			src.theme = theme
			src.rows[0].Status = "completed"
			const excerpt = "保留这一段原文"
			src.events["m:a"] = []engine.Event{
				{Type: engine.TypeUser, Turn: 1, TurnID: "persist", Text: "阅读结果"},
				{Type: engine.TypeAssistant, Turn: 1, TurnID: "persist", Text: excerpt + "\n\n" + strings.Repeat("后续段落。\n\n", 46)},
			}
			a := New(src)
			a.scrollToLast = false
			w := ui.NewTester(a.View, 1200, 780)
			w.Frame()
			click := func(s string) {
				t.Helper()
				if err := w.Click(s); err != nil {
					t.Fatal(err)
				}
				w.Frame()
			}
			r, ok := w.Find(excerpt)
			if !ok {
				t.Fatal("missing paragraph")
			}
			w.RightClickAt(r.X+5, r.Y+r.H/2)
			w.Frame()
			if w.HasText("书签夹在这里") || w.HasText("夹书签并写备注") {
				t.Fatal("duplicate bookmark actions")
			}
			click("添加书签")
			click("保存书签")
			bookmarks := src.marks.Bookmarks["m:a"]
			if len(bookmarks) != 1 || bookmarks[0].Note != "" || bookmarks[0].Excerpt != excerpt || !w.HasText("跳转到："+excerpt) {
				t.Fatalf("blank note bookmarks %+v", bookmarks)
			}
			w.ClickAt(350, 180)
			a.setTheme(themes[(i+1)%len(themes)])
			w.Frame()
			a.chat.ScrollToEnd()
			w.Frame()
			r, _ = w.Find(excerpt)
			if r.H > 0 && r.W > 0 && r.Y >= 30 && r.Y < 625 {
				t.Fatalf("scroll did not move target out of view: %+v", r)
			}
			clickAccess(t, w, "书签")
			click("跳转到：" + excerpt)
			r, _ = w.Find(excerpt)
			if r.H <= 0 || r.W <= 0 || r.Y < 30 || r.Y > 625 {
				t.Fatalf("cross-theme jump missed target %+v", r)
			}
		})
	}
}
