package main

import (
	"os"
	"path/filepath"
	"testing"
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
