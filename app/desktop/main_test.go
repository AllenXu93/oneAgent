package main

import (
	"os"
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
