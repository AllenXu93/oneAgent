package view

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

func TestMessageFileMenuAndSystemOpen(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS Finder")
	}
	root := t.TempDir()
	other := t.TempDir()
	appPath := filepath.Join(other, "示例 Demo.app")
	if err := os.Mkdir(appPath, 0700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "args")
	if err := os.WriteFile(filepath.Join(root, "open"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$OPEN_LOG\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root)
	t.Setenv("OPEN_LOG", log)
	f := newFakeSource(t)
	f.rows[0].CWD = root
	f.events["m:a"] = []engine.Event{{Type: engine.TypeAssistant, Text: "[打开应用](示例%20Demo.app)\n\n[报告](report.pdf#L7)\n\n[源文件](notes.go:12)"}}
	a := New(f)
	a.workspaces = []source.Workspace{{Name: f.rows[0].Workspace, Path: root, Paths: []string{root, other}}}
	w := ui.NewTester(a.View, 1160, 780)
	w.Frame()
	link := func(label string) ui.Rect {
		t.Helper()
		r, ok := w.Find("\uFFFC\u2060" + label)
		if !ok {
			t.Fatalf("missing %s: %v", label, w.Texts())
		}
		return r
	}
	choose := func(label string) {
		t.Helper()
		r := link("打开应用")
		w.RightClickAt(r.X+18, r.Y+r.H/2)
		if err := w.ChooseMenuItem(label); err != nil {
			t.Fatalf("menu %v: %v", w.Menu(), err)
		}
		w.Frame()
	}
	check := func(want string) {
		t.Helper()
		got, err := os.ReadFile(log)
		if err != nil || string(got) != want+"\n" {
			t.Fatalf("system open %q err=%v want %q, UI error %q", got, err, want, a.sendErr)
		}
	}
	choose("复制路径")
	if w.Clipboard() != appPath {
		t.Fatalf("copied path %q", w.Clipboard())
	}
	choose("在 Finder 中显示")
	check("-R\n" + appPath)
	choose("打开文件")
	check(localFileURL(appPath, 0))
	r := link("报告")
	w.ClickAt(r.X+10, r.Y+r.H/2)
	w.Frame()
	check(localFileURL(filepath.Join(root, "report.pdf"), 0))
	if a.filePane != nil {
		t.Fatal("system document opened as text")
	}
	r = link("源文件")
	w.RightClickAt(r.X+10, r.Y+r.H/2)
	if err := w.ChooseMenuItem("复制路径"); err != nil {
		t.Fatal(err)
	}
	if w.Clipboard() != filepath.Join(root, "notes.go") {
		t.Fatal("copy included source line")
	}
}

func TestMessageFileMenuRemoteCopyOnly(t *testing.T) {
	f := newFakeSource(t)
	s := f.rows[3]
	f.events[s.Key] = []engine.Event{{Type: engine.TypeAssistant, Text: "[远端文件](report%20final.pdf#L20)"}}
	a := New(f)
	a.openSession(s.Key)
	w := ui.NewTester(a.View, 1160, 780)
	w.Frame()
	r, ok := w.Find("\uFFFC\u2060远端文件")
	if !ok {
		t.Fatal(w.Texts())
	}
	w.RightClickAt(r.X+10, r.Y+r.H/2)
	if menu := w.Menu(); slices.Contains(menu, "打开文件") || slices.Contains(menu, revealFileLabel()) {
		t.Fatal(menu)
	}
	if err := w.ChooseMenuItem("复制路径"); err != nil {
		t.Fatal(err)
	}
	if w.Clipboard() != filepath.Join(s.CWD, "report final.pdf") {
		t.Fatal(w.Clipboard())
	}
}

func TestMessageFileOpenTypes(t *testing.T) {
	for _, ext := range []string{".sh", ".go", ".command", ".exe", ".md", ".png", ".zip", ""} {
		if opensWithSystem(ext) {
			t.Fatalf("should not launch %s", ext)
		}
	}
}
