package tree

import (
	"fmt"
	"slices"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
)

func projectSession(id, project, cwd string) model.Session {
	s := agentSession(id, "", "mac", cwd)
	s.ProjectID, s.ProjectName, s.ProjectPath = project, "Native project", "/repo/main"
	return s
}

func projectGroups(nodes []*Node) []*Node {
	var out []*Node
	for _, n := range nodes {
		if n.Project {
			out = append(out, n)
		}
		out = append(out, projectGroups(n.Children)...)
	}
	return out
}

func TestNativeProjectGroupsDifferentWorktreesInDirectoryModes(t *testing.T) {
	for _, mode := range []Mode{ByLocal, ByRemote, ByDirectory} {
		t.Run(fmt.Sprint(mode), func(t *testing.T) {
			rows := []model.Session{
				projectSession("one", "p1", "/worktrees/one"),
				projectSession("two", "p1", "/worktrees/two"),
			}
			for i := range rows {
				rows[i].Workspace, rows[i].WorkspaceID = "workspace alias", "alias-id"
				rows[i].Remote = mode == ByRemote
			}
			roots := BuildWithWorkspaces(rows, mode, []Workspace{{ID: "alias-id", Name: "workspace alias", Path: "/repo/main"}})
			groups := projectGroups(roots)
			if len(groups) != 1 || groups[0].Name != "Native project" || len(groups[0].Children) != 2 || groups[0].Count != 2 {
				t.Fatalf("native project was split or renamed: %+v", groups)
			}
			if groups[0].Workspace || groups[0].Path != "" || groups[0].ActionPath() != "/repo/main" {
				t.Fatalf("project confused with execution directory/workspace: %+v", groups[0])
			}
			if rows[0].CWD != "/worktrees/one" || groups[0].Children[0].Session.CWD == "/repo/main" {
				t.Fatal("display grouping rewrote execution CWD")
			}
		})
	}
}

func TestNativeProjectIdentityDoesNotMergeMatchingNamesMachinesOrEngines(t *testing.T) {
	one := projectSession("one", "p1", "/repo")
	two := projectSession("two", "p2", "/repo")
	remote := projectSession("remote", "p1", "/repo")
	remote.Machine, remote.Remote = "linux", true
	otherEngine := projectSession("other", "p1", "/repo")
	otherEngine.Engine = "claude"
	groups := projectGroups(Build([]model.Session{one, two, remote, otherEngine}, ByDirectory))
	if len(groups) != 4 {
		t.Fatalf("merged unrelated native projects: %+v", groups)
	}
	keys := map[string]bool{}
	for _, group := range groups {
		if keys[group.Key] || len(group.Children) != 1 {
			t.Fatal("project key did not include machine, engine and native ID")
		}
		keys[group.Key] = true
	}
}

func TestNativeProjectKeepsAgentUnderParentsProjectAndFallsBackWithoutID(t *testing.T) {
	parent := projectSession("parent", "main", "/worktree/main")
	child := projectSession("child", "another", "/worktree/child")
	child.ParentThreadID = parent.NativeID
	child.ProjectName = "Different child project"
	unassigned := projectSession("unassigned", "", "/loose")
	unassigned.Engine = "pi"
	roots := Build([]model.Session{parent, child, unassigned}, ByLocal)
	groups := projectGroups(roots)
	if len(groups) != 1 || groups[0].Count != 2 || len(groups[0].Children) != 1 || len(groups[0].Children[0].Children) != 1 {
		t.Fatalf("agent claimed a separate project instead of following parent: %+v", groups)
	}
	if len(sessionNodes(roots)) != 3 || len(roots) != 2 || roots[1].Project {
		t.Fatal("session without an explicit project ID did not retain directory fallback")
	}
}

func TestNativeProjectNameFallsBackToPathThenID(t *testing.T) {
	s := projectSession("one", "p1", "/worktree")
	s.ProjectName = ""
	groups := projectGroups(Build([]model.Session{s}, ByLocal))
	if groups[0].Name != "main" {
		t.Fatalf("path fallback=%q", groups[0].Name)
	}
	s.ProjectPath = ""
	groups = projectGroups(Build([]model.Session{s}, ByLocal))
	if groups[0].Name != "p1" || groups[0].ActionPath() != "" {
		t.Fatalf("ID-only project should not invent an execution path: %+v", groups[0])
	}
}

func directoryAt(nodes []*Node, path string) *Node {
	for _, n := range nodes {
		if !n.Project && n.Session == nil && n.Path == path {
			return n
		}
		if found := directoryAt(n.Children, path); found != nil {
			return found
		}
	}
	return nil
}

func TestNativeProjectFollowsDirectoryHierarchyBesideUnassignedSessions(t *testing.T) {
	project := projectSession("project", "p1", "/worktrees/task")
	project.ProjectName, project.ProjectPath = "P", "/Users/a/projects/P"
	notes := agentSession("notes", "", "mac", "/Users/a/notes")
	for _, mode := range []Mode{ByLocal, ByDirectory, ByActivity, ByRemote} {
		t.Run(fmt.Sprint(mode), func(t *testing.T) {
			rows := []model.Session{project, notes}
			if mode == ByRemote {
				for i := range rows {
					rows[i].Remote = true
				}
			}
			roots := Build(rows, mode)
			var directories = roots
			if mode == ByRemote {
				if len(roots) != 1 || !roots[0].MachineRoot {
					t.Fatalf("remote hierarchy lost machine root: %+v", roots)
				}
				directories = roots[0].Children
			}
			if len(directories) != 1 || directories[0].Project || directories[0].Path != "/Users/a" {
				t.Fatalf("native project was flattened outside the common filesystem tree: %+v", directories)
			}
			common := directories[0]
			projectsDir := directoryAt(common.Children, "/Users/a/projects")
			groups := projectGroups(common.Children)
			if projectsDir == nil || len(groups) != 1 || len(projectsDir.Children) != 1 || projectsDir.Children[0] != groups[0] {
				t.Fatal("project must occupy its root directory under projects/")
			}
			if directoryAt(common.Children, project.ProjectPath) != nil {
				t.Fatal("project has an extra empty directory wrapper at the same path")
			}
			if directoryAt(common.Children, notes.CWD) == nil || common.Count != 2 || len(sessionNodes(roots)) != 2 {
				t.Fatal("ordinary directory session was lost or duplicated")
			}
			if groups[0].Children[0].Session.CWD != "/worktrees/task" {
				t.Fatal("directory placement changed the execution worktree")
			}
		})
	}
}

func TestNestedNativeProjectsAndMissingProjectPathsRemainVisible(t *testing.T) {
	outer := projectSession("outer", "outer-project", "/worktrees/outer")
	outer.ProjectName, outer.ProjectPath = "Outer", "/Users/a/projects/P"
	inner := projectSession("inner", "inner-project", "/worktrees/inner")
	inner.ProjectName, inner.ProjectPath = "Inner", "/Users/a/projects/P/nested/Q"
	missing := projectSession("missing", "missing-project", "/worktrees/missing")
	missing.ProjectName, missing.ProjectPath = "Known name without directory", ""
	roots := Build([]model.Session{outer, inner, missing}, ByLocal)
	groups := projectGroups(roots)
	if len(groups) != 3 || len(sessionNodes(roots)) != 3 {
		t.Fatalf("nested or missing-path project disappeared: %+v", groups)
	}
	var outerNode, innerNode, missingNode *Node
	for _, group := range groups {
		switch group.ProjectPath {
		case outer.ProjectPath:
			outerNode = group
		case inner.ProjectPath:
			innerNode = group
		case "":
			missingNode = group
		}
	}
	if outerNode == nil || innerNode == nil || len(projectGroups(outerNode.Children)) != 1 || outerNode.Count != 2 || innerNode.Depth <= outerNode.Depth {
		t.Fatal("nested project did not follow its project root's filesystem ancestry")
	}
	if missingNode == nil || missingNode.Name != missing.ProjectName || missingNode.ActionPath() != "" || missingNode.Depth != 0 {
		t.Fatal("missing project path must stay visible without guessing a directory from execution CWD")
	}
	if directoryAt(roots, "/worktrees/missing") != nil {
		t.Fatal("missing project path was guessed from execution CWD")
	}
}

func TestProjectDirectoryOverlapKeepsOrdinarySessionsAndDistinctProjects(t *testing.T) {
	one := projectSession("one", "p1", "/worktrees/one")
	two := projectSession("two", "p2", "/worktrees/two")
	one.ProjectPath, two.ProjectPath = "/Users/a/projects/P", "/Users/a/projects/P"
	ordinary := agentSession("ordinary", "", "mac", "/Users/a/projects/P")
	roots := Build([]model.Session{one, two, ordinary}, ByLocal)
	dir := directoryAt(roots, one.ProjectPath)
	if dir == nil || dir.Count != 3 || len(dir.Children) != 3 || len(sessionNodes(roots)) != 3 {
		t.Fatalf("shared project directory dropped or duplicated nodes: %+v", dir)
	}
	groups := projectGroups(roots)
	if len(groups) != 2 || groups[0].Key == groups[1].Key {
		t.Fatal("same-path projects were incorrectly merged")
	}
}

// TestProjectNamedAfterItsDirectoryKeepsOneRow: Codex records the project's
// root as both its project path and the sessions' cwd, and names it after the
// folder. Other sessions ran in that folder too, and the sidebar showed one
// folder inside the folder of the same name.
func TestProjectNamedAfterItsDirectoryKeepsOneRow(t *testing.T) {
	const dir = "/Users/a/repo/ankhorage"
	codex := projectSession("codex", "p1", dir)
	codex.ProjectName, codex.ProjectPath = "ankhorage", dir
	claude := agentSession("claude", "", "mac", dir)
	claude.Engine = "claude"
	for _, mode := range []Mode{ByLocal, ByDirectory, ByActivity} {
		t.Run(fmt.Sprint(mode), func(t *testing.T) {
			roots := Build([]model.Session{codex, claude}, mode)
			groups := projectGroups(roots)
			if len(groups) != 1 || groups[0].Name != "ankhorage" ||
				groups[0].Count != 2 || len(groups[0].Children) != 2 {
				t.Fatalf("project row was nested inside a folder of its own name: %+v", roots)
			}
			if directoryAt(roots, dir) != nil {
				t.Fatal("the directory kept a row above the project that stands for it")
			}
			if len(sessionNodes(roots)) != 2 {
				t.Fatalf("sessions were lost or duplicated: %+v", roots)
			}
		})
	}
}

// TestProjectNamedOtherwiseKeepsItsDirectoryRow: a project whose name differs
// from the folder it lives in still needs the folder row for that context.
func TestProjectNamedOtherwiseKeepsItsDirectoryRow(t *testing.T) {
	const dir = "/Users/a/repo/P"
	codex := projectSession("codex", "p1", dir)
	codex.ProjectName, codex.ProjectPath = "Native project", dir
	ordinary := agentSession("ordinary", "", "mac", dir)
	roots := Build([]model.Session{codex, ordinary}, ByDirectory)
	d := directoryAt(roots, dir)
	if d == nil || d.Name != "P" || d.Count != 2 || len(d.Children) != 2 {
		t.Fatalf("a differently named project lost its directory context: %+v", roots)
	}
	groups := projectGroups(roots)
	if len(groups) != 1 || !slices.Contains(d.Children, groups[0]) {
		t.Fatalf("project group should sit under the folder row: %+v", groups)
	}
}

func TestWorkspaceContainsSessionsWithAndWithoutNativeProjects(t *testing.T) {
	workspaces := []Workspace{{ID: "git:oneAgent", GroupID: "group", Name: "oneAgent", Path: "/repo/main"}}
	codex := projectSession("codex", "native-project", "/repo/main")
	codex.Workspace, codex.WorkspaceID, codex.WorkspaceGroupID = "oneAgent", "git:oneAgent", "group"
	claude := projectSession("claude", "", "/worktrees/claude")
	claude.Engine, claude.Workspace, claude.WorkspaceID, claude.WorkspaceGroupID = "claude", "oneAgent", "git:oneAgent", "group"
	for _, mode := range []Mode{ByActivity, ByWorkspace} {
		roots := BuildWithWorkspaces([]model.Session{codex, claude}, mode, workspaces)
		if len(roots) != 1 || roots[0].Key != "ws:group" || roots[0].Count != 2 {
			t.Fatalf("mode %v: want one workspace with both sessions, got %+v", mode, roots)
		}
	}
}
