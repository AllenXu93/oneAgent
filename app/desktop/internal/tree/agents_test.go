package tree

import (
	"fmt"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
)

func agentSession(id, parent, machine, cwd string) model.Session {
	return model.Session{
		Key: machine + ":codex:" + id, NativeID: id, ParentThreadID: parent,
		Engine: "codex", Machine: machine, CWD: cwd,
		Title: "same inherited title", AgentPath: "ChatGPT/agent/" + id,
		Updated: time.Now(),
	}
}

func sessionNodes(nodes []*Node) map[string]*Node {
	out := map[string]*Node{}
	var walk func([]*Node)
	walk = func(nodes []*Node) {
		for _, n := range nodes {
			if n.Session != nil {
				out[n.Session.Key] = n
			}
			walk(n.Children)
		}
	}
	walk(nodes)
	return out
}

func TestAgentFamilyStaysUnderParentAcrossDirectoriesAndWorkspaces(t *testing.T) {
	parent := agentSession("parent", "", "mac", "/repo/main")
	parent.Workspace, parent.WorkspaceID = "main", "main-id"
	rows := []model.Session{parent}
	for i := range 18 {
		child := agentSession(fmt.Sprintf("child-%02d", i), "parent", "mac", "/repo/pilot-multiframework-gray")
		child.Workspace, child.WorkspaceID = "pilot", "pilot-id"
		rows = append(rows, child)
	}
	for _, mode := range []Mode{ByDirectory, ByLocal, ByActivity, ByWorkspace} {
		t.Run(fmt.Sprint(mode), func(t *testing.T) {
			roots := BuildWithWorkspaces(rows, mode, []Workspace{{ID: "main-id", Name: "main"}})
			nodes := sessionNodes(roots)
			p := nodes[parent.Key]
			if len(nodes) != 19 || p == nil || len(p.Children) != 18 || p.Count != 19 {
				t.Fatalf("family: nodes=%d parent=%+v", len(nodes), p)
			}
			if !p.Branch() || p.DefaultOpen() {
				t.Fatal("parent must be an initially folded selectable branch")
			}
			for _, child := range p.Children {
				if child.Depth != p.Depth+1 || child.Name != AgentLabel(*child.Session) {
					t.Fatalf("child depth/label = %+v", child)
				}
			}
			var count int
			for _, root := range roots {
				count += root.Count
				if !root.DefaultOpen() {
					t.Fatal("folder/workspace must initially open")
				}
			}
			if count != 19 {
				t.Fatalf("folder count=%d, want all 19 sessions exactly once", count)
			}
		})
	}
}

func TestNestedAgentsMissingParentsCyclesAndIdentityIsolation(t *testing.T) {
	rows := []model.Session{
		agentSession("root", "", "mac", "/one"),
		agentSession("child", "root", "mac", "/two"),
		agentSession("nested", "child", "mac", "/three"),
		agentSession("orphan", "absent", "mac", "/orphan"),
		agentSession("a", "b", "mac", "/cycle"),
		agentSession("b", "a", "mac", "/cycle"),
		agentSession("self", "self", "mac", "/cycle"),
		agentSession("foreign", "root", "linux", "/remote"),
		agentSession("fork", "", "mac", "/one"), // same title is not agent ancestry
	}
	otherEngine := agentSession("other-engine", "root", "mac", "/other")
	otherEngine.Engine = "claude"
	rows = append(rows, otherEngine)
	roots := Build(rows, ByDirectory)
	nodes := sessionNodes(roots)
	if len(nodes) != len(rows) {
		t.Fatalf("lost a missing-parent or cyclic session: %d/%d", len(nodes), len(rows))
	}
	p := nodes[rows[0].Key]
	if len(p.Children) != 1 || p.Children[0].Session.Key != rows[1].Key || len(p.Children[0].Children) != 1 {
		t.Fatalf("nested ancestry=%+v", p)
	}
	parents := ParentKeys(rows)
	for _, index := range []int{3, 6, 7, 8, 9} {
		if parents[rows[index].Key] != "" {
			t.Fatalf("unrelated/orphan session was nested: %s", rows[index].Key)
		}
	}
	var count int
	for _, root := range roots {
		count += root.Count
	}
	if count != len(rows) {
		t.Fatalf("count=%d want %d", count, len(rows))
	}
}

func TestAgentAncestorsAndWorkspaceOrphanFallback(t *testing.T) {
	parent := agentSession("parent", "", "mac", "/main")
	child := agentSession("child", "parent", "mac", "/pilot")
	nested := agentSession("nested", "child", "mac", "/pilot/nested")
	rows := WithAncestors([]model.Session{nested}, []model.Session{parent, child, nested})
	if len(rows) != 3 {
		t.Fatalf("ancestor context=%+v", rows)
	}
	for _, visible := range [][]model.Session{rows, {child}} {
		roots := Build(visible, ByWorkspace)
		if len(sessionNodes(roots)) != len(visible) {
			t.Fatal("workspace view hid an agent family without registered workspaces")
		}
	}
	if parent.Title != "same inherited title" || AgentLabel(child) != "Agent · child" {
		t.Fatal("agent label changed the original conversation title")
	}
}

func TestAgentParentNativeIDIsScopedToMachineAndEngine(t *testing.T) {
	mac := agentSession("same-id", "", "mac", "/repo")
	linux := agentSession("same-id", "", "linux", "/repo")
	child := agentSession("child", "same-id", "linux", "/other")
	linux.Remote, child.Remote = true, true
	roots := Build([]model.Session{mac, linux, child}, ByDirectory)
	nodes := sessionNodes(roots)
	if len(nodes[mac.Key].Children) != 0 || len(nodes[linux.Key].Children) != 1 || nodes[linux.Key].Children[0].Session.Key != child.Key {
		t.Fatal("same native ID on another machine captured the child")
	}
	roots = Build([]model.Session{mac, linux, child}, ByRemote)
	if len(sessionNodes(roots)) != 2 {
		t.Fatal("remote mode must keep the remote family together without a local parent")
	}
}
