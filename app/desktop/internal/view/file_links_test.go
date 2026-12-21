package view

import (
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

func TestFilePanelPlanALayoutLocateAndRelativePath(t *testing.T) {
	base := t.TempDir()
	dynamo := filepath.Join(base, "dynamo")
	arsenal := filepath.Join(base, "arsenal-dynamo")
	ctrlDir := filepath.Join(dynamo, "deploy", "operator", "internal", "controller")
	pkgDir := filepath.Join(arsenal, "pkg")
	for _, d := range []string{ctrlDir, pkgDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Create 45 files so target sits deep in the list and needs scrolling.
	for i := 0; i < 45; i++ {
		name := fmt.Sprintf("dgd_%02d_reconciler.go", i)
		if err := os.WriteFile(filepath.Join(ctrlDir, name), []byte("package controller\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(ctrlDir, "dgd_32_reconciler.go")
	if err := os.WriteFile(target, []byte("package controller\n\nfunc Reconcile() error {\n\treturn nil\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "router.go"), []byte("package pkg\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	src := newFakeSource(t)
	src.rows[0].CWD = dynamo
	src.rows[0].Workspace = "dynamo-ws"
	src.events["m:a"] = []engine.Event{
		{Type: engine.TypeUser, Text: "检查 reconciler 逻辑"},
		{Type: engine.TypeAssistant, Text: "请查看 [reconciler](deploy/operator/internal/controller/dgd_32_reconciler.go:3)。"},
	}
	app := New(src)
	app.workspaces = []source.Workspace{{Name: "dynamo-ws", Path: dynamo, Paths: []string{dynamo, arsenal}}}
	app.openSession("m:a")
	app.setTheme(paperPalette)
	// Simulate user having dragged the preview panel very wide before.
	app.fileSplit = 22

	w := ui.NewTester(app.View, 1440, 820)
	w.Frame()

	// State 1: clicking a file link opens preview with left list collapsed by default,
	// and shows the multi-root relative directory path directly in the preview header.
	app.openSessionFileAtLine(app.detail.Session, target, 3)
	w.Frame()
	p := app.filePane
	if p == nil || p.preview == nil || p.preview.path != target || !p.listCollapsed {
		t.Fatalf("state 1 failed: pane=%+v", p)
	}
	wantRel := "dynamo/deploy/operator/internal/controller"
	if !w.HasText(wantRel) {
		t.Fatalf("preview header missing relative dir %q; texts=%v", wantRel, w.Texts())
	}
	saveRenderIfRequested(t, w, "plan-a-state1-collapsed.png")

	// State 2: clicking the relative path (or 展开文件栏) expands left list directly
	// to target's parent directory and scrolls the deep item into view.
	if err := w.Click("展开文件栏"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if p.listCollapsed || p.dir == nil || p.dir.path != ctrlDir {
		t.Fatalf("state 2 did not locate file directory: collapsed=%v dir=%+v", p.listCollapsed, p.dir)
	}
	first, last := p.list.Visible()
	targetIdx := -1
	for i, e := range p.dir.entries {
		if e.Name() == filepath.Base(target) {
			targetIdx = i
			break
		}
	}
	if targetIdx < 0 || targetIdx < first || targetIdx > last {
		t.Fatalf("target row %d not scrolled into view [%d, %d]", targetIdx, first, last)
	}
	if p.listSplitWidth > fileListWidthMax {
		t.Fatalf("left list width %v exceeded cap %v", p.listSplitWidth, fileListWidthMax)
	}
	if w.HasText("定位") {
		t.Fatal("locate button should stay hidden when left list already shows file directory")
	}
	saveRenderIfRequested(t, w, "plan-a-state2-located.png")

	// State 3: switching to another workspace root or directory preserves the preview
	// and reveals the 定位 button.
	if err := w.Click("arsenal-dynamo"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if p.dir == nil || p.dir.path != arsenal || p.preview == nil || p.preview.path != target {
		t.Fatalf("state 3 lost preview or failed root switch: dir=%+v preview=%+v", p.dir, p.preview)
	}
	if !w.HasText("定位") {
		t.Fatalf("state 3 missing 定位 button: %v", w.Texts())
	}
	if err := w.Click("pkg"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if p.dir.path != pkgDir || p.preview == nil || p.preview.path != target {
		t.Fatalf("state 3 subfolder switch disturbed preview: dir=%+v preview=%+v", p.dir, p.preview)
	}
	saveRenderIfRequested(t, w, "plan-a-state3-switch-dir.png")

	// Clicking 定位 pulls the left directory bar straight back to target.
	if err := w.Click("定位"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if p.dir.path != ctrlDir || p.preview.path != target {
		t.Fatalf("定位 did not jump back to %q: dir=%+v", ctrlDir, p.dir)
	}

	// State 4: closing preview shrinks the right panel to a bounded narrow drawer
	// even though fileSplit was 22 (78% right pane).
	if err := w.Click("关闭预览"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if p.preview != nil || !app.directoryDrawerOnly() {
		t.Fatalf("state 4 did not enter directory drawer mode: preview=%+v", p.preview)
	}
	closeBtn, ok := w.Find("关闭文件面板")
	tabBtn, okTab := w.Find("工作目录")
	if !ok || !okTab {
		t.Fatalf("state 4 drawer controls missing: %v", w.Texts())
	}
	drawerW := (closeBtn.X + closeBtn.W) - tabBtn.X + 24
	if drawerW > fileDrawerWidthMax+20 {
		t.Fatalf("state 4 drawer stretched too wide: measured≈%v (fileSplit=%v)", drawerW, app.fileSplit)
	}
	if app.fileSplit != 22 {
		t.Fatalf("state 4 should preserve fileSplit for preview mode, got %v", app.fileSplit)
	}
	saveRenderIfRequested(t, w, "plan-a-state4-drawer.png")
}

func TestPlainTextAndInlineCodeFileLinksOpenLocalFiles(t *testing.T) {
	base := t.TempDir()
	dynamo := filepath.Join(base, "dynamo")
	arsenal := filepath.Join(base, "arsenal-dynamo")
	ctrlFile := filepath.Join(dynamo, "deploy", "operator", "internal", "controller", "dgd_grove_workloads_reconciler.go")
	hashFile := filepath.Join(dynamo, "deploy", "operator", "internal", "dynamo", "hash.go")
	siblingFile := filepath.Join(arsenal, "pkg", "router.go")
	for _, f := range []string{ctrlFile, hashFile, siblingFile} {
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("package demo\n// line 2\n// line 3\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	prompt := "groveWorkloadsReconciler.Reconcile（deploy/operator/internal/controller/dgd_grove_workloads_reconciler.go）" +
		"会调用 planUnsupportedWorkerHashTransition，用 ComputeDGDWorkersSpecHash（deploy/operator/internal/dynamo/hash.go:3）" +
		"根据新镜像重算一个 8 位 hash，另见 `arsenal-dynamo/pkg/router.go:2` 与 https://example.com/deploy/operator/internal/dynamo/hash.go 。"

	src := newFakeSource(t)
	src.rows[0].CWD = dynamo
	src.rows[0].Workspace = "dynamo-ws"
	src.events["m:a"] = []engine.Event{
		{Type: engine.TypeUser, Text: "解释一下 Reconcile 和 hash"},
		{Type: engine.TypeAssistant, Text: prompt},
	}
	app := New(src)
	app.workspaces = []source.Workspace{{Name: "dynamo-ws", Path: dynamo, Paths: []string{dynamo, arsenal}}}
	app.openSession("m:a")

	w := ui.NewTester(app.View, 1400, 800)
	w.Frame()

	// Non-existent symbol name must NOT receive a file icon/link.
	if w.HasText("\uFFFC\u2060groveWorkloadsReconciler.Reconcile") {
		t.Fatal("Go symbol name was falsely turned into a file link")
	}

	// Clicking the Chinese-parenthesized plain-text path opens the local file.
	link1 := "\uFFFC\u2060deploy/operator/internal/controller/dgd_grove_workloads_reconciler.go"
	r1, ok := w.Find(link1)
	if !ok {
		t.Fatalf("missing plain-text file link %q in texts=%v", link1, w.Texts())
	}
	w.ClickAt(r1.X+8, r1.Y+r1.H/2)
	w.Frame()
	if app.filePane == nil || app.filePane.preview == nil || app.filePane.preview.path != ctrlFile {
		t.Fatalf("clicking plain-text path did not open %q: %+v", ctrlFile, app.filePane)
	}
	if !app.filePane.listCollapsed {
		t.Fatal("opening a message file link should keep the directory bar collapsed by default")
	}

	// Clicking the second parenthesized path with :3 opens hash.go at line 3.
	link2 := "\uFFFC\u2060deploy/operator/internal/dynamo/hash.go:3"
	r2, ok := w.Find(link2)
	if !ok {
		t.Fatalf("missing line-numbered plain-text file link %q in texts=%v", link2, w.Texts())
	}
	w.ClickAt(r2.X+8, r2.Y+r2.H/2)
	w.Frame()
	if app.filePane.preview == nil || app.filePane.preview.path != hashFile || app.filePane.preview.targetLine != 3 {
		t.Fatalf("clicking line link did not open %q:3: %+v", hashFile, app.filePane.preview)
	}

	// Clicking the inline code sibling-repo path opens arsenal-dynamo/pkg/router.go:2.
	r3, ok := w.Find("arsenal-dynamo/pkg/router.go:2")
	if !ok {
		t.Fatalf("missing inline code file link in texts=%v", w.Texts())
	}
	w.ClickAt(r3.X+8, r3.Y+r3.H/2)
	w.Frame()
	if app.filePane.preview == nil || app.filePane.preview.path != siblingFile || app.filePane.preview.targetLine != 2 {
		t.Fatalf("clicking inline code link did not open %q:2: %+v", siblingFile, app.filePane.preview)
	}

	// Selecting all and copying preserves clean plain text without Markdown link syntax.
	saveRenderIfRequested(t, w, "plain-text-file-links.png")
	app.filePane = nil
	w.Frame()
	var msgRect ui.Rect
	foundMsg := false
	for _, txt := range w.Texts() {
		if strings.Contains(txt, "groveWorkloadsReconciler.Reconcile") {
			if r, ok := w.Find(txt); ok {
				msgRect, foundMsg = r, true
				break
			}
		}
	}
	if !foundMsg {
		t.Fatalf("message text not found in %v", w.Texts())
	}
	w.ClickAt(msgRect.X+4, msgRect.Y+msgRect.H/2)
	w.Key(ui.Cmd, ui.KeyA)
	w.Key(ui.Cmd, ui.KeyC)
	gotClip := w.Clipboard()
	if strings.Contains(gotClip, "file://") || strings.Contains(gotClip, "](") {
		t.Fatalf("copied text leaked synthetic link markdown: %q", gotClip)
	}
	if !strings.Contains(gotClip, "deploy/operator/internal/controller/dgd_grove_workloads_reconciler.go") {
		t.Fatalf("copied text lost original path: %q", gotClip)
	}

	// Remote session must never probe or linkify local files.
	remoteSrc := newFakeSource(t)
	remoteSrc.rows[0].CWD = dynamo
	remoteSrc.rows[0].Remote = true
	remoteSrc.rows[0].Machine = "gpu-1"
	remoteSrc.events["m:a"] = []engine.Event{
		{Type: engine.TypeAssistant, Text: prompt},
	}
	remoteApp := New(remoteSrc)
	remoteApp.openSession("m:a")
	rw := ui.NewTester(remoteApp.View, 1200, 760)
	rw.Frame()
	if rw.HasText(link1) || rw.HasText(link2) {
		t.Fatalf("remote session linkified local filesystem paths: %v", rw.Texts())
	}
}

func TestPreviewRelativeDirFormatsSingleMultiAndExternal(t *testing.T) {
	base := t.TempDir()
	dynamo := filepath.Join(base, "dynamo")
	arsenal := filepath.Join(base, "arsenal-dynamo")
	app := New(newFakeSource(t))
	scope := fileScope{key: "m:a", cwd: dynamo}
	p := &filePanel{scope: scope}

	// Single-root session: relative to CWD without duplicating root name.
	got := app.previewRelativeDir(p, scope, filepath.Join(dynamo, "components", "src", "dynamo", "sglang", "utils", "sglang_prepost.py"))
	if got != "components/src/dynamo/sglang/utils" {
		t.Fatalf("single-root rel dir = %q", got)
	}
	// File directly in root: shows root directory basename.
	got = app.previewRelativeDir(p, scope, filepath.Join(dynamo, "README.md"))
	if got != "dynamo" {
		t.Fatalf("root-level file dir = %q", got)
	}
	// Multi-root workspace: prefixes matched root name so sibling repos stay distinct.
	app.workspaces = []source.Workspace{{Name: "ws", Path: dynamo, Paths: []string{dynamo, arsenal}}}
	got = app.previewRelativeDir(p, scope, filepath.Join(arsenal, "pkg", "router.go"))
	if got != "arsenal-dynamo/pkg" {
		t.Fatalf("multi-root rel dir = %q", got)
	}
}

func saveRenderIfRequested(t *testing.T, w *ui.Tester, name string) {
	t.Helper()
	out := os.Getenv("ONEAGENT_RENDER_DIR")
	if out == "" {
		return
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(out, name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, w.Image()); err != nil {
		t.Fatal(err)
	}
}

func TestDirectoryLinkKeepsMarkdownPreviewUsable(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "doc.md")
	if err := os.WriteFile(file, []byte("[sub](sub)"), 0600); err != nil {
		t.Fatal(err)
	}
	src := newFakeSource(t)
	src.rows[0].CWD = root
	a := New(src)
	a.openSession("m:a")
	a.openFile(file)
	p := a.filePane
	old := p.preview
	p.format = 1
	a.openMessageLink(&a.md, a.detail.Session, "sub")
	if p.preview != old || p.listCollapsed || p.dir == nil || p.dir.path != sub || p.format != 1 {
		t.Errorf("directory link changed preview or failed to navigate: dir=%v format=%d", p.dir, p.format)
	}
	p.renderer.OnLink("#still-active")
	if p.renderer.Anchor != "#still-active" {
		t.Error("preview links stopped working after directory navigation")
	}
	a.toggleFileList()
	a.toggleFileList()
	w := ui.NewTester(a.View, 1000, 700)
	w.Frame()
	if p.dir.path != root {
		t.Errorf("reopening list did not reveal file: %s", p.dir.path)
	}
	saveRenderIfRequested(t, w, "narrow-preview.png")
	left, ok := w.Find("收起文件栏")
	right, ok2 := w.Find("关闭预览")
	if !ok || !ok2 || right.X-left.X < 200 {
		t.Errorf("insufficient preview width: list=%v preview=%v", left, right)
	}
	drag := func(dx float32) {
		x := a.sidebarWidth + 1 + (1000-a.sidebarWidth-2)*a.previewSplit(1000-a.sidebarWidth)/100
		w.Move(x, 300)
		w.Press(x, 300)
		w.Move(x+dx, 300)
		w.Release(x+dx, 300)
		w.Frame()
	}
	drag(48)
	if a.fileSplit != fileSplitDefault {
		t.Errorf("drag past limit changed saved width to %v", a.fileSplit)
	}
	drag(-48)
	if a.fileSplit >= a.maxPreviewSplit(700) {
		t.Errorf("valid drag ignored: %v", a.fileSplit)
	}
}

func TestWorkspaceFileResolutionAcrossViews(t *testing.T) {
	base := t.TempDir()
	root, sibling := filepath.Join(base, "repo"), filepath.Join(base, "other")
	for _, d := range []string{root, sibling} {
		if err := os.Mkdir(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"设计.md", "数据.go", "router.go", "report notes.md"} {
		if err := os.WriteFile(filepath.Join(sibling, path), []byte("text"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	src := newFakeSource(t)
	src.rows[0].CWD, src.rows[0].Workspace = root, "ws"
	body := "参考（设计.md）和 other/router.go:2、" + "`other/数据.go` [link](other/report%20notes.md#L5)"
	src.events["m:a"] = []engine.Event{{Type: engine.TypeAssistant, Text: body}}
	a := New(src)
	a.workspaces = []source.Workspace{{Name: "broad", Path: base}, {Name: "ws", Paths: []string{root, sibling}}}
	a.openSession("m:a")
	s := a.detail.Session
	roots := a.sessionFileRoots(s)
	var page paperPage
	page.prepareFor(a, "msg", 0, body, roots)
	for _, name := range []string{"设计.md", "router.go"} {
		if !strings.Contains(page.display, localFileURL(filepath.Join(sibling, name), 0)) {
			t.Errorf("missing link to %s: %s", name, page.display)
		}
	}
	a.openMessageLink(&a.md, s, "other/report%20notes.md#L5")
	if p := a.filePane.preview; p.path != filepath.Join(sibling, "report notes.md") || p.targetLine != 5 {
		t.Errorf("wrong explicit link: %s:%d", p.path, p.targetLine)
	}
	p := a.showFiles(conversationFiles)
	p.listCollapsed = false
	w := ui.NewTester(a.View, 1400, 800)
	w.Frame()
	if len(p.files) != 4 {
		t.Errorf("session files missing: %v", p.files)
	}
	for _, f := range p.files {
		if filepath.Dir(f.Path) != sibling {
			t.Errorf("incorrect workspace: %v", f)
		}
	}
}

func TestDirectoryBrowseWhileFileLoads(t *testing.T) {
	root := t.TempDir()
	src := newFakeSource(t)
	src.rows[0].CWD = root
	a := New(src)
	a.openSession("m:a")
	p := a.showFiles(workspaceFiles)
	file := &panelPath{path: filepath.Join(root, "doc.md"), loading: true}
	p.opening, p.preview = file, file
	a.openPanelDirectory(p, root, "")
	if p.preview != file {
		t.Fatal("browsing a directory cancelled the file being opened")
	}
	a.finishPanelOpen(p, file, nil, panelPath{path: file.path, markdown: "# Done"}, true)
	if p.preview != file || file.loading || p.dir.path != root {
		t.Fatal("file read failed to settle beside the chosen directory")
	}

	first := &panelPath{path: filepath.Join(root, "sub", "first.md"), loading: true}
	folder := &panelPath{path: root, loading: true}
	for _, dirFirst := range []bool{false, true} {
		first.loading = true
		p.dir, p.preview, p.opening = nil, first, folder
		finishFile := func() { a.finishPanelOpen(p, first, nil, panelPath{path: first.path, markdown: "# First"}, true) }
		finishDir := func() { a.finishPanelOpen(p, folder, nil, panelPath{path: root, directory: true}, true) }
		if dirFirst {
			finishDir()
			finishFile()
		} else {
			finishFile()
			finishDir()
		}
		if p.preview != first || first.loading || p.dir == nil || p.dir.path != root {
			t.Fatalf("lost file or directory (directory first=%t)", dirFirst)
		}
	}
}

func TestPlainFileRefreshOnSameMessage(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "设计.md")
	const text = "见（设计.md）。"
	a := New(newFakeSource(t))
	var page paperPage
	check := func(want bool) {
		t.Helper()
		page.prepareFor(a, "a", 0, text, []string{dir})
		if strings.Contains(page.display, localFileURL(path, 0)) != want {
			t.Fatalf("linked=%t: %s", want, page.display)
		}
	}
	check(false)
	if err := os.WriteFile(path, []byte("doc"), 0600); err != nil {
		t.Fatal(err)
	}
	check(true)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestFileLinkReviewBoundaries(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	nested := filepath.Join(root, filepath.Base(root), "README.md")
	absolute := filepath.Join(root, "报告.md")
	for _, file := range []string{filepath.Join(root, "README.md"), nested, absolute, filepath.Join(root, "k8s.io", "设计.md"), filepath.Join(root, ".gitignore")} {
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("ok"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	roots := []string{root, other}
	rel := filepath.Base(root) + "/README.md"
	if got := workspaceFileTarget(rel, nested, roots); got != nested {
		t.Errorf("workspace shadowed CWD: %s", got)
	}
	a := New(newFakeSource(t))
	for raw, want := range map[string]string{"打开" + absolute: absolute, "查看./README.md": "./README.md", "修改.gitignore": ".gitignore", "参考（k8s.io/设计.md）": "k8s.io/设计.md", rel: rel} {
		var page paperPage
		page.prepareFor(a, "msg", 0, raw, roots)
		path := want
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		if !strings.Contains(page.display, "["+want+"](<"+localFileURL(path, 0)+">)") {
			t.Errorf("wrong link in %s", page.display)
		}
	}
	a.openSession("m:a")
	a.openFile(absolute)
	p := a.filePane
	a.toggleFileList()
	request := a.fileRequest
	a.openPanelDirectory(p, root, absolute)
	if a.fileRequest != request {
		t.Error("directory reveal invalidated an unrelated file request")
	}
	a.openFile(filepath.Join(root, "missing", "doc.md"))
	if p.dir.path != root || p.preview.message == "" {
		t.Error("missing file replaced valid directory")
	}
}

func TestCachedFileLinksRefreshWithoutFlicker(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "new.go")
	a := New(newFakeSource(t))
	a.openSession("m:a")
	a.fileStatCache = &localFileStatCache{}
	var page paperPage
	check := func(want bool) {
		t.Helper()
		page.prepareFor(a, "msg", 0, "见 new.go", []string{dir})
		if strings.Contains(page.display, localFileURL(path, 0)) != want {
			t.Fatalf("linked=%t: %s", want, page.display)
		}
		a.flushFileStats()
	}
	check(false)
	if err := os.WriteFile(path, []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	a.applyEvents(a.detail.Session, []engine.Event{{Type: engine.TypeToolResult}})
	check(false)
	check(true)
	a.invalidateLocalFileStatCache()
	check(true)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	a.invalidateLocalFileStatCache()
	check(true)
	check(false)
}
