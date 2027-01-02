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
	if _, ok := w.Access("Markdown 格式"); ok {
		t.Fatal("unexpected Markdown toolbar")
	}
	w.Key(ui.Cmd, ui.KeyA)
	w.Key(ui.Cmd, ui.KeyB)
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
	if _, ok := w.Access("Markdown 格式"); ok {
		t.Fatal("unexpected Markdown toolbar")
	}
	w.Type("[说明](https://example.org)")
	if a.newChat.Draft != "[说明](https://example.org)" {
		t.Fatal(a.newChat.Draft)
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
