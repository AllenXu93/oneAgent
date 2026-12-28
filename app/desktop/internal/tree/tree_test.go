package tree

import (
	"slices"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
)

func session(key, cwd, workspace string, updated time.Time) model.Session {
	return model.Session{
		Key: key, CWD: cwd, Workspace: workspace, Updated: updated,
		Title: key, Engine: "claude", Status: "idle",
	}
}

func TestByDirectoryKeepsTheAbsolutePath(t *testing.T) {
	now := time.Now()
	roots := Build([]model.Session{
		session("a", "/Users/alexx/go/src/envoy-gateway", "", now),
		session("b", "/Users/alexx/go/src/luna", "", now),
	}, ByDirectory)
	if len(roots) != 1 || roots[0].Path != "/Users/alexx/go/src" {
		t.Fatalf("root = %q %q", roots[0].Name, roots[0].Path)
	}
	envoy := find(roots[0], "envoy-gateway")
	if envoy == nil || envoy.Path != "/Users/alexx/go/src/envoy-gateway" {
		t.Fatalf("envoy-gateway path = %+v", envoy)
	}
}

func TestByDirectoryCompressesSingleChildChains(t *testing.T) {
	now := time.Now()
	sessions := []model.Session{
		session("a", "/Users/alexx/gowork/src/github.com/allenXu93/oneAgent", "oneAgent", now),
		session("b", "/Users/alexx/gowork/src/github.com/allenXu93/oneAgent/docs", "oneAgent", now.Add(-time.Hour)),
		session("c", "/Users/alexx/notes", "notes", now.Add(-2*time.Hour)),
	}
	roots := Build(sessions, ByDirectory)
	if len(roots) != 1 {
		t.Fatalf("roots = %d, want 1: %s", len(roots), names(roots))
	}
	admin := roots[0]
	if admin.Name != "Users/alexx" {
		t.Fatalf("root name = %q, want Users/alexx", admin.Name)
	}
	if admin.Path != "/Users/alexx" {
		t.Fatalf("compressed root action path = %q, want /Users/alexx", admin.Path)
	}
	if admin.Count != 3 {
		t.Fatalf("root count = %d, want 3", admin.Count)
	}

	// The chain from gowork down to the directory with sessions has one
	// child at each step, so it reads as one row.
	oneAgent := find(admin, "gowork/src/github.com/allenXu93/oneAgent")
	if oneAgent == nil {
		t.Fatalf("missing compressed oneAgent node in %s", names(admin.Children))
	}
	if oneAgent.Count != 2 {
		t.Fatalf("oneAgent count = %d, want 2", oneAgent.Count)
	}
	// Sessions sort before subdirectories at the same level.
	if oneAgent.Children[0].Session == nil || oneAgent.Children[0].Session.Key != "a" {
		t.Fatalf("first child should be session a, got %+v", oneAgent.Children[0])
	}
	if oneAgent.Children[len(oneAgent.Children)-1].Session != nil {
		t.Fatalf("directory should follow the sessions")
	}
}

func TestDirectoryActionPathsPreserveAbsoluteRelativeAndFilesystemRoot(t *testing.T) {
	now := time.Now()
	rows := []model.Session{
		session("absolute", "/repo/task", "", now),
		session("relative", "repo/task", "", now),
	}
	roots := Build(rows, ByDirectory)
	if len(roots) != 2 {
		t.Fatalf("absolute and relative paths were merged: %+v", roots)
	}
	paths := map[string]*Node{}
	for _, root := range roots {
		paths[root.Path] = root
		if root.Name != "repo/task" {
			t.Fatalf("display chain changed: %q", root.Name)
		}
	}
	if paths["/repo/task"] == nil || paths["repo/task"] == nil || paths["/repo/task"].Key == paths["repo/task"].Key {
		t.Fatal("directory action paths/keys lost absolute-vs-relative identity")
	}
	roots = Build([]model.Session{
		session("root", "/", "", now),
		session("child", "/repo/task", "", now),
	}, ByDirectory)
	if len(roots) != 1 || roots[0].Name != "/" || roots[0].Path != "/" || roots[0].Count != 2 {
		t.Fatalf("explicit filesystem root did not contain its descendants: %+v", roots)
	}
	if child := directoryAt(roots, "/repo/task"); child == nil || child.ActionPath() != "/repo/task" {
		t.Fatal("root-directory child lost its absolute action path")
	}
}

// A pinned session keeps the top of its directory even when another one was
// updated more recently.
func TestPinnedSessionsComeFirst(t *testing.T) {
	now := time.Now()
	pinned := session("pinned", "/repo", "", now.Add(-time.Hour))
	pinned.Pinned = true
	recent := session("recent", "/repo", "", now)
	roots := Build([]model.Session{recent, pinned}, ByDirectory)
	if len(roots) != 1 || len(roots[0].Children) != 2 {
		t.Fatalf("roots = %+v", roots)
	}
	if first := roots[0].Children[0].Session; first == nil || first.Key != "pinned" {
		t.Fatalf("first session = %+v, want the pinned one", first)
	}
}

func TestByWorkspaceUsesWorkspaceName(t *testing.T) {
	now := time.Now()
	sessions := []model.Session{
		session("a", "/Users/alexx/gowork/src/oneAgent", "oneAgent", now),
		session("b", "/Users/alexx/gowork/src/oneAgent/docs", "oneAgent", now),
		session("c", "/Users/alexx/notes", "notes", now),
	}
	roots := Build(sessions, ByWorkspace)
	if len(roots) != 2 {
		t.Fatalf("roots = %d, want 2: %s", len(roots), names(roots))
	}
	if roots[0].Name != "notes" || roots[1].Name != "oneAgent" {
		t.Fatalf("roots = %s, want notes, oneAgent", names(roots))
	}
	if roots[1].Count != 2 {
		t.Fatalf("oneAgent count = %d, want 2", roots[1].Count)
	}
}

func TestByActivityGroupsByDirectory(t *testing.T) {
	now := time.Now()
	sessions := []model.Session{
		session("a", "/one/a", "", now),
		session("b", "/two/b", "ws", now.Add(-time.Hour)),
	}
	roots := Build(sessions, ByActivity)
	// The single-child chain to the directory holding the session is
	// compressed, exactly as in the directory mode.
	if got := names(roots); len(got) != 2 || got[0] != "one/a" || got[1] != "two/b" {
		t.Fatalf("roots = %v, want one/a, two/b", got)
	}
	one := roots[0]
	if one.Session != nil || one.Depth != 0 || one.Count != 1 {
		t.Fatalf("one = %+v, want a directory with one session", one)
	}
	if leaf := one.Children[0]; leaf.Session == nil || leaf.Session.Key != "a" || leaf.Depth != 1 {
		t.Fatalf("one's child = %+v, want session a at depth 1", leaf)
	}
}

// TestByWorkspaceShowsEveryRegisteredWorkspace: the mode is the place to see
// the names the user chose, so an empty workspace is still a row. Sessions
// outside a workspace remain available by directory.
func TestByWorkspaceShowsEveryRegisteredWorkspace(t *testing.T) {
	now := time.Now()
	sessions := []model.Session{
		session("a", "/tmp/one", "", now),
		session("b", "/tmp/two", "", now.Add(-time.Minute)),
		session("c", "/tmp/three", "zebra", now),
		session("d", "/tmp/four", "alpha", now),
	}
	workspaces := []Workspace{
		{Name: "zebra", Path: "/tmp/three"},
		{Name: "alpha", Path: "/tmp/four"},
		{Name: "empty", Path: "/tmp/empty"},
	}
	roots := BuildWithWorkspaces(sessions, ByWorkspace, workspaces)
	if got := names(roots); len(got) != 4 || got[0] != "alpha" || got[1] != "empty" || got[2] != "zebra" || got[3] != "未归组" {
		t.Fatalf("roots = %v, want alpha, empty, zebra, 未归组", got)
	}
	if roots[1].Count != 0 || roots[1].Key != "ws:empty" {
		t.Fatalf("empty workspace = %+v", roots[1])
	}
	if roots[2].Count != 1 || roots[2].Children[0].Session.Key != "c" {
		t.Fatalf("zebra = %+v", roots[2])
	}
	if roots[3].Count != 2 || roots[3].Children[0].Path != "/tmp" {
		t.Fatalf("unassigned directory tree = %+v", roots[3])
	}
}

// TestByActivityGroupsWorkspaceSessionsByWorkspace: a registered workspace is
// a heading in the activity view too; only rows outside every workspace stay
// in the directory tree.
func TestByActivityGroupsWorkspaceSessionsByWorkspace(t *testing.T) {
	now := time.Now()
	sessions := []model.Session{
		session("a", "/repo/one", "oneAgent", now),
		session("b", "/repo/one/docs", "oneAgent", now.Add(-time.Minute)),
		session("c", "/tmp/loose", "", now.Add(-2*time.Minute)),
	}
	roots := BuildWithWorkspaces(sessions, ByActivity, []Workspace{{Name: "oneAgent", Path: "/repo/one"}})
	if got := names(roots); len(got) != 2 || got[0] != "oneAgent" || got[1] != "tmp/loose" {
		t.Fatalf("roots = %v, want oneAgent, tmp/loose", got)
	}
	if roots[0].Count != 2 || !roots[0].Workspace {
		t.Fatalf("workspace = %+v", roots[0])
	}
	if roots[1].Workspace {
		t.Fatalf("directory marked as a workspace: %+v", roots[1])
	}
}

// The newest few conversations keep their folders open. Older folders stay
// collapsed so their names remain on screen instead of sitting under every
// session the newest folders contain.
func TestDefaultOpenKeepsOnlyTheNewestSessions(t *testing.T) {
	now := time.Now()
	var sessions []model.Session
	for i := 0; i < VisibleSessions+1; i++ {
		sessions = append(sessions, session(
			string(rune('a'+i)),
			"/"+string(rune('a'+i)),
			"",
			now.Add(-time.Duration(i)*time.Minute),
		))
	}
	roots := Build(sessions, ByDirectory)
	open := DefaultOpen(roots)
	for i := 0; i < VisibleSessions; i++ {
		key := "dir:/" + string(rune('a'+i))
		if !open[key] {
			t.Fatalf("folder %s should start open, got %v", key, open)
		}
	}
	oldest := "dir:/" + string(rune('a'+VisibleSessions))
	if open[oldest] {
		t.Fatalf("older folder %s started open: %v", oldest, open)
	}
}

// A long directory lists a few sessions and still lists the folders under
// them. The rest of its sessions wait until the user asks.
func TestShownChildrenCapsSessionsAndKeepsDirectories(t *testing.T) {
	now := time.Now()
	n := &Node{}
	for i := 0; i < VisibleSessions+2; i++ {
		s := session(string(rune('a'+i)), "/repo", "", now.Add(-time.Duration(i)*time.Minute))
		n.Children = append(n.Children, &Node{Session: &s, Name: s.Key})
	}
	n.Children = append(n.Children, &Node{Name: "docs"})

	sessions, dirs, hidden := ShownChildren(n, false)
	if hidden != 2 || len(sessions) != VisibleSessions {
		t.Fatalf("sessions = %d, hidden = %d, want %d and 2", len(sessions), hidden, VisibleSessions)
	}
	if len(dirs) != 1 || dirs[0].Name != "docs" {
		t.Fatalf("dirs = %s, want docs", names(dirs))
	}
	all, dirs, hidden := ShownChildren(n, true)
	if hidden != 0 || len(all) != VisibleSessions+2 || len(dirs) != 1 {
		t.Fatalf("showAll sessions = %d, dirs = %d, hidden %d", len(all), len(dirs), hidden)
	}
}

// A row collected before its directory was registered still joins the
// workspace, and the deepest registered directory holding it wins. A remote
// row is never matched against this machine's registry.
func TestCollectedRowsJoinTheirRegisteredWorkspace(t *testing.T) {
	now := time.Now()
	remote := session("remote", "/repo", "", now)
	remote.Remote, remote.Machine = true, "vps"
	roots := BuildWithWorkspaces([]model.Session{
		session("old", "/Users/alexx/gowork/src/github.com/allenXu93/ankhorage", "", now),
		session("deep", "/repo/sub/deeper", "", now),
		session("plain", "/repo/other", "", now),
		remote,
	}, ByWorkspace, []Workspace{
		{ID: "w-oa", Name: "oneAgent", Path: "/Users/alexx/gowork/src/github.com/allenXu93"},
		{ID: "w-repo", Name: "repo", Path: "/repo"},
		{ID: "w-sub", Name: "sub", Path: "/repo/sub"},
	})
	byName := map[string]*Node{}
	for _, n := range roots {
		byName[n.Name] = n
	}
	for workspace, key := range map[string]string{"oneAgent": "old", "sub": "deep", "repo": "plain"} {
		n := byName[workspace]
		if n == nil || n.Count != 1 || len(n.Children) != 1 || n.Children[0].Session == nil || n.Children[0].Session.Key != key {
			t.Fatalf("%s = %+v, want session %s", workspace, n, key)
		}
	}
	if got := byName["repo"].Children[0].Session; got.Workspace != "repo" || got.WorkspaceID != "w-repo" {
		t.Fatalf("resolved row = %+v, want the repo workspace", got)
	}
}

func find(n *Node, name string) *Node {
	if n.Name == name {
		return n
	}
	for _, c := range n.Children {
		if found := find(c, name); found != nil {
			return found
		}
	}
	return nil
}

func names(nodes []*Node) []string {
	out := make([]string, len(nodes))
	for i, n := range nodes {
		out[i] = n.Name
	}
	return out
}

// A directory whose sessions all live on one remote machine carries that
// machine, so the window can start a conversation there. A local or mixed
// directory carries none.
func TestDirectoryCarriesItsRemoteMachine(t *testing.T) {
	now := time.Now()
	cloud := session("cloud", "/srv/cloud", "", now)
	cloud.Remote, cloud.Machine = true, "cloud"
	roots := Build([]model.Session{cloud}, ByDirectory)
	if got := find(roots[0], "srv/cloud"); got == nil || got.Machine != "cloud" {
		t.Fatalf("cloud node = %+v, want machine cloud", got)
	}

	local := session("local", "/srv/local", "", now)
	roots = Build([]model.Session{cloud, local}, ByDirectory)
	if got := find(roots[0], "srv"); got == nil || got.Machine != "" {
		t.Fatalf("mixed node = %+v, want no machine", got)
	}
}

// The remote view puts each machine at the root, with its own directory tree
// below, and leaves this machine's sessions out.
func TestByRemoteRootsAreMachines(t *testing.T) {
	now := time.Now()
	cloud := session("cloud", "/srv/cloud", "", now)
	cloud.Remote, cloud.Machine = true, "cloud"
	gpu := session("gpu", "/work/gpu", "", now.Add(-time.Minute))
	gpu.Remote, gpu.Machine = true, "gpu"
	local := session("local", "/repo", "", now)

	roots := Build([]model.Session{cloud, gpu, local}, ByRemote)
	if got := names(roots); len(got) != 2 || got[0] != "cloud" || got[1] != "gpu" {
		t.Fatalf("roots = %v, want cloud, gpu", got)
	}
	root := roots[0]
	if !root.MachineRoot || root.Machine != "cloud" || root.Count != 1 {
		t.Fatalf("cloud root = %+v", root)
	}
	if root.Children[0].Depth != 1 {
		t.Fatalf("machine child depth = %d, want 1", root.Children[0].Depth)
	}
	if leaf := find(root, "srv/cloud"); leaf == nil || leaf.Children[0].Session.Key != "cloud" {
		t.Fatalf("cloud tree = %+v", root.Children)
	}
}

// The local view is the directory tree of this machine's sessions only.
func TestByLocalLeavesRemoteSessionsOut(t *testing.T) {
	now := time.Now()
	cloud := session("cloud", "/srv/cloud", "", now)
	cloud.Remote, cloud.Machine = true, "cloud"
	local := session("local", "/repo", "", now)
	roots := Build([]model.Session{cloud, local}, ByLocal)
	if got := names(roots); len(got) != 1 || got[0] != "repo" {
		t.Fatalf("roots = %v, want repo", got)
	}
}

// A workspace's ID is its identity across machines: two directories on two
// machines that share an ID are one workspace row.
func TestByWorkspaceGroupsAcrossMachinesByID(t *testing.T) {
	now := time.Now()
	here := session("here", "/repo/oneAgent", "oneAgent", now)
	here.WorkspaceID = "oneagent"
	away := session("away", "/srv/oneAgent", "oneAgent", now.Add(-time.Minute))
	away.WorkspaceID, away.Remote, away.Machine = "oneagent", true, "cloud"
	other := session("other", "/tmp/notes", "notes", now)
	other.WorkspaceID = "notes"

	roots := BuildWithWorkspaces(
		[]model.Session{here, away, other}, ByWorkspace,
		[]Workspace{{ID: "oneagent", Name: "oneAgent", Path: "/repo/oneAgent"}},
	)
	if got := names(roots); len(got) != 2 || got[0] != "notes" || got[1] != "oneAgent" {
		t.Fatalf("roots = %v, want notes, oneAgent", got)
	}
	one := roots[1]
	if one.Count != 2 || one.Key != "ws:oneagent" {
		t.Fatalf("oneAgent = %+v, want two sessions under ws:oneagent", one)
	}
}

func TestByWorkspaceListsSessionsTogetherAcrossDirectories(t *testing.T) {
	now := time.Now()
	build := session("build", "/work/arsenal-dynamo", "dynamo", now.Add(-time.Hour))
	discussion := session("discussion", "/work/dynamo", "dynamo", now)
	discussion.NativeID = "discussion-thread"
	child := session("child", "/work/dynamo", "dynamo", now.Add(time.Minute))
	child.ParentThreadID = discussion.NativeID
	nested := session("nested", "/work/arsenal-dynamo/components", "dynamo", now.Add(-2*time.Hour))
	workspaces := []Workspace{{Name: "dynamo", Path: "/work/arsenal-dynamo"}}

	roots := BuildWithWorkspaces([]model.Session{build, child, nested, discussion}, ByWorkspace, workspaces)
	if len(roots) != 1 || roots[0].Count != 4 {
		t.Fatalf("roots = %v, want one workspace containing all four sessions", names(roots))
	}
	workspace := roots[0]
	if got := names(workspace.Children); !slices.Equal(got, []string{"discussion", "build", "nested"}) {
		t.Fatalf("workspace rows = %v, want discussion, build, nested", got)
	}
	first := workspace.Children[0]
	if first.Session == nil || first.Session.CWD != "/work/dynamo" || workspace.ActionPath() != "/work/arsenal-dynamo" {
		t.Fatalf("discussion = %+v, workspace action path = %q", first.Session, workspace.ActionPath())
	}
	if len(first.Children) != 1 || first.Children[0].Session == nil || first.Children[0].Session.Key != "child" {
		t.Fatalf("discussion children = %v, want the child agent", names(first.Children))
	}
}

// The activity view groups a workspace's sessions across machines too.
func TestByActivityGroupsWorkspaceAcrossMachines(t *testing.T) {
	now := time.Now()
	here := session("here", "/repo/oneAgent", "oneAgent", now)
	here.WorkspaceID = "oneagent"
	away := session("away", "/srv/oneAgent", "oneAgent", now.Add(-time.Minute))
	away.WorkspaceID, away.Remote, away.Machine = "oneagent", true, "cloud"
	roots := BuildWithWorkspaces(
		[]model.Session{here, away}, ByActivity,
		[]Workspace{{ID: "oneagent", Name: "oneAgent", Path: "/repo/oneAgent"}},
	)
	if len(roots) != 1 || roots[0].Count != 2 || !roots[0].Workspace {
		t.Fatalf("roots = %+v, want one workspace with two sessions", roots)
	}
}

// The server workspace is what rows from two machines with different machine
// IDs share: both the workspace view and the activity view group them under
// the server's name.
func TestServerWorkspaceGroupsRowsWithDifferentMachineIDs(t *testing.T) {
	now := time.Now()
	here := session("here", "/repo/oneAgent", "oneAgent", now)
	here.WorkspaceID = "git:github.com/acme/oneAgent"
	here.WorkspaceGroup, here.WorkspaceGroupID = "oneAgent", "ws_abc"
	away := session("away", "/srv/oneAgent", "oneAgent", now.Add(-time.Minute))
	away.WorkspaceID, away.Remote, away.Machine = "name:oneAgent", true, "cloud"
	away.WorkspaceGroup, away.WorkspaceGroupID = "oneAgent", "ws_abc"
	sessions := []model.Session{here, away}

	roots := Build(sessions, ByWorkspace)
	if len(roots) != 1 || roots[0].Key != "ws:ws_abc" || roots[0].Name != "oneAgent" || roots[0].Count != 2 {
		t.Fatalf("workspace roots = %+v", roots)
	}
	roots = Build(sessions, ByActivity)
	if len(roots) != 1 || !roots[0].Workspace || roots[0].Count != 2 || roots[0].Name != "oneAgent" {
		t.Fatalf("activity roots = %+v", roots)
	}
}

func TestWorkspaceWorktreeTimeline(t *testing.T) {
	now := time.Now()
	wt := session("linked", "/elsewhere/topic", "repo", now)
	wt.IsWorktree = true
	sub := session("sub", "/repo/src", "repo", now.Add(-time.Minute))
	root := session("main", "/repo", "repo", now.Add(-time.Hour))
	root.Pinned = true
	loose := session("loose", "/elsewhere/unassigned", "", now)
	loose.IsWorktree = true
	roots := BuildWithWorkspaces([]model.Session{root, sub, loose, wt}, ByWorkspace, []Workspace{{Name: "repo", Path: "/repo"}})
	if len(roots) != 2 || !slices.Equal(names(roots[0].Children), []string{"linked", "sub", "main"}) || !slices.Equal(names(roots[1].Children), []string{"loose"}) {
		t.Fatalf("unexpected workspace rows: %+v", roots)
	}
	if got := roots[0].Children[0].Session; got == nil || !got.IsWorktree || got.CWD != wt.CWD {
		t.Fatalf("lost execution directory: %+v", got)
	}
}
