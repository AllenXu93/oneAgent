package view

import (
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

func TestPinQuoteLeavesTheDraft(t *testing.T) {
	app := &App{selected: "s", quoteDrafts: map[string]string{}}
	app.draft = "这段对吗？"
	app.pinQuote("先选 Cluster")
	if app.draft != "这段对吗？" || app.quote != "先选 Cluster" {
		t.Fatalf("draft = %q, quote = %q", app.draft, app.quote)
	}
	if got := composeMessage(app.quote, app.draft); got != "> 先选 Cluster\n\n这段对吗？" {
		t.Fatalf("sent = %q", got)
	}
	if got := composeMessage(app.quote, ""); !strings.Contains(got, "请只处理上面引用的内容") {
		t.Fatalf("quote alone = %q", got)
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
