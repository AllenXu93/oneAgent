package tree

import (
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
)

func TestMappedProjectMergesIntoWorkspaceWithoutDuplicate(t *testing.T) {
	now := time.Now()
	sessions := []model.Session{
		{
			Key: "codex:s1", Engine: "codex", NativeID: "s1", Title: "codex task",
			CWD: "/work/other-wt", ProjectID: "proj-1", ProjectName: "MyProj", ProjectPath: "/work/a",
			Updated: now,
		},
		{
			Key: "claude:s2", Engine: "claude", NativeID: "s2", Title: "claude task",
			CWD: "/work/a", Updated: now.Add(-time.Minute),
		},
	}
	workspaces := []Workspace{
		{ID: "name:MyProj", Name: "MyProj", Path: "/work/a", SourceProject: "codex:proj-1"},
	}
	roots := BuildWithWorkspaces(sessions, ByWorkspace, workspaces)
	if len(roots) != 1 || !roots[0].Workspace || roots[0].Name != "MyProj" {
		t.Fatalf("expected single merged workspace root, got %+v", roots)
	}
	if roots[0].Count != 2 {
		t.Fatalf("expected both sessions merged under workspace, got count=%d", roots[0].Count)
	}
}

func TestWorkspacePinnedAndPositionOrdering(t *testing.T) {
	workspaces := []Workspace{
		{ID: "id-z", Name: "zeta", Path: "/z", Pinned: true, Position: 2},
		{ID: "id-a", Name: "alpha", Path: "/a", Pinned: false, Position: 2},
		{ID: "id-m", Name: "mid", Path: "/m", Pinned: true, Position: 1},
		{ID: "id-b", Name: "beta", Path: "/b", Pinned: false, Position: 1},
	}
	roots := BuildWithWorkspaces(nil, ByWorkspace, workspaces)
	want := []string{"mid", "zeta", "beta", "alpha"}
	if len(roots) != len(want) {
		t.Fatalf("len = %d, want %d", len(roots), len(want))
	}
	for i, name := range want {
		if roots[i].Name != name {
			t.Fatalf("roots[%d] = %q, want %q", i, roots[i].Name, name)
		}
	}
}

func TestWorkspaceOverrideNoneExcludesFromAutoGrouping(t *testing.T) {
	now := time.Now()
	sessions := []model.Session{
		{
			Key: "codex:s1", Engine: "codex", NativeID: "s1", Title: "excluded",
			CWD: "/work/a", WorkspaceOverride: "none", Updated: now,
		},
	}
	workspaces := []Workspace{{ID: "name:A", Name: "A", Path: "/work/a"}}
	roots := BuildWithWorkspaces(sessions, ByWorkspace, workspaces)
	if len(roots) != 2 || roots[0].Name != "A" || roots[0].Count != 0 ||
		roots[1].Name != "未归组" || roots[1].Count != 1 {
		t.Fatalf("excluded session should not appear under workspace A: %+v", roots)
	}
}
