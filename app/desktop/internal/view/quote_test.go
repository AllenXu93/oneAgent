package view

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

func TestFormatQuote(t *testing.T) {
	got := formatQuote("先选 Cluster\n再选 Pod")
	want := "> 先选 Cluster\n> 再选 Pod\n\n"
	if got != want {
		t.Fatalf("quote = %q, want %q", got, want)
	}
	if formatQuote("  \n") != "" {
		t.Fatal("blank selection should not become a quote")
	}
}

func TestSelectedPlainJoinsParts(t *testing.T) {
	parts := []ui.SelectedText{
		{Text: "abcdef", Start: 1, End: 3},
		{Text: "流程图", Start: 0, End: 2},
	}
	if got := selectedPlain(parts); got != "bc\n流程" {
		t.Fatalf("selected = %q", got)
	}
}

func TestComposeAnnotationsKeepsEachCommentWithItsQuote(t *testing.T) {
	quotes := []draftQuote{
		{Source: "a", Text: "先选 Cluster", Comment: "哪个环境？"},
		{Source: "b", Text: "再选 Pod\n查看状态", Comment: "关心哪种状态？"},
	}
	want := "> 先选 Cluster\n\n评论：哪个环境？\n\n> 再选 Pod\n> 查看状态\n\n评论：关心哪种状态？"
	if got := composeMessage(quotes, ""); got != want {
		t.Fatalf("annotations = %q", got)
	}
	if got := composeMessage(quotes, "请逐条处理"); got != want+"\n\n请逐条处理" {
		t.Fatalf("main message = %q", got)
	}
}

type quoteSendSource struct {
	*fakeSource
	request source.SendRequest
	fail    bool
	ready   chan struct{}
}

func (s *quoteSendSource) Send(ctx context.Context, request source.SendRequest) (source.SendResult, error) {
	select {
	case <-s.ready:
	case <-ctx.Done():
		return source.SendResult{}, ctx.Err()
	}
	s.request = request
	if s.fail {
		return source.SendResult{}, errors.New("测试发送失败")
	}
	return s.fakeSource.Send(ctx, request)
}

func TestEditAndSendOneAnnotationKeepsOtherDrafts(t *testing.T) {
	src := &quoteSendSource{fakeSource: newFakeSource(t), fail: true, ready: make(chan struct{}, 1)}
	app := New(src)
	app.draft = "主草稿"
	app.attachments = []string{"/tmp/主草稿.txt"}
	first := draftQuote{Source: "one", Anchor: "first", Text: "第一条原文", Comment: "初次评论"}
	second := draftQuote{Source: "two", Anchor: "second", Text: "第二条原文", Comment: "保留此评论"}
	app.quotes = []draftQuote{first, second}
	tt := ui.NewTester(app.View, 1180, 760)
	tt.Frame()

	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
	}
	click("2 条注释")
	click("编辑")
	click("编辑原文片段")
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("编辑后的段落")
	click("评论内容")
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("这段是什么意思？")
	click("保存注释")
	if got := app.quotes[0]; got.Source != first.Source || got.Text != "编辑后的段落" || got.Comment != "这段是什么意思？" {
		t.Fatalf("edited annotation = %+v", got)
	}

	click("2 条注释")
	click("单独发送")
	src.ready <- struct{}{}
	app.watching.Wait()
	if app.sendErr == "" || len(app.quotes) != 2 || app.quotes[0].Comment != "这段是什么意思？" {
		t.Fatalf("failed request lost its annotation: %+v", app.quotes)
	}

	src.fail = false
	tt.Frame()
	click("单独发送")
	src.ready <- struct{}{}
	app.watching.Wait()
	if src.request.Text != "> 编辑后的段落\n\n评论：这段是什么意思？" || len(src.request.Images) != 0 {
		t.Fatalf("isolated request = %+v", src.request)
	}
	if app.draft != "主草稿" || len(app.attachments) != 1 || !slices.Equal(app.quotes, []draftQuote{second}) {
		t.Fatalf("remaining draft = %q, %v, %+v", app.draft, app.attachments, app.quotes)
	}
	tt.Frame()
	click("移除")
	if len(app.quotes) != 0 || app.draft != "主草稿" {
		t.Fatalf("removing a comment changed the main draft: %q, %+v", app.draft, app.quotes)
	}
}

func TestSelectionOpensCommentByMessageWithoutChangingComposer(t *testing.T) {
	app := New(newFakeSource(t))
	tt := ui.NewTester(app.View, 1180, 760)
	tt.Frame()
	before, ok := tt.Find("CLI · Claude")
	if !ok {
		t.Fatal("composer not found")
	}
	r, ok := tt.Find("长上下文按档计价")
	if !ok {
		t.Fatalf("message text not found: %v", tt.Texts())
	}
	tt.Press(r.X+2, r.Y+r.H/2)
	tt.Move(r.X+r.W-2, r.Y+r.H/2)
	tt.Release(r.X+r.W-2, r.Y+r.H/2)
	tt.Frame()
	tt.Frame()
	action, ok := tt.Find("评论选中文本")
	if !ok || action.Y >= before.Y || len(app.quotes) != 0 || app.annotations.open {
		t.Fatalf("selection should only offer a comment by its message: %+v, %v", action, tt.Texts())
	}
	after, ok := tt.Find("CLI · Claude")
	if !ok || before.X != after.X || before.Y != after.Y {
		t.Fatalf("composer moved from %+v to %+v", before, after)
	}
	if err := tt.Click("评论选中文本"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if got := app.annotations.editor.Text; !app.annotations.open || !strings.Contains("长上下文按档计价", got) || got == "" {
		t.Fatalf("opened annotation for %q: %+v", got, app.annotations)
	}
	if err := tt.Click("评论内容"); err != nil {
		t.Fatal(err)
	}
	tt.Type("说明一下")
	tt.Key(ui.Shift, ui.KeyEnter)
	tt.Type("第二行")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(app.quotes) != 1 || app.quotes[0].Comment != "说明一下\n第二行" || app.draft != "" || app.annotations.open ||
		!tt.HasText("1 条注释") || !tt.HasText("1 条评论") {
		t.Fatalf("saved annotation unavailable: %+v, %v", app.quotes, tt.Texts())
	}
}

func TestRightClickAddsSelectionWithoutComment(t *testing.T) {
	t.Run("room below selection", func(t *testing.T) {
		testRightClickQuote(t, 880, false)
	})
	t.Run("selection near composer", func(t *testing.T) {
		testRightClickQuote(t, 880, true)
	})
	t.Run("save button is visible without scrolling", func(t *testing.T) {
		testRightClickQuote(t, 520, true)
	})
}

func testRightClickQuote(t *testing.T, height int, wantAbove bool) {
	t.Helper()
	src := newFakeSource(t)
	if wantAbove && height > 520 {
		for i, event := range src.events["m:a"] {
			if event.Type == engine.TypeAssistant {
				src.events["m:a"][i].Text = strings.Repeat("上一段正文\n\n", 14) + event.Text
			}
		}
	}
	app := New(src)
	app.draft = "保留主草稿"
	var viewport ui.Rect
	tt := ui.NewTester(func(c *ui.Context) {
		app.View(c)
		viewport = app.chat.Bounds(c)
	}, 1180, height)
	tt.Frame()
	r, ok := tt.Find("长上下文按档计价")
	if !ok {
		t.Fatalf("message missing: %v", tt.Texts())
	}
	tt.Press(r.X+2, r.Y+r.H/2)
	tt.Move(r.X+r.W-2, r.Y+r.H/2)
	tt.Release(r.X+r.W-2, r.Y+r.H/2)
	tt.Frame()
	if len(app.quotes) != 0 {
		t.Fatalf("selection staged a quote: %+v", app.quotes)
	}
	x, y := r.X+44, r.Y+r.H/2
	tt.RightClickAt(x, y)
	tt.Frame()
	if err := tt.Click("引用到会话"); err != nil {
		t.Fatalf("context menu: %v (%v)", err, tt.Texts())
	}
	tt.Frame()
	if len(app.quotes) != 1 || !strings.Contains("长上下文按档计价", app.quotes[0].Text) ||
		app.quotes[0].Text == "" || app.quotes[0].Comment != "" || app.draft != "保留主草稿" {
		t.Fatalf("right-click quote: %+v, draft = %q", app.quotes, app.draft)
	}
	if !app.annotations.open || !tt.HasText("1 条注释") {
		t.Fatalf("optional editor and summary: %+v, %v", app.annotations, tt.Texts())
	}
	tt.Frame()
	editor, foundEditor := tt.Find("编辑原文片段")
	save, foundSave := tt.Find("保存注释")
	if !foundEditor || !foundSave || editor.X < x-10 || editor.X > x+20 {
		t.Fatalf("editor %+v not next to selection at (%v, %v)", editor, x, y)
	}
	if save.Y+save.H >= viewport.Y+viewport.H {
		t.Fatalf("editor bottom %v overlaps composer below viewport %+v", save.Y+save.H, viewport)
	}
	r, _ = tt.Find("长上下文按档计价")
	if wantAbove && save.Y+save.H >= r.Y || !wantAbove && editor.Y <= r.Y+r.H {
		t.Fatalf("editor or save button on wrong side of selection (want above %t): selection %+v, editor %+v, save %+v, viewport %+v", wantAbove, r, editor, save, viewport)
	}
	if err := tt.Click("保存注释"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if got := composeMessage(app.quotes, app.draft); got != "> "+app.quotes[0].Text+"\n\n保留主草稿" {
		t.Fatalf("quote without comment = %q", got)
	}
}

func TestMermaidPageKeepsBreaks(t *testing.T) {
	page, err := mermaidHTML("file:///tmp/mermaid.min.js", "A[\"第一行\\n第二行\"]")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page, "第一行") || !strings.Contains(page, `replace(/\\n/g, "<br>")`) {
		t.Fatalf("page did not keep the source and the break rewrite:\n%s", page)
	}
}
