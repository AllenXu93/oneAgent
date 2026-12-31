package view

import (
	"testing"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

func TestMarkdownComposerEditAndSend(t *testing.T) {
	fs := newFakeSource(t)
	fs.rows[0].Status, fs.rows[0].Active = "completed", false
	a := New(fs)
	w := ui.NewTester(a.View, 1120, 780)
	focusComposer(t, a, w)
	w.Type("中文🌲")
	w.Key(ui.Cmd, ui.KeyA)
	w.Key(ui.Cmd, ui.KeyB)
	if a.draft != "**中文🌲**" {
		t.Fatalf("bold shortcut: %q", a.draft)
	}
	w.Key(ui.Cmd, ui.KeyI)
	if a.draft != "***中文🌲***" {
		t.Fatalf("italic inside bold: %q", a.draft)
	}
	w.Key(ui.Cmd, ui.KeyZ)
	w.Key(ui.Cmd, ui.KeyZ)
	if a.draft != "中文🌲" {
		t.Fatalf("undo: %q", a.draft)
	}
	clickAccess(t, w, "Markdown 格式")
	w.Key(ui.Cmd, ui.KeyA)
	clickAccess(t, w, "加粗")
	if a.draft != "**中文🌲**" {
		t.Fatalf("bold selection: %q", a.draft)
	}
	w.Key(0, ui.KeyRight)
	w.Key(ui.Cmd, ui.KeyRight)
	w.Key(ui.Shift, ui.KeyEnter)
	w.Type("第二行 `task_body`")
	w.Frame()
	const raw = "**中文🌲**\n第二行 `task_body`"
	const shown = "中文🌲\n第二行 task_body"
	if a.draft != raw || w.HasText(shown) || w.HasText("实时预览") {
		t.Fatalf("editor: draft %q %q", a.draft, w.Texts())
	}
	w.Key(0, ui.KeyEnter)
	a.watching.Wait()
	w.Frame()
	if a.draft != "" || !w.HasText(shown) || w.HasText("**中文🌲**") {
		t.Fatalf("sent: draft %q %q", a.draft, w.Texts())
	}
	for _, e := range fs.events[a.selected] {
		if e.Type == engine.TypeUser && e.Text == raw {
			return
		}
	}
	t.Fatal("Markdown source did not reach the agent")
}

func TestMarkdownComposerNewChat(t *testing.T) {
	a := New(newFakeSource(t))
	a.openNewChat(t.TempDir())
	w := ui.NewTester(a.View, 980, 710)
	w.Frame()
	clickAccess(t, w, "Markdown 格式")
	w.Type("说明")
	w.Key(ui.Cmd, ui.KeyA)
	clickAccess(t, w, "链接")
	w.Type("https://example.org")
	if a.newChat.Draft != "[说明](https://example.org)" {
		t.Fatal(a.newChat.Draft)
	}
	clickAccess(t, w, "Markdown 格式")
	if w.HasText("加粗") || a.newChat.Draft != "[说明](https://example.org)" {
		t.Fatal("closing toolbar changed draft")
	}
}

func TestMarkdownComposerUserOnly(t *testing.T) {
	fs := newFakeSource(t)
	fs.rows = fs.rows[:1]
	fs.rows[0].Active, fs.rows[0].Status = false, "completed"
	fs.events["m:a"] = []engine.Event{
		{Type: engine.TypeUser, TurnID: "md", Text: "首行\n**次行**\n```sh\necho ok\n```"},
		{Type: engine.TypeAssistant, TurnID: "md", Text: "reply\ncontinues"},
	}
	a := New(fs)
	w := ui.NewTester(a.View, 1060, 780)
	w.Frame()
	w.Frame()
	if !w.HasText("首行\n次行") || !w.HasText("echo ok") || w.HasText("```sh") || !w.HasText("reply continues") {
		t.Fatal(w.Texts())
	}
}

func TestMarkdownComposerCodeAndStrike(t *testing.T) {
	a := New(newFakeSource(t))
	w := ui.NewTester(a.View, 1100, 700)
	focusComposer(t, a, w)
	clickAccess(t, w, "Markdown 格式")
	for _, tc := range []struct{ label, raw, want string }{
		{"删除线", "中文", "~~中文~~"},
		{"行内代码", "a`b", "``a`b``"},
		{"代码块", "a```b", "````\na```b\n````"},
	} {
		w.Key(ui.Cmd, ui.KeyA)
		w.Type(tc.raw)
		w.Key(ui.Cmd, ui.KeyA)
		clickAccess(t, w, tc.label)
		if a.draft != tc.want {
			t.Fatalf("%s: %q", tc.label, a.draft)
		}
		clickAccess(t, w, tc.label)
		if a.draft != tc.raw {
			t.Fatalf("toggle %s: %q", tc.label, a.draft)
		}
	}
}
