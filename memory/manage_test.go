//go:build darwin || linux

package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAppSkillManagement(t *testing.T) {
	ctx := t.Context()
	root, dir, other := t.TempDir(), t.TempDir(), t.TempDir()
	act := func(a Action) Snapshot {
		t.Helper()
		if a.Project == "" {
			a.Project = dir
		}
		out, err := Manage(ctx, root, a)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	p := Policy{InjectSkill: true, At: "03:00", Recall: true}
	first := act(Action{Kind: "configure", Enabled: true, Policy: p})
	if !first.Book.AutoSince.IsZero() || first.Settings.Mode != "manual" || !first.Settings.InjectSkill {
		t.Fatal("injection must not enable a background model")
	}
	s, _ := Open(root, dir)
	save := func(k, v string) error { _, err := s.Learn(ctx, k, v, "session_one", "turn_one"); return err }
	if save("style", "默认使用青色按钮") != nil || save("token", "password=avoid") == nil {
		t.Fatal("skill validation")
	}
	act(Action{Kind: "tidy"})
	prompt := func(project string, noTools bool) string {
		t.Helper()
		v, _, err := ForSession(ctx, root, project, "", "style", noTools, true)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if msg := prompt(dir, false); !strings.Contains(msg, "learn --") || !strings.Contains(msg, "青色") || strings.Contains(msg, "session_one") {
		t.Fatal(msg)
	}
	if msg := prompt(dir, true); strings.Contains(msg, "learn --") || !strings.Contains(msg, "青色") {
		t.Fatal(msg)
	}
	n := act(Action{Kind: "read"}).Book.Notes[0]
	pinned := act(Action{Kind: "pin", Note: n}).Book.Notes[0]
	if !pinned.Pinned || pinned.SourceSession != "session_one" || save("style", "cannot replace") == nil {
		t.Fatal(pinned)
	}
	if _, err := Manage(ctx, root, Action{Kind: "forget", Project: dir, Note: n}); err == nil {
		t.Fatal("stale delete")
	}
	pinned.Text = "人工编辑"
	manual := act(Action{Kind: "save", Note: pinned}).Book.Notes[0]
	if manual.SourceTurn != "" || save("style", "overwrite") == nil {
		t.Fatal(manual)
	}
	act(Action{Kind: "save", Global: true, Note: Note{Key: "theme", Text: "全局主题", Pinned: true}})
	if strings.Contains(prompt(dir, true), "全局主题") {
		t.Fatal("global opt-in required")
	}
	p.Global = true
	act(Action{Kind: "configure", Project: other, Enabled: true, Policy: p})
	if msg := prompt(other, true); !strings.Contains(msg, "全局主题") || strings.Contains(msg, "人工编辑") {
		t.Fatal(msg)
	}
	act(Action{Kind: "forget", Note: manual})
	p.Recall = false
	act(Action{Kind: "configure", Enabled: true, Policy: p})
	if prompt(dir, true) != "" || !strings.Contains(prompt(dir, false), "learn --") {
		t.Fatal("recall disabled")
	}
	p.InjectSkill = false
	act(Action{Kind: "configure", Enabled: true, Policy: p})
	if prompt(dir, false) != "" || save("x", "unselected") == nil {
		t.Fatal("unchecked Skill still active")
	}
	p.InjectSkill = true
	act(Action{Kind: "configure", Policy: p})
	if prompt(dir, false) != "" || save("x", "disabled") == nil {
		t.Fatal("disabled")
	}
}

func TestAppCLIQueueAndDaily(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	ctx := t.Context()
	cli := filepath.Join(t.TempDir(), "test-cli")
	script := "#!/bin/sh\n" + `case "$1" in --version) echo 2.1.300; exit;; esac
case " $* " in *" --tools  --strict-mcp-config "*) ;; *) exit 2;; esac
read -r line
echo '{"type":"result","subtype":"success","result":"[0]","session_id":"s"}'
`
	if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONEAGENT_BIN_CLAUDE", cli)
	a := Action{Kind: "configure", Project: dir, Enabled: true, Policy: Policy{Mode: "cli", InjectSkill: true, Engine: "claude", Recall: true, At: "00:00", Daily: true}}
	if _, err := Manage(ctx, root, a); err != nil {
		t.Fatal(err)
	}
	enqueue := func(id string) {
		t.Helper()
		if err := Enqueue(root, dir, id, "本项目默认采用绿色部署。请回复收到。", time.Now(), time.Now(), "session_one"); err != nil {
			t.Fatal(err)
		}
	}
	enqueue("turn_first")
	a.Policy.InjectSkill = false
	snap, err := Manage(ctx, root, a)
	if err != nil || snap.Settings.InjectSkill || snap.Pending != 1 {
		t.Fatalf("toggle changed queued work: %+v %v", snap, err)
	}
	if extra, _, err := ForSession(ctx, root, dir, "", "hello", false, true); err != nil || extra != "" {
		t.Fatalf("unexpected injection: %q %v", extra, err)
	}
	if err := Sweep(ctx, root); err != nil {
		t.Fatal(err)
	}
	s, _ := Open(root, dir)
	b, err := s.Read()
	if err != nil || len(b.Notes) != 1 || b.Notes[0].SourceSession != "session_one" || b.LastTidy.IsZero() || due(b, time.Now()) {
		t.Fatal(b, err)
	}
	enqueue("turn_second")
	a.Policy.Model = "other"
	if _, err = Manage(ctx, root, a); err != nil {
		t.Fatal(err)
	}
	if err = Sweep(ctx, root); err != nil {
		t.Fatal(err)
	}
	b2, _ := s.Read()
	if !b2.LastProcessed.Equal(b.LastProcessed) || !b2.LastTidy.Equal(b.LastTidy) {
		t.Fatal("replayed old data after provider change")
	}
	tomorrow := time.Now().AddDate(0, 0, 1)
	b2.Policy.At = "03:00"
	midnight := time.Date(tomorrow.Year(), tomorrow.Month(), tomorrow.Day(), 0, 0, 0, 0, time.Local)
	if due(b2, midnight) || !due(b2, midnight.Add(4*time.Hour)) {
		t.Fatal("local daily schedule")
	}
}

func TestLegacySkillSettings(t *testing.T) {
	for _, tc := range []struct {
		mode, want string
		inject     bool
	}{
		{"skill", "manual", true}, {"hybrid", "cli", true}, {"manual", "manual", false}, {"cli", "cli", false}, {"local", "local", false},
	} {
		root, dir := t.TempDir(), t.TempDir()
		s, err := Open(root, dir)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.update(t.Context(), func(b *Book) error {
			b.Follow = false
			b.Enabled = true
			b.Policy = &Policy{Mode: tc.mode, Recall: true, Engine: "claude", At: "03:00"}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		b, err := s.Read()
		p := b.Settings()
		if err != nil || p.Mode != tc.want || p.InjectSkill != tc.inject || p.Engine != "claude" || !p.Recall {
			t.Fatalf("%s: %+v %v", tc.mode, p, err)
		}
	}
}
