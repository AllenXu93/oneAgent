package view

import (
	"slices"
	"strings"
	"testing"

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

func TestPinMultipleQuotesLeavesTheDraft(t *testing.T) {
	app := &App{}
	app.draft = "这段对吗？"
	app.pinQuote("先选 Cluster")
	app.pinQuote("再选 Pod\n查看状态")
	app.pinQuote("先选 Cluster")
	if app.draft != "这段对吗？" || !slices.Equal(app.quotes, []string{"先选 Cluster", "再选 Pod\n查看状态"}) {
		t.Fatalf("draft = %q, quotes = %q", app.draft, app.quotes)
	}
	if got := composeMessage(app.quotes, app.draft); got != "> 先选 Cluster\n\n> 再选 Pod\n> 查看状态\n\n这段对吗？" {
		t.Fatalf("sent = %q", got)
	}
	if got := composeMessage(app.quotes, ""); !strings.Contains(got, "请只处理上面引用的内容") {
		t.Fatalf("quote alone = %q", got)
	}
}

// TestSelectionQuoteDoesNotMoveComposer drags across a reply. The quote bar
// that offers the selection floats above the composer instead of joining its
// layout, so the input keeps its place while the selection changes.
func TestSelectionQuoteDoesNotMoveComposer(t *testing.T) {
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
	if app.quoteText == "" {
		t.Fatalf("drag selected nothing: %v", tt.Texts())
	}
	after, ok := tt.Find("CLI · Claude")
	if !ok {
		t.Fatal("composer lost after quoting")
	}
	if before.X != after.X || before.Y != after.Y {
		t.Fatalf("composer moved from %+v to %+v", before, after)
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
