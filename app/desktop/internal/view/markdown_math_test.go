package view

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

// mathReplyTester opens a completed conversation whose final reply is text,
// so tests exercise the real transcript Markdown path with fakeSource.
func mathReplyTester(t *testing.T, theme, text string) (*App, *ui.Tester) {
	t.Helper()
	src := newFakeSource(t)
	src.theme = theme
	src.rows[0].Status = "completed"
	src.rows[0].Active = false
	src.events["m:a"] = []engine.Event{
		{Type: engine.TypeUser, Turn: 1, TurnID: "math", Text: "解释公式"},
		{Type: engine.TypeAssistant, Turn: 1, TurnID: "math", Text: text},
	}
	app := New(src)
	app.scrollToLast = false
	app.chat.FollowEnd = false
	tt := ui.NewTester(app.View, 1180, 760)
	tt.Frame()
	return app, tt
}

// mathMessageTester renders one message through markdownMessage, including
// its Selectable container and copy data, without needing the whole window.
func mathMessageTester(t *testing.T, theme, text string, streaming bool) (*App, *ui.Tester) {
	t.Helper()
	app := New(newFakeSource(t))
	app.theme = theme
	app.configureMarkdown()
	app.md.Reveal = &markdown.Reveal{Unit: markdown.AtOnce, Fade: -1}
	tt := ui.NewTester(func(c *ui.Context) {
		app.markdownMessage(c, &app.md, "math-anchor", "math-paper", 0, text, streaming)
	}, 680, 360)
	tt.Frame()
	return app, tt
}

func copyMathRect(tt *ui.Tester, r ui.Rect) string {
	tt.SetClipboard("")
	y := r.Y + r.H/2
	tt.Press(r.X+2, y)
	tt.Move(r.X+r.W-2, y)
	tt.Release(r.X+r.W-2, y)
	tt.Frame()
	tt.Key(ui.Cmd, ui.KeyC)
	return tt.Clipboard()
}

// mathRectsNamed finds every visible element with the exact accessible name,
// so two paragraphs whose math objects flatten to the same text can still be
// told apart by position.
func mathRectsNamed(tt *ui.Tester, name string) []ui.Rect {
	var out []ui.Rect
	for _, a := range tt.AccessAll() {
		if a.Name == name && a.Bounds.W > 0 && a.Bounds.H > 0 {
			out = append(out, a.Bounds)
		}
	}
	return out
}

func TestMarkdownMathMixedChineseAndListDisplay(t *testing.T) {
	const display = `\frac{a_1 + b_2}{\sqrt{x_{i}}}`
	const reply = "其中 $L$ 表示长度，$n = L - \\text{hit}$ 是需要新算的 token 数。\n\n" +
		"- 代价公式：\n\n  $$\n  " + display + "\n  $$\n"

	var displayed []string
	app, _ := mathReplyTester(t, defaultPalette, reply)
	// Wrap the display hook on a fresh options value to observe the TeX that
	// the indented list block hands to the typesetter.
	var opts markdown.Options
	opts.Theme = app.md.Theme
	applyMathOptions(&opts)
	baseMath := opts.Math
	opts.Math = func(c *ui.Context, tex string) {
		displayed = append(displayed, tex)
		baseMath(c, tex)
	}
	tt := ui.NewTester(func(c *ui.Context) {
		markdown.View(c, reply, &opts)
	}, 720, 420)
	tt.Frame()

	const wantPara = "其中 ￼ 表示长度，￼ 是需要新算的 token 数。"
	if !tt.HasText(wantPara) {
		t.Fatalf("inline math paragraph not rendered as objects: %v", tt.Texts())
	}
	if tt.HasText(`\text`) || tt.HasText(`\frac`) || tt.HasText(`\sqrt`) {
		t.Fatalf("raw TeX leaked into rendered text: %v", tt.Texts())
	}
	if len(displayed) == 0 {
		t.Fatalf("list display math was not rendered")
	}
	for _, got := range displayed {
		if got != display {
			t.Fatalf("list display math = %q, want %q", got, display)
		}
	}
	if box, ok := mathLayoutCached(display, 14, "", true); !ok || box.w <= 0 || box.h+box.d <= 0 {
		t.Fatalf("display formula did not typeset: %+v, %v", box, ok)
	}
}

func TestMarkdownMathLiteralDollarsAndBold(t *testing.T) {
	cases := []struct {
		name     string
		src      string
		wantText string
		wantCopy string
		wantMath int
	}{
		{
			name:     "lone dollars around bold keep prose and bold",
			src:      "型号 KV$，请看 **文档**，其次是 CPU$。",
			wantText: "型号 KV$，请看 文档，其次是 CPU$。",
			wantCopy: "型号 KV$，请看 文档，其次是 CPU$。",
		},
		{
			name:     "only the closed single dollar formula is typeset",
			src:      "KV$，然后 $x_i$。",
			wantText: "KV$，然后 ￼。",
			wantCopy: "KV$，然后 $x_i$。",
			wantMath: 1,
		},
		{
			name:     "currency stays literal beside a formula",
			src:      "价格是 $5 和 $10，公式 $x_i$ 正确。",
			wantText: "价格是 $5 和 $10，公式 ￼ 正确。",
			wantCopy: "价格是 $5 和 $10，公式 $x_i$ 正确。",
			wantMath: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, tt := mathMessageTester(t, defaultPalette, tc.src, false)
			if !tt.HasText(tc.wantText) {
				t.Fatalf("rendered text = %v, want containing %q", tt.Texts(), tc.wantText)
			}
			if strings.Contains(strings.Join(tt.Texts(), "\n"), "**") {
				t.Fatalf("bold markers leaked into prose: %v", tt.Texts())
			}
			if got := strings.Count(strings.Join(tt.Texts(), "\n"), "￼"); got != tc.wantMath {
				t.Fatalf("math object count = %d, want %d (%v)", got, tc.wantMath, tt.Texts())
			}
			r, ok := tt.Find(tc.wantText)
			if !ok {
				t.Fatalf("paragraph %q not found in %v", tc.wantText, tt.Texts())
			}
			if got := copyMathRect(tt, r); got != tc.wantCopy {
				t.Fatalf("copied %q, want %q", got, tc.wantCopy)
			}
		})
	}
}

func TestMarkdownMathCopySecondIdenticalParagraph(t *testing.T) {
	const src = "前文 $x$ 后文。\n\n前文 $y$ 后文。"
	_, tt := mathMessageTester(t, defaultPalette, src, false)

	rects := mathRectsNamed(tt, "前文 ￼ 后文。")
	if len(rects) != 2 {
		t.Fatalf("expected two flattened paragraphs, got %d: %v", len(rects), tt.Texts())
	}
	second := rects[0]
	for _, r := range rects[1:] {
		if r.Y > second.Y {
			second = r
		}
	}
	if got := copyMathRect(tt, second); got != "前文 $y$ 后文。" {
		t.Fatalf("copying only the second paragraph gave %q, want %q", got, "前文 $y$ 后文。")
	}
}

func TestMarkdownMathCopyWithFallbackFormulaAndPaperTheme(t *testing.T) {
	const src = "正常 $x_i$ 与回退 $\\unknowncommand{a + b}$ 结束。"
	const wantPlain = "正常 $x_i$ 与回退 \\unknowncommand{a + b} 结束。"
	for _, theme := range []string{defaultPalette, paperPalette} {
		t.Run(theme, func(t *testing.T) {
			_, tt := mathMessageTester(t, theme, src, false)
			const wantLabel = "正常 ￼ 与回退 \\unknowncommand{a + b} 结束。"
			r, ok := tt.Find(wantLabel)
			if !ok {
				t.Fatalf("valid math object and fallback source not shown together: %v", tt.Texts())
			}
			got := copyMathRect(tt, r)
			if strings.ContainsRune(got, '￼') {
				t.Fatalf("copied text kept U+FFFC: %q", got)
			}
			if got != wantPlain {
				t.Fatalf("copied %q, want %q", got, wantPlain)
			}
		})
	}

	// Paper theme copies a paragraph holding only a typeset formula without
	// leaving the object replacement character on the clipboard either.
	_, tt := mathMessageTester(t, paperPalette, "前文 $x$ 后文。", false)
	r, ok := tt.Find("前文 ￼ 后文。")
	if !ok {
		t.Fatalf("paper paragraph not found: %v", tt.Texts())
	}
	if got := copyMathRect(tt, r); strings.ContainsRune(got, '￼') || !strings.Contains(got, "$x$") {
		t.Fatalf("paper copy = %q, want readable $x$ without U+FFFC", got)
	}
}

func TestMarkdownMathCodeEscapeUnsupportedAndStreaming(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		want    []string
		notWant []string
	}{
		{
			name:    "inline code and escaped dollars",
			src:     "代码 `$x_i$`、转义 \\$y\\$ 与金额 $5、$10。",
			want:    []string{"代码 $x_i$、转义 $y$ 与金额 $5、$10。"},
			notWant: []string{"￼"},
		},
		{
			name:    "fenced code keeps dollars",
			src:     "```\n$\\frac{1}{2}$\n```",
			want:    []string{`$\frac{1}{2}$`},
			notWant: []string{"￼"},
		},
		{
			name:    "unsupported inline environment falls back to source",
			src:     "回退 $\\begin{matrix}a & b\\end{matrix}$ 完。",
			want:    []string{`\begin{matrix}a & b\end{matrix}`},
			notWant: []string{"￼"},
		},
		{
			name:    "unsupported display block falls back to monospace source",
			src:     "$$\n\\unknowncommand{a + b}\n$$",
			want:    []string{`\unknowncommand{a + b}`},
			notWant: []string{"￼"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, tt := mathMessageTester(t, defaultPalette, tc.src, false)
			joined := strings.Join(tt.Texts(), "\n")
			for _, want := range tc.want {
				if !strings.Contains(joined, want) {
					t.Fatalf("missing %q in %q", want, joined)
				}
			}
			for _, bad := range tc.notWant {
				if strings.Contains(joined, bad) {
					t.Fatalf("unexpected %q in %q", bad, joined)
				}
			}
		})
	}

	// Unclosed inline math while streaming heals a supported formula and
	// leaves an unsupported one as readable source rather than an object.
	_, tt := mathMessageTester(t, defaultPalette, "流式计算 $x_i", true)
	if !tt.HasText("流式计算 ￼") {
		t.Fatalf("unclosed supported streaming math did not heal: %v", tt.Texts())
	}
	_, tt = mathMessageTester(t, defaultPalette, "流式回退 $\\unknowncommand{a", true)
	if !tt.HasText(`流式回退 \unknowncommand{a`) || strings.Contains(strings.Join(tt.Texts(), "\n"), "￼") {
		t.Fatalf("unclosed unsupported streaming math fallback = %v", tt.Texts())
	}
	_, tt = mathMessageTester(t, defaultPalette, "$$\n\\frac{a}{b", true)
	if !tt.HasText(`\frac{a}{b`) {
		t.Fatalf("unclosed streaming display math did not show its source: %v", tt.Texts())
	}
}

func TestMathLayoutModerateNestingStaysBounded(t *testing.T) {
	// Keep the input modest (hundreds of bytes, not the multi-KB reproducer)
	// so an unfixed build cannot OOM: it must either lay out promptly or
	// reject the formula so the caller can fall back to readable source.
	deep := "x"
	for i := 0; i < 48; i++ {
		deep = `\frac{1}{` + deep + `}`
	}
	start := time.Now()
	box, ok := mathLayoutCached(deep, 14, "", true)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("moderate nesting took %v", elapsed)
	}
	if ok && (box.w <= 0 || box.h+box.d <= 0) {
		t.Fatalf("accepted nesting produced an empty box: %+v", box)
	}

	// An unsupported construct of similar modest size always falls back.
	unsupported := `\begin{aligned}` + strings.Repeat(`a &= b \\`, 24) + `\end{aligned}`
	if _, ok := mathLayoutCached(unsupported, 14, "", true); ok {
		t.Fatal("unsupported aligned environment should fall back to source")
	}

	t.Run("over_depth_valid_nesting_falls_back_to_source", func(t *testing.T) {
		// Valid TeX nested past the parser's depth budget (64) must be
		// rejected promptly and shown as source in a display block.
		overDepth := "x"
		for i := 0; i < 80; i++ {
			overDepth = `\frac{1}{` + overDepth + `}`
		}
		start := time.Now()
		if _, ok := mathLayoutCached(overDepth, 14, "", true); ok {
			t.Fatal("over-depth formula should fall back instead of typesetting")
		}
		_, tt := mathMessageTester(t, defaultPalette, "$$\n"+overDepth+"\n$$", false)
		if !tt.HasText(overDepth) {
			t.Fatal("over-depth display formula did not fall back to readable source")
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("over-depth fallback took %v", elapsed)
		}
	})

	t.Run("oversized_source_falls_back_without_hanging", func(t *testing.T) {
		// A flat, deeply unnested formula just past the source byte budget
		// (~9KB) cannot recurse, even on a build without the byte guard.
		oversized := strings.Repeat("x+", 4500) + "x"
		start := time.Now()
		if _, ok := mathLayoutCached(oversized, 14, "", true); ok {
			t.Fatal("oversized formula should fall back instead of typesetting")
		}
		_, tt := mathMessageTester(t, defaultPalette, "$$\n"+oversized+"\n$$", false)
		if !tt.HasText(oversized) {
			t.Fatal("oversized display formula did not fall back to readable source")
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("oversized fallback took %v", elapsed)
		}
	})
}

func TestMarkdownMathTableCellCopy(t *testing.T) {
	const table = "| 说明 |\n| --- |\n| 前 $x_i$ 后 |"
	for _, theme := range []string{defaultPalette, paperPalette} {
		t.Run(theme, func(t *testing.T) {
			_, tt := mathMessageTester(t, theme, table, false)
			r, ok := tt.Find("前 ￼ 后")
			if !ok {
				t.Fatalf("table cell math object not rendered: %v", tt.Texts())
			}
			if got := copyMathRect(tt, r); got != "前 $x_i$ 后" {
				t.Fatalf("table cell copy = %q, want %q", got, "前 $x_i$ 后")
			}
		})
	}
}

// markdownPreviewSource serves one local Markdown artifact offline.
type markdownPreviewSource struct {
	*fakeSource
	body string
}

func (s *markdownPreviewSource) TurnResult(_ context.Context, _ turnresult.Request) (turnresult.Reply, error) {
	return turnresult.Reply{Content: &turnresult.Content{
		Name: "notes.md", MIME: "text/markdown", Data: []byte(s.body),
	}}, nil
}

func (s *markdownPreviewSource) TurnAttachment(_ context.Context, _, _ string, _ bool) (turnresult.Content, error) {
	return turnresult.Content{}, os.ErrNotExist
}

func TestMarkdownMathFileAndResultPreviewLiteralDollars(t *testing.T) {
	const body = "型号 KV$，请看 **文档**，其次是 CPU$。"
	const want = "型号 KV$，请看 文档，其次是 CPU$。"

	t.Run("file preview", func(t *testing.T) {
		root := t.TempDir()
		path := filepath.Join(root, "report.md")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		src := newFakeSource(t)
		src.rows[0].CWD = root
		app := New(src)
		app.openFile(path)
		tt := ui.NewTester(app.View, 1400, 760)
		tt.Frame()
		if !tt.HasText(want) || strings.Contains(strings.Join(tt.Texts(), "\n"), "￼") {
			t.Fatalf("file preview mangled literal dollars: %v", tt.Texts())
		}
	})

	t.Run("result preview", func(t *testing.T) {
		app := New(&markdownPreviewSource{fakeSource: newFakeSource(t), body: body})
		defer app.closeResultPreview()
		app.openResultPreview("m:a", "t1", "notes", "notes.md", nil)
		tt := ui.NewTester(app.View, 1200, 800)
		tt.Frame()
		if !tt.HasText(want) || strings.Contains(strings.Join(tt.Texts(), "\n"), "￼") {
			t.Fatalf("result preview mangled literal dollars: %v", tt.Texts())
		}
	})
}

// BenchmarkMarkdownMathRepeatedUnclosedDollar tracks the cost of many open
// "$x " fragments while streaming, without asserting wall-clock thresholds.
func BenchmarkMarkdownMathRepeatedUnclosedDollar(b *testing.B) {
	for _, kb := range []int{6, 12} {
		b.Run(fmt.Sprintf("%dKB", kb), func(b *testing.B) {
			app := New(&fakeSource{
				rows: []model.Session{{
					Key: "m:a", Engine: "claude", Title: "Unclosed math",
					CWD: "/repo/oneAgent", Workspace: "oneAgent", Machine: "macbook",
					Status: "completed", Updated: time.Now(),
				}},
			})
			app.theme = defaultPalette
			app.configureMarkdown()
			app.md.Reveal = &markdown.Reveal{Unit: markdown.AtOnce, Fade: -1}
			base := strings.Repeat("$x ", kb*1024/3)
			text := base
			tt := ui.NewTester(func(c *ui.Context) {
				app.markdownMessage(c, &app.md, "math-anchor", "math-paper", 0, text, true)
			}, 680, 360)
			tt.Frame()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				// Nudge the trailing whitespace each frame so streaming healing
				// and math delimiter pairing re-run instead of hitting the cache.
				text = base + strings.Repeat(" ", i%2+1)
				tt.Frame()
			}
		})
	}
}
