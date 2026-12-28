package tree

import (
	"path"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
)

type nativeIdentity struct{ machine, engine, id string }

// ParentKeys resolves only explicit agent ancestry. Titles and ordinary forks
// are not identities. Removing cyclic edges leaves malformed rows visible.
func ParentKeys(sessions []model.Session) map[string]string {
	byNative := make(map[nativeIdentity]string, len(sessions))
	for _, s := range sessions {
		if s.NativeID != "" {
			byNative[nativeIdentity{s.Machine, s.Engine, s.NativeID}] = s.Key
		}
	}
	parents := make(map[string]string)
	for _, s := range sessions {
		if s.ParentThreadID == "" {
			continue
		}
		if parent, ok := byNative[nativeIdentity{s.Machine, s.Engine, s.ParentThreadID}]; ok && parent != s.Key {
			parents[s.Key] = parent
		}
	}
	for _, s := range sessions {
		seen := map[string]bool{}
		for key := s.Key; parents[key] != ""; key = parents[key] {
			if seen[key] {
				delete(parents, key)
				break
			}
			seen[key] = true
		}
	}
	return parents
}

// WithAncestors retains context when only a child matches a search or recent
// window. Callers supply eligible ancestors, excluding archived/hidden machines.
func WithAncestors(selected, eligible []model.Session) []model.Session {
	parents := ParentKeys(eligible)
	byKey := make(map[string]model.Session, len(eligible))
	for _, s := range eligible {
		byKey[s.Key] = s
	}
	out := append([]model.Session(nil), selected...)
	seen := make(map[string]bool, len(selected))
	for _, s := range selected {
		seen[s.Key] = true
	}
	for _, s := range selected {
		for key := parents[s.Key]; key != "" && !seen[key]; key = parents[key] {
			seen[key] = true
			out = append(out, byKey[key])
		}
	}
	return out
}

func agentRoots(sessions []model.Session) ([]model.Session, map[string][]model.Session) {
	parents := ParentKeys(sessions)
	var roots []model.Session
	children := make(map[string][]model.Session)
	for _, s := range sessions {
		if parent := parents[s.Key]; parent != "" {
			children[parent] = append(children[parent], s)
		} else {
			roots = append(roots, s)
		}
	}
	return roots, children
}

func attachAgents(nodes []*Node, children map[string][]model.Session) {
	for _, n := range nodes {
		if n.Session != nil {
			for _, s := range children[n.Session.Key] {
				n.Children = append(n.Children, &Node{
					Key: "session:" + s.Key, Name: AgentLabel(s), Path: s.CWD,
					Session: &s, Depth: n.Depth + 1,
				})
			}
			sortSessionNodes(n.Children)
		}
		attachAgents(n.Children, children)
		n.Count = 0
		if n.Session != nil {
			n.Count = 1
		}
		for _, child := range n.Children {
			n.Count += child.Count
		}
	}
}

// AgentLabel is a display label only; the original title remains available in
// the conversation and its tooltip.
func AgentLabel(s model.Session) string {
	if s.BTW {
		return "BTW · " + s.Title
	}
	if s.ParentThreadID == "" {
		if s.IsWorktree && (s.Title == "" || s.Title == s.CWD) {
			return "未命名会话"
		}
		return s.Title
	}
	label := path.Base(strings.TrimRight(strings.TrimSpace(s.AgentPath), "/"))
	if label == "" || label == "." || label == "/" {
		label = s.NativeID
	}
	if label == "" {
		label = s.Key
	}
	return "Agent · " + label
}
