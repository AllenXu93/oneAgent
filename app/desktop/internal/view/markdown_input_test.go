package view

import (
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

func TestMarkdownInputListAndSend(t *testing.T) {
	fs := newFakeSource(t)
	fs.rows[0].Status, fs.rows[0].Active = "completed", false
	a := New(fs)
	w := ui.NewTester(a.View, 1120, 780)
	focusComposer(t, a, w)
	w.Type("*")
	w.Type(" ")
	w.Type("中文🌲")
	w.Key(ui.Shift, ui.KeyEnter)
	if a.draft != "* 中文🌲\n* " {
		t.Fatalf("list continuation: %q", a.draft)
	}
	w.Key(0, ui.KeyTab)
	w.Type("子项")
	if a.draft != "* 中文🌲\n  * 子项" {
		t.Fatalf("indented list: %q", a.draft)
	}
	w.Key(ui.Shift, ui.KeyTab)
	const raw = "* 中文🌲\n* 子项"
	if a.draft != raw {
		t.Fatalf("outdent: %q", a.draft)
	}
	w.Key(0, ui.KeyEnter)
	a.watching.Wait()
	w.Frame()
	for _, e := range fs.events[a.selected] {
		if e.Type == engine.TypeUser && e.Text == raw && a.draft == "" {
			return
		}
	}
	t.Fatal("Enter should send the original list")
}

func TestMarkdownInputNewChat(t *testing.T) {
	a := New(newFakeSource(t))
	a.openNewChat(t.TempDir())
	w := ui.NewTester(a.View, 980, 710)
	w.Frame()
	for _, tc := range []struct{ src, want string }{
		{"9. 第一行", "9. 第一行\n10. "},
		{"+ 带符号", "+ 带符号\n+ "},
		{"009) 第九条", "009) 第九条\n010) "},
		{"1. [x] 完成", "1. [x] 完成\n2. [ ] "},
		{"> > 嵌套引用", "> > 嵌套引用\n> > "},
		{"~~~go", "~~~go\n\n~~~"},
		{"- [x] 完成", "- [x] 完成\n- [ ] "},
		{"> 说明", "> 说明\n> "},
		{"> - 说明", "> - 说明\n> - "},
		{"* 列表\n* ", "* 列表\n"},
		{"普通 * 文本", "普通 * 文本\n"},
		{"```sh\n* shell", "```sh\n* shell\n"},
		{"    - code", "    - code\n"},
		{"## 标题", "## 标题\n"},
		{"* * *", "* * *\n"},
		{"```sh", "```sh\n\n```"},
		{"```\nls\n```", "```\nls\n```\n"},
		{"1. 甲\n   1. 乙", "1. 甲\n   1. 乙\n   2. "},
	} {
		w.Key(ui.Cmd, ui.KeyA)
		w.Type(tc.src)
		if a.newChat.Draft != tc.src {
			t.Fatalf("typing changed source: %q", a.newChat.Draft)
		}
		w.Key(ui.Shift, ui.KeyEnter)
		if a.newChat.Draft != tc.want {
			t.Errorf("after %q got %q, want %q", tc.src, a.newChat.Draft, tc.want)
		}
	}
}

func TestMarkdownInputMarkers(t *testing.T) {
	var m draftMarkdown
	theme := &ui.Theme{}
	for _, s := range []string{"*", "*words*", "a * b", "\\* literal", "* * *", "    * code", "```txt\n- code\n```"} {
		m.parse(s, theme)
		if len(m.items) != 0 {
			t.Fatalf("unexpected list in %q", s)
		}
	}
	m.parse("中文🌲\n* ", theme)
	if len(m.items) != 1 || m.items[0].start != 4 || m.items[0].mark != "*" {
		t.Fatal(m.items)
	}
}

func TestMarkdownInputMidlineAndUndo(t *testing.T) {
	a := New(newFakeSource(t))
	w := ui.NewTester(a.View, 1120, 780)
	focusComposer(t, a, w)
	w.Type("- 甲乙")
	w.Key(0, ui.KeyLeft)
	w.Key(ui.Shift, ui.KeyEnter)
	w.Type("中")
	if a.draft != "- 甲\n- 中乙" {
		t.Fatalf("split at caret: %q", a.draft)
	}
	w.Key(0, ui.KeyTab)
	w.Key(ui.Cmd, ui.KeyZ)
	if a.draft != "- 甲\n- 中乙" {
		t.Fatalf("undo indentation: %q", a.draft)
	}
	w.Key(ui.Cmd, ui.KeyA)
	w.Type("```go")
	w.Key(ui.Shift, ui.KeyEnter)
	w.Type("go test")
	if a.draft != "```go\ngo test\n```" {
		t.Fatalf("fenced caret: %q", a.draft)
	}
}

func TestMarkdownInputSlashCompletion(t *testing.T) {
	a := New(newFakeSource(t))
	a.engines = []source.EngineInfo{{ID: "claude", Name: "Claude Code", Skills: testSkills()}}
	a.enginesLoaded, a.enginesProbed = true, true
	w := ui.NewTester(a.View, 1120, 780)
	focusComposer(t, a, w)
	w.Type("* /comm")
	w.Frame()
	w.Key(0, ui.KeyTab)
	if a.draft != "* /commit " {
		t.Fatalf("skill completion: %q", a.draft)
	}
}

func TestMarkdownInputCompositionAndPaste(t *testing.T) {
	a := New(newFakeSource(t))
	// Exercise the editor with the test clipboard, without the host's
	// attachment handler which reads files from the system pasteboard.
	w := ui.NewTester(func(c *ui.Context) {
		a.composerInput(c, &a.draft, "").AutoFocus()
	}, 540, 200)
	w.Frame()
	w.Type("* ")
	w.Compose("zhong", 5)
	if a.draft != "* " {
		t.Fatalf("uncommitted input changed draft: %q", a.draft)
	}
	w.Type("中")
	w.Key(ui.Cmd, ui.KeyA)
	w.Key(ui.Cmd, ui.KeyC)
	if w.Clipboard() != "* 中" {
		t.Fatalf("copied display glyphs: %q", w.Clipboard())
	}
	const text = "- 一\n二\n* 三\n"
	w.SetClipboard(text)
	w.Key(ui.Cmd, ui.KeyV)
	if a.draft != text {
		t.Fatalf("paste was reformatted: %q", a.draft)
	}
}

func TestMarkdownInputStylesPreserveSource(t *testing.T) {
	theme := &ui.Theme{Text: ui.RGBA(10, 10, 10, 1), TextMuted: ui.RGBA(55, 55, 55, 1), Accent: ui.RGBA(33, 107, 155, 1)}
	for _, tc := range []struct {
		src    string
		weight int
		color  ui.Color
	}{
		{"# 标题", 700, theme.Text},
		{"__粗体__", 700, ui.Color{}},
		{"_强调_", 500, theme.Accent},
		{"~~已撤销~~", 0, theme.TextMuted},
		{"[网页](https://example.org)", 0, theme.Accent},
		{"![图片](./test.png)", 0, theme.Accent},
		{"`代码`", 0, theme.Accent},
		{"- [X] 完成", 600, theme.Accent},
		{"| 名称 | 状态 |\n| --- | --- |\n| 测试 | 完成 |", 600, theme.Text},
	} {
		var m draftMarkdown
		m.parse(tc.src, theme)
		found := false
		for _, r := range m.ranges {
			if r.Start < 0 || r.End > len([]rune(tc.src)) || r.End <= r.Start {
				t.Fatalf("invalid range for %q: %+v", tc.src, r)
			}
			if r.Weight == tc.weight && r.Color == tc.color {
				found = true
			}
		}
		if !found || m.text != tc.src {
			t.Errorf("missing formatting for %q: %+v", tc.src, m.ranges)
		}
	}
}
