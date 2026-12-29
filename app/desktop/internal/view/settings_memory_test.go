package view

import (
	"context"
	"testing"

	"github.com/AllenXu93/oneAgent/memory"
	"github.com/egoist/mygo/ui"
)

type testMemorySource struct {
	*fakeSource
	root, project string
}

func (f testMemorySource) ProjectMemory(ctx context.Context, a memory.Action) (memory.Snapshot, error) {
	if a.Kind == "read" {
		a.Project = f.project
	}
	return memory.Manage(ctx, f.root, a)
}

func TestMemoryPages(t *testing.T) {
	src := testMemorySource{newFakeSource(t), t.TempDir(), t.TempDir()}
	a := New(src)
	a.OpenMemory()
	m := a.settings.memory
	if m.busy || m.failure != "" || m.enabled || m.policy.Mode != "manual" || !m.policy.InjectSkill {
		t.Fatalf("defaults: %#v", m)
	}
	a.memoryRequest(memory.Action{Kind: "configure", Enabled: true, Policy: m.policy})
	if !m.snap.Book.Enabled || m.failure != "" {
		t.Fatal(m.failure)
	}
	for _, mode := range []string{"cli", "manual", "local"} {
		m.policy.Mode = mode
		if img := ui.Render(a.View, 900, 640, 1); img == nil {
			t.Fatalf("mode %s", mode)
		}
	}
	m.policy.ReviewDaily = true
	if img := ui.Render(a.View, 900, 640, 1); img == nil {
		t.Fatal("daily review")
	}
	m.policy = m.snap.Settings
	m.enabled = true
	m.policy.IdleMinutes = 120
	m.policy.ArchiveFork = true
	m.policy.ReviewDaily = true
	m.policy.Mode = "local"
	if img := ui.Render(a.View, 900, 640, 1); img == nil {
		t.Fatal("unified settings")
	}
	if !m.changed() {
		t.Fatal("missing edits")
	}
	m.enabled = false
	m.selected = []string{src.project}
	if img := ui.Render(a.View, 900, 640, 1); img == nil {
		t.Fatal("multi selection")
	}
	a.settings.tab = 8
	a.memoryRequest(memory.Action{Kind: "save", Note: memory.Note{Key: "style", Text: "简洁回答"}})
	if m.failure != "" || len(m.snap.Book.Notes) != 1 {
		t.Fatal(m.failure)
	}
	n := m.snap.Book.Notes[0]
	a.memoryRequest(memory.Action{Kind: "pin", Note: n})
	if m.failure != "" || !m.snap.Book.Notes[0].Pinned {
		t.Fatal(m.failure)
	}
	m.edit = &n
	if img := ui.Render(a.View, 760, 520, 1); img == nil {
		t.Fatal("editor")
	}
	a.memoryRequest(memory.Action{Kind: "forget", Note: n})
	if m.failure == "" || m.edit == nil {
		t.Fatal("stale action must leave the editor intact")
	}
	a.memoryRequest(memory.Action{Kind: "forget", Note: m.snap.Book.Notes[0]})
	if m.failure != "" || m.edit != nil || len(m.snap.Book.Notes) != 0 {
		t.Fatal("forget", m.failure)
	}
}
