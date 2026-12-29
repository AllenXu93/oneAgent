//go:build darwin || linux

package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/workspace"
)

func TestWorkspaceCore(t *testing.T) {
	ctx := t.Context()
	root, a, b, c := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	reg, err := workspace.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	w, err := reg.CreateDirectories("first", []string{a, b})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = reg.Create("second", c); err != nil {
		t.Fatal(err)
	}
	act := func(action Action) Snapshot {
		t.Helper()
		snap, e := Manage(ctx, root, action)
		if e != nil {
			t.Fatal(e)
		}
		return snap
	}
	p := Policy{Mode: "manual", InjectSkill: true, Recall: true, Global: true, Daily: true, At: "00:00"}
	def := Action{Kind: "configure", Project: GlobalScope, Enabled: true, Policy: p}
	if got := act(def); len(got.Spaces) != 2 || !got.Spaces[0].Follow || !got.Spaces[0].Enabled {
		t.Fatal(got)
	}
	act(Action{Kind: "save", Project: GlobalScope, Note: Note{Key: "theme", Text: "shared-theme"}})
	s, err := OpenSession(root, a, w.Name)
	if err != nil || s.Key() != workspacePrefix+w.ID {
		t.Fatal(s, err)
	}
	if _, err := OpenSession(root, c, w.Name); err == nil {
		t.Fatal("wrong workspace")
	}
	startup := func(dir string, initial bool) string {
		t.Helper()
		got, _, e := ForSession(ctx, root, dir, "", "azure-example", false, initial)
		if e != nil {
			t.Fatal(e)
		}
		return got
	}
	for _, fact := range []string{"old-example", "azure-example"} {
		if _, err = s.Learn(ctx, "style", fact, "session_one", "turn_one"); err != nil {
			t.Fatal(err)
		}
	}
	if got := startup(b, true); strings.Contains(got, "azure-example") || !strings.Contains(got, "shared-theme") {
		t.Fatal(got)
	}
	snap := act(Action{Kind: "read", Project: b})
	if !snap.Book.Follow || len(snap.Book.Notes) != 1 || snap.Book.Project != s.Key() {
		t.Fatal(snap)
	}
	for _, q := range []string{"shared-theme", "azure-example"} {
		if got, e := s.SkillSearch(snap.Book, q); e != nil || len(got) != 1 {
			t.Fatal(q, got, e)
		}
	}
	if err = Sweep(ctx, root); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(s.IndexPath())
	if err != nil || !strings.Contains(string(data), "azure-example") || strings.Contains(string(data), "shared-theme") {
		t.Fatal(string(data), err)
	}
	if got := startup(b, true); !strings.Contains(got, "azure-example") || strings.Contains(got, "old-example") {
		t.Fatal(got)
	}
	if got := startup(b, false); strings.Contains(got, "azure-example") || strings.Contains(got, "shared-theme") || !strings.Contains(got, "learn --") {
		t.Fatal(got)
	}
	if got := startup(c, true); strings.Contains(got, "azure-example") || !strings.Contains(got, "shared-theme") {
		t.Fatal(got)
	}
	act(Action{Kind: "configure", Project: s.Key(), Policy: p})
	if startup(b, true) != "" || startup(c, true) == "" {
		t.Fatal("workspace off")
	}
	def.Enabled = false
	act(def)
	act(Action{Kind: "configure", Project: s.Key(), Policy: p, Enabled: true})
	if startup(b, true) == "" || startup(c, true) != "" {
		t.Fatal("workspace on")
	}
	if _, err = s.Forget(ctx, "style"); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(s.IndexPath())
	if err != nil || strings.Contains(string(data), "azure-example") {
		t.Fatal(string(data), err)
	}
	if got := act(Action{Kind: "follow", Project: s.Key()}); !got.Book.Follow || got.Book.Enabled || startup(b, true) != "" {
		t.Fatal(got)
	}
}

func TestReviewCLI(t *testing.T) {
	ctx := t.Context()
	root, dir := t.TempDir(), t.TempDir()
	s, err := Open(root, dir)
	if err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(t.TempDir(), "review")
	script := "#!/bin/sh\n" + `case "$1" in --version) echo 2.1.300; exit;; esac
case " $* " in *" --tools  --strict-mcp-config "*) ;; *) exit 2;; esac
read -r line
case "$line" in *manual-secret*) exit 3;; esac
echo '{"type":"result","subtype":"success","result":"{\"duplicates\":[[1,0]],\"core\":[0]}","session_id":"s"}'
`
	if err = os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONEAGENT_BIN_CLAUDE", cli)
	if err = s.configure(ctx, true, Policy{InjectSkill: true, Daily: true, At: "00:00", TidyEngine: "claude"}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Set(ctx, "manual", "manual-secret", true); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"older", "newer"} {
		if _, err = s.Learn(ctx, v, "example "+v, "session_a", "turn_1"); err != nil {
			t.Fatal(err)
		}
	}
	if err = Sweep(ctx, root); err != nil {
		t.Fatal(err)
	}
	got, err := s.Read()
	if err != nil || got.LastRetired != 1 || !got.Notes[1].Dormant || len(got.CoreNotes()) != 2 || got.CoreNotes()[1].Key != "newer" {
		t.Fatal(got, err)
	}
	for _, bad := range []string{`{"duplicates":[[0,1]],"core":[]}`, `{"duplicates":[[1,0],[2,1]],"core":[]}`, `{"duplicates":[],"core":[3]}`, `{"duplicates":[[1,0]],"core":[1]}`, `{"duplicates":[],"core":[0,0]}`, `{}`} {
		if _, err = parseReview(bad, 3); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestDailyCoreClock(t *testing.T) {
	zone := time.FixedZone("local", 8*3600)
	now := time.Date(2026, 1, 2, 3, 0, 0, 0, zone)
	b := Book{Enabled: true, Policy: &Policy{Daily: true, At: "03:00"}, LastTidy: now.Add(-24 * time.Hour)}
	if due(b, now.Add(-time.Minute)) || !due(b, now) || !due(b, now.Add(9*time.Hour)) {
		t.Fatal("schedule")
	}
	b.LastTidy = now.UTC()
	if due(b, now.Add(time.Hour)) {
		t.Fatal("repeat")
	}
}
