package view

import (
	"context"
	"fmt"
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
	for _, tc := range []struct {
		dest, path string
		line       int
	}{
		{"src/main.go:12:3", "/repo/src/main.go", 12}, {"main.go:12", "/repo/main.go", 12},
		{"file:///tmp/a%20b.pdf", "/tmp/a b.pdf", 0}, {"sandbox:/mnt/data/chart.png", "/mnt/data/chart.png", 0},
		{"/repo/app.go#L10", "/repo/app.go", 10}, {"docs/a(b).md", "/repo/docs/a(b).md", 0},
		{"file:///tmp/report%20draft.md#L42C3", "/tmp/report draft.md", 42},
		{"sandbox:/mnt/data/report.md:42", "/mnt/data/report.md", 42},
		{"https://example.com/report.pdf#L42", "", 0}, {"javascript:alert(1)", "", 0}, {"#heading", "", 0}, {"file://other/tmp/a.png", "", 0},
	} {
		path, line, ok := fileTargetAtLine(tc.dest, "/repo")
		if path != tc.path || line != tc.line || ok != (tc.path != "") {
			t.Errorf("%q => %q, %d, %v; want %q, %d", tc.dest, path, line, ok, tc.path, tc.line)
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
	files := resolveSessionFiles(d.Session, sessionFileRefs(d), nil)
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

func TestMissingImageUsesLocalFileOnlyOnOwningMachine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preview shot.png")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	err = png.Encode(f, image.NewRGBA(image.Rect(0, 0, 32, 16)))
	if closeErr := f.Close(); err != nil || closeErr != nil {
		t.Fatalf("write test image: %v, %v", err, closeErr)
	}
	body := "截图\n\n![预览](<" + path + ">)"
	parts, _ := engine.MessageParts(body)
	for _, remote := range []bool{false, true} {
		app := New(newFakeSource(t))
		session := model.Session{Key: app.selected, Remote: remote, CWD: t.TempDir()}
		block := &model.Block{Kind: model.BlockAssistant, Text: body, Parts: parts}
		turn := &model.Turn{ID: "test-image", Blocks: []*model.Block{block}}
		detail := &model.Detail{Session: session, Turns: []*model.Turn{turn}}
		app.detail = detail
		app.configureMarkdown()
		window := ui.NewTester(func(c *ui.Context) {
			app.markdownParts(c, transcriptView{turn: turn, detail: detail, md: &app.md}, block, body, parts, false)
		}, 700, 500)
		window.Frame()
		if loaded := app.images[path].src != nil; loaded == remote || window.HasText("源图片已缺失") != remote {
			t.Fatalf("remote=%v loaded=%v text=%v", remote, loaded, window.Texts())
		}
	}
}

func TestOrdinaryChatFileLinkOpensAndCopiesWithoutIcon(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(path, []byte("验证记录"), 0o600); err != nil {
		t.Fatal(err)
	}
	src := newFakeSource(t)
	src.rows[0].CWD = dir
	src.events["m:a"] = []engine.Event{
		{Type: engine.TypeUser, Text: "把结果记录下来。"},
		{Type: engine.TypeAssistant, Text: "详见 [说明](https://example.com)。\n\n[工作记录](notes.txt:42)"},
	}
	app := New(src)
	app.openSession("m:a")
	w := ui.NewTester(app.View, 1120, 760)
	w.Frame()
	const introduction = "详见 说明。"
	const text = introduction + "\n工作记录"
	const withIcon = "\uFFFC\u2060工作记录"
	r, ok := w.Find(introduction)
	if !ok || !w.HasText(withIcon) {
		t.Fatalf("expected the icon only on the file link: %v", w.Texts())
	}
	x, y := r.X+4, r.Y+r.H/2
	w.ClickAt(x, y)
	w.Key(ui.Cmd, ui.KeyA)
	w.Key(ui.Cmd, ui.KeyC)
	if got := w.Clipboard(); got != text {
		t.Fatalf("clipboard = %q, want %q", got, text)
	}
	w.RightClickAt(x, y)
	if err := w.Click("引用到会话"); err != nil {
		t.Fatal(err)
	}
	if len(app.quotes) != 1 || app.quotes[0].Text != text {
		t.Fatalf("quote = %+v, want %q", app.quotes, text)
	}
	if err := w.Click("保存注释"); err != nil {
		t.Fatal(err)
	}
	link, ok := w.Find(withIcon)
	if !ok {
		t.Fatal("missing file link")
	}
	w.ClickAt(link.X+8, link.Y+link.H/2)
	if app.filePane == nil || app.filePane.preview == nil {
		t.Fatal("file link did not open a preview")
	}
	if got := app.filePane.preview.path; got != path {
		t.Fatalf("opened %q, want %q", got, path)
	}
	app.filePane = nil
	app.setTheme(paperPalette)
	w.Frame()
	if !w.HasText("工作记录") || w.HasText(withIcon) {
		t.Fatalf("paper links should keep their own treatment: %v", w.Texts())
	}
	app.setTheme("enconvo-dark")
	w.Frame()
	if !w.HasText(withIcon) {
		t.Fatalf("dark chat should restore the icon: %v", w.Texts())
	}
}

func TestFileLinkJumpsToLineAcrossAppearances(t *testing.T) {
	dir := t.TempDir()
	var content strings.Builder
	for i := 1; i <= 140; i++ {
		fmt.Fprintf(&content, "第 %03d 行验证文本\n", i)
	}
	path := filepath.Join(dir, "notes.md")
	if err := os.WriteFile(path, []byte(content.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, theme := range []string{defaultPalette, "enconvo-dark", paperPalette} {
		t.Run(theme, func(t *testing.T) {
			src := newFakeSource(t)
			src.rows[0].CWD = dir
			src.events["m:a"] = []engine.Event{
				{Type: engine.TypeUser, Text: "核对两处记录"},
				{Type: engine.TypeAssistant, Text: "[第 42 行](notes.md:42)\n\n[第 108 行](notes.md#L108)\n\n[第 200 行](notes.md:200)"},
			}
			app := New(src)
			app.openSession("m:a")
			app.setTheme(theme)
			w := ui.NewTester(app.View, 1450, 760)
			w.Frame()
			check := func(line int) {
				t.Helper()
				p := app.filePane
				if p == nil || p.preview == nil || p.preview.path != path || p.preview.code == nil || p.format != 1 {
					t.Fatal("line link did not open Markdown source")
				}
				code := p.preview.code
				first, last := code.VisibleLines()
				if code.CursorPos().Line != line-1 || first > line-1 || last < line-1 {
					t.Fatalf("line %d, cursor %v, viewport %d–%d", line, code.CursorPos(), first+1, last+1)
				}
				bg := code.LineBackgrounds
				if theme == paperPalette {
					if len(bg) != 0 || !code.NoActiveLine {
						t.Fatal("paper preview added a line highlight")
					}
				} else if len(bg) != 1 || bg[0].First != line-1 || bg[0].Last != line-1 || bg[0].Color.A == 0 {
					t.Fatalf("line %d backgrounds: %+v", line, bg)
				}
			}
			clickLink := func(label string) {
				t.Helper()
				if theme != paperPalette {
					label = "\uFFFC\u2060" + label
				}
				r, ok := w.Find(label)
				if !ok {
					t.Fatalf("missing link %q: %v", label, w.Texts())
				}
				w.ClickAt(r.X+8, r.Y+r.H/2)
				w.Frame()
			}
			clickLink("第 42 行")
			check(42)
			clickLink("第 108 行")
			check(108)
			clickLink("第 200 行")
			if !w.HasText("第 200 行不在当前文件预览范围内") || len(app.filePane.preview.code.LineBackgrounds) != 0 {
				t.Fatal("out-of-range link should report the requested line without highlighting another line")
			}
		})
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
			if app.filePane != nil || app.results.preview == nil || app.results.preview.image == nil {
				t.Fatal("image did not open in a dialog")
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
	clickAccess(t, window, "展开或收起文件栏")
	for _, label := range []string{"internal", "config.go"} {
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
	if app.filePane.dir.path != root || app.filePane.preview == nil || app.filePane.preview.path != path {
		t.Fatalf("going up should browse parent while preserving preview: dir=%+v preview=%+v", app.filePane.dir, app.filePane.preview)
	}
	if !window.HasText("定位") {
		t.Fatal("preview header should show locate action after leaving file directory")
	}
	if err := window.Click("关闭预览"); err != nil {
		t.Fatal(err)
	}
	if app.filePane == nil || app.filePane.preview != nil || app.filePane.dir.path != root {
		t.Fatal("closing preview with directory open should return to directory drawer")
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
	narrow := ui.NewTester(app.View, 1400, 520)
	clickAccess(t, narrow, "展开或收起文件栏")
	for _, label := range []string{"internal", "config.go"} {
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
	window := ui.NewTester(app.View, 1400, 760)
	window.Frame()
	if !window.HasText("Markdown 正文") || len(p.renderer.Code) == 0 {
		t.Fatal("Markdown did not open in rendered mode with the chat code renderers")
	}
	if err := window.Click("源码"); err != nil {
		t.Fatal(err)
	}
	if !p.listCollapsed || p.dir != nil || window.HasText("工作目录") {
		t.Fatal("opening a conversation link expanded the directory")
	}
	clickAccess(t, window, "展开或收起文件栏")
	if p.listCollapsed || p.dir == nil || p.dir.path != root || p.preview == nil {
		t.Fatal("header did not open workspace beside preview")
	}
	clickAccess(t, window, "展开或收起文件栏")
	window.Frame()
	editor := p.preview.code
	app.checkPreview(p, p.preview)
	if p.preview.change != "" {
		t.Fatal("initial watch reported a change")
	}
	write("# 已更新一次\n")
	app.checkPreview(p, p.preview)
	window.Frame()
	if !window.HasText("文件已更新") || !strings.Contains(editor.Buffer.String(), "Markdown 正文") {
		t.Fatal("preview changed before confirmation")
	}
	write("# 已更新\n")
	clickAccess(t, window, "加载最新版")
	if window.HasText("文件已更新") {
		t.Fatal("banner still visible after load")
	}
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

func TestLocalMediaKeepsExistingPane(t *testing.T) {
	dir := t.TempDir()
	picture := filepath.Join(dir, "chart.svg")
	if err := os.WriteFile(picture, []byte(`<svg width="14" height="14" viewBox="0 0 14 14"><circle cx="7" cy="7" r="5"/></svg>`), 0600); err != nil {
		t.Fatal(err)
	}
	a := New(newFakeSource(t))
	p := a.showFiles(workspaceFiles)
	a.readPanelPath(p, dir, true)
	w := ui.NewTester(a.View, 1200, 800)
	w.Frame()
	a.readPanelPath(p, picture, false)
	w.Frame()
	if a.results.preview == nil || a.results.preview.image == nil || p.preview != nil || p.dir.path != dir {
		t.Fatal("image replaced the file panel")
	}
	openPos, ok := w.Find("用系统应用打开")
	closePos, canClose := w.Find("关闭预览")
	if !ok || !canClose || openPos.X < 800 || closePos.X <= openPos.X || openPos.Y > 80 || closePos.Y+closePos.H/2 != openPos.Y+openPos.H/2 || closePos.W > 34 {
		t.Fatalf("unexpected image controls %+v %+v", openPos, closePos)
	}
	if err := w.Click("关闭预览"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if a.results.preview != nil || a.filePane != p {
		t.Fatal("closing the image changed the underlying panel")
	}
	for _, cmd := range []string{"open", "xdg-open"} {
		if err := os.WriteFile(filepath.Join(dir, cmd), []byte("#!/bin/sh\nprintf '%s' \"$1\" > \"$OUT\"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(dir, "out")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("OUT", out)
	target := filepath.Join(dir, "demo #1.HTML")
	if err := os.WriteFile(target, []byte("<p>hello</p>"), 0600); err != nil {
		t.Fatal(err)
	}
	a.openSessionFile(a.detail.Session, target)
	waitUntil(t, a, "HTML open", func() bool {
		data, _ := os.ReadFile(out)
		return strings.HasPrefix(string(data), "file:///") && strings.HasSuffix(string(data), "/demo%20%231.HTML")
	})
	if a.filePane != p || p.preview != nil || a.results.preview != nil {
		t.Fatal("HTML appeared in the session viewer")
	}
}
