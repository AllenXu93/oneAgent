package main

import (
	"context"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestPathWithDirs(t *testing.T) {
	sep := string(os.PathListSeparator)
	cases := []struct {
		name string
		path string
		dirs []string
		want string
	}{
		{"empty path", "", []string{"/a", "/b"}, "/a" + sep + "/b"},
		{"appends missing", "/usr/bin" + sep + "/bin", []string{"/a"}, "/usr/bin" + sep + "/bin" + sep + "/a"},
		{"leaves an existing dir in place", "/a" + sep + "/usr/bin", []string{"/a"}, "/a" + sep + "/usr/bin"},
		{"adds a dir once", "/usr/bin", []string{"/a", "/a"}, "/usr/bin" + sep + "/a"},
		{"skips an empty dir", "/usr/bin", []string{""}, "/usr/bin"},
	}
	for _, c := range cases {
		if got := pathWithDirs(c.path, c.dirs...); got != c.want {
			t.Errorf("%s: pathWithDirs(%q, %v) = %q, want %q", c.name, c.path, c.dirs, got, c.want)
		}
	}
}

func TestPathWithBundledCLI(t *testing.T) {
	contents := filepath.Join(t.TempDir(), "oneAgent Preview.app", "Contents")
	executable := filepath.Join(contents, "MacOS", "oneAgent")
	dir := filepath.Join(contents, "Resources", "bin")
	path := "/usr/bin" + string(os.PathListSeparator) + "/bin"

	if got := pathWithBundledCLI(path, executable); got != path {
		t.Fatalf("bundle without CLI changed PATH to %q", got)
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "oneagent"), []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	want := dir + string(os.PathListSeparator) + path
	if got := pathWithBundledCLI(path, executable); got != want {
		t.Fatalf("PATH = %q, want %q", got, want)
	}
	if got := pathWithBundledCLI(want, executable); got != want {
		t.Fatalf("PATH in a child process = %q, want %q", got, want)
	}
}

func TestStartupDelay(t *testing.T) {
	for _, err := range []error{context.DeadlineExceeded, &url.Error{Op: "Post", Err: syscall.ECONNREFUSED}, io.ErrUnexpectedEOF} {
		for attempt, want := range []int{1, 2, 4, 8, 15, 0} {
			if got := startupDelay(err, attempt); got != time.Duration(want)*time.Second {
				t.Errorf("attempt %d for %v: %v", attempt, err, got)
			}
		}
	}
	for _, err := range []error{nil, os.ErrPermission, context.Canceled, &url.Error{Op: "Post", Err: context.Canceled}, errors.New("invalid desktop preferences")} {
		if startupDelay(err, 0) != 0 {
			t.Errorf("unexpected automatic retry for %v", err)
		}
	}
}

func TestStartupReconnectAction(t *testing.T) {
	d := &desktopStartup{failure: context.DeadlineExceeded}
	screen := ui.NewTester(d.render, 960, 640)
	screen.Frame()
	if !screen.HasText("连接中断，稍后自动重试") || screen.HasText("重新连接") {
		t.Fatal("wrong state during backoff")
	}
	clicked := 0
	d.retry = func() { clicked++; d.failure = nil; d.retry = nil }
	screen.Frame()
	if err := screen.Click("重新连接"); err != nil {
		t.Fatal(err)
	}
	screen.Frame()
	if clicked != 1 || !screen.HasText("正在连接本机服务…") {
		t.Fatal("manual connection did not restart")
	}
}
