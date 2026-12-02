package view

import (
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

func TestPaperReadingKeepsTheCurrentTranscript(t *testing.T) {
	src := newFakeSource(t)
	src.theme = paperPalette
	src.rows[0].Status = "completed"
	src.events["m:a"] = []engine.Event{
		{Type: engine.TypeUser, Turn: 1, TurnID: "paper-turn", Text: "核对本轮验证结果"},
		{Type: engine.TypeAssistant, Turn: 1, TurnID: "paper-turn", Text: "## 验证结果\n\n参见 [工作记录.md](工作记录.md)。\n\n" +
			strings.Repeat("相同参数复测两次，保留两份原始输出。\n\n", 45) + "留档结束"},
	}
	app := New(src)
	window := ui.NewTester(app.View, 1200, 780)
	if !window.HasText("新建对话") || !window.HasText("专注阅读") || !window.HasText("留档结束") {
		t.Fatal("paper appearance did not render the conversation and original sidebar")
	}
	list := app.chat
	if err := window.Click("专注阅读"); err != nil {
		t.Fatal(err)
	}
	if !app.isReadingPaper() || !window.HasText("退出专注") || window.HasText("新建对话") || !window.HasText("留档结束") {
		t.Fatal("focus view did not preserve the active transcript")
	}
	window.Key(0, ui.KeyEscape)
	if app.isReadingPaper() || app.selected != "m:a" || app.chat.FollowEnd != list.FollowEnd || !window.HasText("新建对话") {
		t.Fatal("leaving focus did not restore the existing conversation layout")
	}
	narrow := ui.NewTester(app.View, 800, 650)
	if narrow.HasText("新建对话") {
		t.Fatal("narrow paper window should open with the sidebar collapsed")
	}
	if _, ok := narrow.Access("展开侧边栏"); !ok {
		t.Fatal("narrow paper window has no accessible sidebar control")
	}
}

func TestPaperPromptPaintsTextOverTheSheets(t *testing.T) {
	src := newFakeSource(t)
	src.theme = paperPalette
	src.rows[0].Status = "completed"
	src.events["m:a"] = []engine.Event{
		{Type: engine.TypeUser, Turn: 1, TurnID: "short", Text: "核对本轮验证结果"},
		{Type: engine.TypeAssistant, Turn: 1, TurnID: "short", Text: "请看 [工作记录.md](工作记录.md)。"},
	}
	window := ui.NewTester(New(src).View, 1200, 780)
	prompt, ok := window.Find("核对本轮验证结果")
	if !ok {
		t.Fatal("prompt was not laid out")
	}
	reply, ok := window.Find("工作记录.md")
	if !ok || reply.X <= prompt.X {
		t.Fatal("a short prompt and reply should share the same row in a wide window")
	}
	image := window.Image()
	for y := int(prompt.Y); y < int(prompt.Y+prompt.H); y++ {
		for x := int(prompt.X); x < int(prompt.X+prompt.W); x++ {
			pixel := image.RGBAAt(x, y)
			if pixel.R < 100 && pixel.G < 100 && pixel.B < 100 {
				return
			}
		}
	}
	t.Fatal("the decorative paper covered the prompt's text")
}
