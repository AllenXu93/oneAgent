//go:build darwin || linux

package memory

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestProjectMemory(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	s, err := Open(root, dir)
	if err != nil {
		t.Fatal(err)
	}
	turn := func(prompt string) string {
		t.Helper()
		got, _, err := ForSession(t.Context(), root, dir, "", prompt, false, true)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if turn("记住：语言=中文") != "" {
		t.Fatal("unexpected opt-in")
	}
	if _, err = os.Stat(filepath.Join(root, "memory")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err = s.Enable(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	turn("引用：记住：语言=中文")
	turn("记住：语言=中文\nmore")
	if b, err := s.Read(); err != nil || len(b.Notes) != 0 {
		t.Fatal(b, err)
	}
	turn("记住：验收代号=alpha")
	turn("记住：验收代号=beta")
	turn("Remember: build with Ninja")
	turn("Remember: build with Ninja")
	b, err := s.Read()
	if err != nil || len(b.Notes) != 2 {
		t.Fatal(b, err)
	}
	if got := turn("当前验收代号是什么"); !strings.Contains(got, "beta") || !strings.Contains(got, "Ninja") || strings.Contains(got, "alpha") {
		t.Fatal(got)
	}
	if !strings.Contains(turn("NINJA"), "Ninja") {
		t.Fatal("missing English match")
	}
	if got, _, err := ForSession(t.Context(), root, t.TempDir(), "", "验收代号", false, true); err != nil || got != "" {
		t.Fatal(got, err)
	}
	if _, err = s.Set(t.Context(), "lang", "中文", true); err != nil {
		t.Fatal(err)
	}
	if got := turn("unrelated"); !strings.Contains(got, "中文") || !strings.Contains(got, "beta") {
		t.Fatal(got)
	}
	if _, err = s.Forget(t.Context(), "lang"); err != nil || strings.Contains(turn("unrelated"), "中文") {
		t.Fatal(err)
	}
	if _, err = s.Enable(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if turn("记住：验收代号=lost") != "" || turn("验收代号") != "" {
		t.Fatal("disabled")
	}
	b, err = s.Read()
	if err != nil || len(b.Search("beta")) != 1 {
		t.Fatal(b, err)
	}
	info, err := os.Stat(s.path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
}

func TestConcurrentWritesAndLimits(t *testing.T) {
	s, err := Open(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Enable(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			_, err := s.Set(t.Context(), fmt.Sprint(i), "match "+strings.Repeat("x", 710), i < 3)
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if _, err = s.Set(t.Context(), "fourth", "pin", true); err == nil {
		t.Fatal("pin limit")
	}
	if _, err = s.Set(t.Context(), "bad", "line\nbreak", false); err == nil {
		t.Fatal("accepted multiline")
	}
	b, err := s.Read()
	if err != nil || len(b.Notes) != 12 {
		t.Fatal(len(b.Notes), err)
	}
	recalled := b.Recall("match")
	raw, err := json.Marshal(recalled)
	if err != nil || len(raw) > maxBytes || len(recalled) < 3 || len(recalled) > maxRecall || !recalled[2].Pinned {
		t.Fatal(len(recalled), len(raw), err)
	}
	if err = os.WriteFile(s.path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Enable(t.Context(), false); err == nil {
		t.Fatal("overwrote corrupt file")
	}
}
