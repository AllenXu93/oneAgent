//go:build darwin || linux

package daemon

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/workspace"
)

// Another machine's settings page cannot write this registry, so it sends a
// workspace_dirs command. The command replaces the directories and asks for a
// fresh machine report.
func TestWorkspaceDirsCommandEditsTheRegistry(t *testing.T) {
	f, _ := newTestFleet(t, nil)
	first, second := t.TempDir(), t.TempDir()
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = registry.CreateDirectories("project", []string{first}); err != nil {
		t.Fatal(err)
	}
	reported := false
	d := &daemon{cfg: f.cfg, sessions: f.manager, workspaceChanged: func() { reported = true }}
	payload, _ := json.Marshal(store.Command{Kind: "workspace_dirs", Name: "project", Paths: []string{second}})
	if output, failure := d.execute(t.Context(), payload); failure != "" {
		t.Fatalf("workspace_dirs failed: %s (%s)", failure, output)
	}
	registry, err = workspace.Open(f.manager.Root())
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(second)
	if err != nil {
		want = second
	}
	list := registry.List()
	if len(list) != 1 || len(list[0].Directories()) != 1 || list[0].Path != want {
		t.Fatalf("registry = %+v, want %s", list, want)
	}
	if !reported {
		t.Fatal("the command did not ask for a machine report")
	}
	bad, _ := json.Marshal(store.Command{Kind: "workspace_dirs", Name: "project"})
	if _, failure := d.execute(t.Context(), bad); failure == "" {
		t.Fatal("a command without directories was accepted")
	}
}
