package view

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/present"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

func TestFileTargets(t *testing.T) {
	for _, tc := range []struct{ dest, want string }{
		{"src/main.go:12:3", "/repo/src/main.go"}, {"main.go:12", "/repo/main.go"},
		{"file:///tmp/a%20b.pdf", "/tmp/a b.pdf"}, {"sandbox:/mnt/data/chart.png", "/mnt/data/chart.png"},
		{"/repo/app.go#L10", "/repo/app.go"}, {"docs/a(b).md", "/repo/docs/a(b).md"},
		{"https://example.com/report.pdf", ""}, {"javascript:alert(1)", ""}, {"#heading", ""}, {"file://other/tmp/a.png", ""},
	} {
		got, ok := fileTarget(tc.dest, "/repo")
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("%q => %q, %v; want %q", tc.dest, got, ok, tc.want)
		}
	}
}

func TestSessionFilesCollectsAttachmentsAndOutputs(t *testing.T) {
	events := []engine.Event{
		{Type: engine.TypeUser, Text: engine.MessageWithImages("look\n\n附件文件：\n- /tmp/input.txt", []string{"/tmp/input.png"})},
		{Type: engine.TypeAssistant, Text: "![chart](</repo/chart final.png>)\n\n[code](src/main.go:12) and `README.md`; `fmt.Println`, `v0.8.3`; [website](https://example.com)"},
		{Type: engine.TypeToolUse, Tool: "apply_patch", CallID: "p", Input: []byte(`"*** Begin Patch\n*** Add File: src/main.go\n+code\n*** Update File: notes.txt\n+x\n*** End Patch"`)},
		{Type: engine.TypeToolResult, CallID: "p", Output: "![generated](/tmp/generated.png)"},
	}
	d := present.Detail(model.Session{CWD: "/repo"}, events)
	files := sessionFiles(d)
	seen := map[string]bool{}
	for _, f := range files {
		if seen[f.Path] {
			t.Fatalf("duplicate file: %s", f.Path)
		}
		seen[f.Path] = true
	}
	for _, path := range []string{"/tmp/input.txt", "/tmp/input.png", "/repo/chart final.png", "/repo/src/main.go", "/repo/README.md", "/repo/notes.txt", "/tmp/generated.png"} {
		if !seen[path] {
			t.Errorf("missing %s: %+v", path, files)
		}
	}
	if len(files) != 7 {
		t.Fatalf("unexpected files: %+v", files)
	}
}

func TestRemoteFileNeverOpensLocalCopy(t *testing.T) {
	app := New(newFakeSource(t))
	app.detail = &model.Detail{Session: model.Session{Remote: true, Machine: "gpu-1"}}
	app.openFile("/tmp/report.pdf")
	if !strings.Contains(app.sendErr, "gpu-1") {
		t.Fatal(app.sendErr)
	}
	app.selected = "remote"
	app.configureMarkdown()
	if _, err := app.md.LoadImage("/tmp/report.png"); err == nil {
		t.Fatal("remote image read from local filesystem")
	}
}

func TestFilesAndAttachmentViewsRender(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "chart final.png")
	img := image.NewRGBA(image.Rect(0, 0, 300, 150))
	for y := 0; y < 150; y++ {
		for x := 0; x < 300; x++ {
			img.Set(x, y, color.RGBA{uint8(x / 2), uint8(y), 170, 255})
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	f.Close()
	app := New(newFakeSource(t))
	app.selected = "m:a"
	app.applyEvents(model.Session{Key: "m:a", Title: "生成图片与代码", CWD: dir, Engine: "codex", Status: "completed"}, []engine.Event{
		{Type: engine.TypeUser, Time: time.Now(), Text: engine.MessageWithImages("参考这个图片生成页面\n\n附件文件：\n- "+filepath.Join(dir, "brief.txt"), []string{path})},
		{Type: engine.TypeAssistant, Time: time.Now().Add(time.Second), Text: "已生成图片和代码。\n\n![预览](<" + path + ">)\n\n[打开页面](index.html)"},
	})
	for _, tab := range []int{0, 2} {
		app.tab = tab
		rendered := ui.Render(app.View, 1100, 800, 1)
		if rendered == nil {
			t.Fatal("empty render")
		}
		if out := os.Getenv("ONEAGENT_RENDER_DIR"); out != "" {
			name := "files.png"
			if tab == 0 {
				name = "attachments.png"
			}
			f, err := os.Create(filepath.Join(out, name))
			if err != nil {
				t.Fatal(err)
			}
			if err = png.Encode(f, rendered); err != nil {
				t.Fatal(err)
			}
			f.Close()
		}
	}
}

func TestRecoveredAttachmentsChangeEventSignature(t *testing.T) {
	before := []engine.Event{{Type: engine.TypeUser, Text: "look"}, {Type: engine.TypeAssistant, Text: "done"}}
	after := append([]engine.Event(nil), before...)
	after[0].Text = engine.MessageWithImages("look", []string{"/tmp/recovered.png"})
	if eventSignature(before) == eventSignature(after) {
		t.Fatal("poll ignored an attachment recovered in an earlier message")
	}
}
