package view

import (
	"context"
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
	"github.com/fsnotify/fsnotify"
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
	for _, preview := range []bool{false, true} {
		name := "attachments.png"
		if preview {
			app.openFile(path)
			if app.filePane == nil || app.filePane.preview.image == nil {
				t.Fatal("image did not open in the file panel")
			}
			name = "files.png"
		}
		rendered := ui.Render(app.View, 1100, 800, 1)
		if rendered == nil {
			t.Fatal("empty render")
		}
		if out := os.Getenv("ONEAGENT_RENDER_DIR"); out != "" {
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

func TestFilePanelBrowsesFoldersAndPreviewsText(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "internal")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(sub, "config.go")
	if err := os.WriteFile(path, []byte("package internal\n\nconst Name = \"example\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	app := New(newFakeSource(t))
	app.selected = "local"
	app.applyEvents(model.Session{Key: "local", CWD: root, Title: "工作区文件", Engine: "codex"}, []engine.Event{
		{Type: engine.TypeUser, Text: "帮我找到项目的默认配置。"},
		{Type: engine.TypeAssistant, Text: "默认配置在工作目录的 internal 子目录中。"},
	})
	window := ui.NewTester(app.View, 1120, 760)
	for _, label := range []string{"文件", "internal", "config.go"} {
		if err := window.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	pane := app.filePane
	if pane.dir.path != sub || pane.preview.path != path || pane.preview.code == nil || !pane.preview.code.ReadOnly {
		t.Fatalf("wrong directory or preview: %+v, %+v", pane.dir, pane.preview)
	}
	if out := os.Getenv("ONEAGENT_RENDER_DIR"); out != "" {
		f, err := os.Create(filepath.Join(out, "workspace-preview.png"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, window.Image()); err != nil {
			t.Fatal(err)
		}
	}
	if err := window.Click("上一级"); err != nil {
		t.Fatal(err)
	}
	if app.filePane.dir.path != root || app.filePane.preview != nil {
		t.Fatal("going up did not restore the parent listing")
	}

	app.openMessageLink(&app.md, app.detail.Session, "internal")
	if app.filePane.dir.path != sub || !app.filePane.dir.directory {
		t.Fatal("a folder link did not open the folder")
	}
	app.selected = "remote"
	app.applyEvents(model.Session{Key: "remote", CWD: root, Remote: true, Machine: "gpu-1"}, []engine.Event{
		{Type: engine.TypeAssistant, Text: "[配置](internal/config.go)"},
	})
	remote := app.showFiles(conversationFiles)
	app.readPanelPath(remote, path, false)
	if remote.dir != nil || remote.preview.code != nil || !strings.Contains(remote.preview.message, "gpu-1") {
		t.Fatal("the remote file panel accessed the local workspace")
	}

	app = New(newFakeSource(t))
	app.selected = "local"
	app.applyEvents(model.Session{Key: "local", CWD: root, Title: "工作区文件", Engine: "codex"}, nil)
	narrow := ui.NewTester(app.View, 760, 520)
	for _, label := range []string{"文件", "internal", "config.go"} {
		if err := narrow.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	pane = app.filePane
	preview := pane.preview
	before, ok := narrow.Find("关闭预览")
	if !ok {
		t.Fatal("preview was not visible")
	}
	if err := narrow.Click("收起文件栏"); err != nil {
		t.Fatal(err)
	}
	narrow.Frame()
	after, visible := narrow.Find("关闭预览")
	if app.filePane != pane || !pane.listCollapsed || pane.preview != preview ||
		narrow.HasText("工作目录") || !visible || after.X != before.X {
		t.Fatal("collapsing the files should leave the preview open on the right")
	}
	if err := narrow.Click("展开文件栏"); err != nil {
		t.Fatal(err)
	}
	narrow.Frame()
	if pane.listCollapsed || pane.dir.path != sub || pane.preview != preview || !narrow.HasText("工作目录") {
		t.Fatal("reopening the files should restore the directory and keep the preview")
	}
	for _, label := range []string{"收起文件栏", "关闭预览"} {
		if err := narrow.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	if app.filePane != nil {
		t.Fatal("closing the preview with the files collapsed should dismiss the empty pane")
	}
}

func TestMarkdownFilePreviewKeepsSourceOpenAfterReload(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "report.md")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("# Markdown 正文\n\n[附件](appendix.md)\n")
	app := New(newFakeSource(t))
	app.selected = "local"
	app.applyEvents(model.Session{Key: "local", CWD: root, Title: "工作区文件", Engine: "codex"}, nil)
	app.openFile(path)
	p := app.filePane
	window := ui.NewTester(app.View, 1200, 760)
	window.Frame()
	if !window.HasText("Markdown 正文") || len(p.renderer.Code) == 0 {
		t.Fatal("Markdown did not open in rendered mode with the chat code renderers")
	}
	if err := window.Click("源码"); err != nil {
		t.Fatal(err)
	}
	if err := window.Click("收起文件栏"); err != nil {
		t.Fatal(err)
	}
	window.Frame()
	editor := p.preview.code
	write("# 已更新\n")
	app.reloadPanelPath(p, p.preview, false)
	window.Frame()
	if !p.listCollapsed || p.format != 1 || p.preview.code != editor || editor.Buffer.String() != "# 已更新\n" {
		t.Fatal("live refresh replaced the editor or the selected source view")
	}
}

func TestFileWatchTracksAtomicReplacement(t *testing.T) {
	dir := t.TempDir()
	preview := filepath.Join(dir, "report.md")
	staged := filepath.Join(dir, "report.tmp")
	for _, path := range []string{preview, staged} {
		if err := os.WriteFile(path, []byte(filepath.Base(path)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w := filePanelWatch{dir: dir, preview: preview}
	if w.changed(fsnotify.Event{Name: staged, Op: fsnotify.Write}) != 0 {
		t.Fatal("an unrelated file write should not reload the directory or preview")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	changes := make(chan uint8, 4)
	go watchLocalPaths(ctx, []string{dir}, watchDirectory|watchPreview, w.changed, func(changed uint8) {
		select {
		case changes <- changed:
		case <-ctx.Done():
		}
	})
	select {
	case <-changes:
	case <-ctx.Done():
		t.Fatal("file watch did not start")
	}
	if err := os.Rename(staged, preview); err != nil {
		t.Fatal(err)
	}
	var mask uint8
	for mask != watchDirectory|watchPreview {
		select {
		case change := <-changes:
			mask |= change
		case <-ctx.Done():
			t.Fatalf("atomic save did not update directory and preview: %b", mask)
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
