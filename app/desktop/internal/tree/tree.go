// Package tree groups sessions into the sidebar's views: a flat list of recent
// sessions, the directories they ran in, and the workspaces they belong to.
package tree

import (
	"cmp"
	"path/filepath"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
)

// Mode is how the sidebar groups sessions.
type Mode int

// The constants are in the sidebar's order: the default activity view first,
// then the two grouped views. The segmented control binds its index directly
// to the mode, so the order here is part of the interface.
const (
	// ByActivity is a flat list of sessions active in a recent window.
	ByActivity Mode = iota
	// ByDirectory groups sessions by the working directory, nesting them as
	// the filesystem does.
	ByDirectory
	// ByWorkspace groups sessions under their registered workspace.
	ByWorkspace
)

// Node is one row of the sidebar tree: a directory, a workspace, or a
// session. A node with a Session is a leaf.
type Node struct {
	Key      string
	Name     string
	Path     string
	Session  *model.Session
	Children []*Node
	// Workspace marks a row that groups sessions by a registered workspace
	// rather than by its directory.
	Workspace bool
	// Count is the number of sessions at or under the node.
	Count int
	// Depth is 0 at the top, to indent by.
	Depth int
	// Machine names the remote machine a directory belongs to, when every
	// session under it is remote and comes from the same machine. Empty for a
	// local or mixed directory.
	Machine string
}

// Workspace is a registered workspace supplied by the caller. The registry
// belongs to the session stores, so the tree only carries the two fields it
// groups and labels by.
type Workspace struct {
	Name string
	Path string
}

// Branch reports whether the node opens to children.
func (n *Node) Branch() bool { return n.Session == nil && len(n.Children) > 0 }

// Build makes the sidebar's roots from an already filtered and sorted list of
// sessions. It knows no workspaces, so the workspace mode groups by the names
// the rows carry and the activity mode groups by directory.
func Build(sessions []model.Session, mode Mode) []*Node {
	return BuildWithWorkspaces(sessions, mode, nil)
}

// BuildWithWorkspaces makes the roots with the machine's registered
// workspaces. The workspace mode lists every workspace, even an empty one; the
// activity mode groups the sessions that belong to one under its name and
// leaves the rest in the directory tree.
func BuildWithWorkspaces(sessions []model.Session, mode Mode, workspaces []Workspace) []*Node {
	switch mode {
	case ByWorkspace:
		return byWorkspace(sessions, workspaces)
	case ByActivity:
		return byActivity(sessions, workspaces)
	default:
		return byDirectory(sessions)
	}
}

// byDirectory builds the filesystem hierarchy and compresses chains of
// single-child directories, so a sidebar shows "gowork/src/app" as one row
// rather than three.
func byDirectory(sessions []model.Session) []*Node {
	root := newDir("", "")
	for i := range sessions {
		s := &sessions[i]
		parts := splitPath(s.CWD)
		if len(parts) == 0 {
			parts = []string{"/"}
		}
		d := root
		for _, part := range parts {
			d = d.child(part)
		}
		d.sessions = append(d.sessions, s)
	}

	roots := make([]*Node, 0, len(root.children))
	for _, d := range root.children {
		roots = append(roots, convert(d, 0))
	}
	sortNodes(roots)
	return roots
}

type dir struct {
	name     string
	path     string
	children map[string]*dir
	sessions []*model.Session
}

func newDir(name, path string) *dir {
	return &dir{name: name, path: path, children: map[string]*dir{}}
}

func (d *dir) child(name string) *dir {
	if c, ok := d.children[name]; ok {
		return c
	}
	path := name
	if d.path != "" && d.path != "/" {
		path = filepath.Join(d.path, name)
	} else if d.path == "/" {
		path = "/" + name
	}
	c := newDir(name, path)
	d.children[name] = c
	return c
}

func convert(d *dir, depth int) *Node {
	// A directory with one subdirectory and no sessions of its own reads as
	// one row: /Users/alexx/gowork/... is more useful than four rows.
	for len(d.sessions) == 0 && len(d.children) == 1 {
		var only *dir
		for _, c := range d.children {
			only = c
		}
		if d.name == "" {
			d = only
			continue
		}
		merged := newDir(d.name+"/"+only.name, only.path)
		merged.children = only.children
		merged.sessions = only.sessions
		d = merged
	}

	n := &Node{
		Key:   "dir:" + d.path,
		Name:  d.name,
		Path:  d.path,
		Depth: depth,
	}
	if n.Name == "" {
		n.Name = "/"
	}

	for _, s := range d.sessions {
		n.Children = append(n.Children, &Node{
			Key:     "session:" + s.Key,
			Name:    s.Title,
			Path:    s.CWD,
			Session: s,
			Count:   1,
			Depth:   depth + 1,
		})
	}
	slices.SortStableFunc(n.Children, func(a, b *Node) int {
		// Sessions first, most recent first; then directories by name.
		if (a.Session == nil) != (b.Session == nil) {
			if a.Session != nil {
				return -1
			}
			return 1
		}
		if a.Session != nil {
			if a.Session.Pinned != b.Session.Pinned {
				if a.Session.Pinned {
					return -1
				}
				return 1
			}
			return cmp.Compare(b.Session.Updated.Unix(), a.Session.Updated.Unix())
		}
		return cmp.Compare(a.Name, b.Name)
	})

	names := make([]string, 0, len(d.children))
	for name := range d.children {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		n.Children = append(n.Children, convert(d.children[name], depth+1))
	}

	// Session children already count one each, so summing the children
	// counts every session exactly once.
	n.Count = 0
	for _, c := range n.Children {
		n.Count += c.Count
	}
	n.Machine = commonMachine(n.Children)
	return n
}

// commonMachine returns the one remote machine every child belongs to. A
// local session, or two machines under one path, makes the directory mixed
// and gives it no single machine to start a conversation on.
func commonMachine(children []*Node) string {
	machine := ""
	for _, c := range children {
		child := ""
		if c.Session != nil {
			if !c.Session.Remote {
				return ""
			}
			child = c.Session.Machine
		} else {
			child = c.Machine
		}
		if child == "" {
			return ""
		}
		if machine == "" {
			machine = child
		} else if machine != child {
			return ""
		}
	}
	return machine
}

// byWorkspace groups sessions under their registered workspace. Every
// registered workspace is a row, even one with no sessions: the mode is the
// place to see the names the user chose. A session outside every workspace is
// left out; the directory and activity modes are where it shows.
func byWorkspace(sessions []model.Session, workspaces []Workspace) []*Node {
	entries := workspaces
	if len(entries) == 0 {
		// Without a registry, the rows' own workspace names are all there is.
		seen := map[string]bool{}
		for _, s := range sessions {
			name := strings.TrimSpace(s.Workspace)
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			entries = append(entries, Workspace{Name: name})
		}
	}
	byName := map[string][]model.Session{}
	for _, s := range sessions {
		if name := strings.TrimSpace(s.Workspace); name != "" {
			byName[name] = append(byName[name], s)
		}
	}
	roots := make([]*Node, 0, len(entries))
	for _, w := range entries {
		roots = append(roots, workspaceNode(w, byName[w.Name]))
	}
	sortNodes(roots)
	return roots
}

// byActivity groups the sessions in the window by workspace when the
// workspace is registered, and by directory otherwise. A workspace the user
// set up is a heading, not a directory to dig through.
func byActivity(sessions []model.Session, workspaces []Workspace) []*Node {
	if len(workspaces) == 0 {
		return byDirectory(sessions)
	}
	known := make(map[string]bool, len(workspaces))
	for _, w := range workspaces {
		known[w.Name] = true
	}
	byName := map[string][]model.Session{}
	var directories []model.Session
	for _, s := range sessions {
		if s.Workspace != "" && known[s.Workspace] {
			byName[s.Workspace] = append(byName[s.Workspace], s)
			continue
		}
		directories = append(directories, s)
	}
	var roots []*Node
	for _, w := range workspaces {
		list := byName[w.Name]
		if len(list) == 0 {
			continue
		}
		roots = append(roots, workspaceNode(w, list))
	}
	sortNodes(roots)
	return append(roots, byDirectory(directories)...)
}

// workspaceNode is the heading of one workspace and its sessions.
func workspaceNode(w Workspace, sessions []model.Session) *Node {
	n := &Node{Key: "ws:" + w.Name, Name: w.Name, Path: w.Path, Workspace: true}
	for i := range sessions {
		s := &sessions[i]
		n.Children = append(n.Children, &Node{
			Key: "session:" + s.Key, Name: s.Title, Path: s.CWD,
			Session: s, Count: 1, Depth: 1,
		})
	}
	sortSessionNodes(n.Children)
	n.Count = len(n.Children)
	return n
}

// sortSessionNodes keeps pinned sessions first, then the newest.
func sortSessionNodes(nodes []*Node) {
	slices.SortStableFunc(nodes, func(a, b *Node) int {
		if a.Session.Pinned != b.Session.Pinned {
			if a.Session.Pinned {
				return -1
			}
			return 1
		}
		return cmp.Compare(b.Session.Updated.Unix(), a.Session.Updated.Unix())
	})
}

func sortNodes(nodes []*Node) {
	slices.SortStableFunc(nodes, func(a, b *Node) int {
		return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
}

// splitPath breaks an absolute path into its components without the root.
func splitPath(p string) []string {
	p = filepath.Clean(p)
	vol := filepath.VolumeName(p)
	rest := strings.TrimPrefix(p, vol)
	rest = strings.Trim(rest, string(filepath.Separator))
	if rest == "" {
		return nil
	}
	parts := strings.Split(rest, string(filepath.Separator))
	if vol != "" {
		parts = append([]string{vol}, parts...)
	}
	return parts
}
