// Package tree groups sessions into the sidebar's views: a flat list of recent
// sessions, the directories they ran in, and the workspaces they belong to.
package tree

import (
	"cmp"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/store"
)

// Mode is how the sidebar groups sessions.
type Mode int

const (
	// ByActivity is a flat list of sessions active in a recent window.
	ByActivity Mode = iota
	// ByLocal groups this machine's sessions by working directory.
	ByLocal
	// ByRemote groups the other machines' sessions under the machine each one
	// runs on, with the same directory tree below.
	ByRemote
	// ByWorkspace groups sessions under their registered workspace, across
	// machines.
	ByWorkspace
	// ByDirectory groups every session by the working directory, nesting them
	// as the filesystem does.
	ByDirectory
)

// Node is one row of the sidebar tree: a directory, a workspace, or a
// session. A session can have child agent sessions.
type Node struct {
	Key      string
	Name     string
	Path     string
	Session  *model.Session
	Task     *store.Ref
	Children []*Node
	// Workspace marks a row that groups sessions by a registered workspace
	// rather than by its directory.
	Workspace bool
	// Project is the provider's explicit project, separate from the execution
	// directory and oneAgent's registered workspace.
	Project       bool
	ProjectID     string
	ProjectEngine string
	ProjectPath   string
	// Pinned and Position carry workspace ordering metadata for sidebar sorting.
	Pinned   bool
	Position int
	// Count is the number of sessions at or under the node.
	Count int
	// Depth is 0 at the top, to indent by.
	Depth int
	// Machine is the machine a remote node belongs to, or the name of a
	// machine root. Empty for a local or mixed directory.
	Machine string
	// MachineRoot marks a top-level row that groups one machine's sessions.
	MachineRoot bool
}

// Workspace is a registered workspace supplied by the caller. The registry
// belongs to the session stores, so the tree only carries the fields it groups
// and labels by. ID is the workspace's cross-machine identity; Name is the
// label this machine registered.
type Workspace struct {
	// ID is the machine workspace's own ID. GroupID, when set, is the server
	// workspace it was merged into and is what two machines' rows share.
	ID            string
	Name          string
	Path          string
	Paths         []string
	GroupID       string
	SourceProject string
	Pinned        bool
	Position      int
}

// Branch reports whether the node opens to children.
func (n *Node) Branch() bool { return len(n.Children) > 0 }

// DefaultOpen exposes folders while keeping child agents folded initially.
func (n *Node) DefaultOpen() bool { return n.Session == nil }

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
	if mode == ByLocal {
		sessions = localOnly(sessions)
	} else if mode == ByRemote {
		sessions = remoteOnly(sessions)
	}
	sessions = ResolveWorkspaces(sessions, workspaces)
	top, children := agentRoots(sessions)
	mappedProjects := mappedSourceProjects(workspaces)
	var projects []*Node
	if mode != ByRemote {
		projects, top = projectNodes(top, mode == ByActivity || mode == ByWorkspace, mappedProjects)
	}
	var roots []*Node
	switch mode {
	case ByWorkspace:
		roots = byWorkspace(top, workspaces)
		var unassigned []model.Session
		for _, s := range top {
			if sessionWorkspaceKey(s) == "" {
				unassigned = append(unassigned, s)
			}
		}
		if directories := byDirectoryWithProjects(unassigned, projects); len(directories) > 0 {
			addDepth(directories, 1)
			roots = append(roots, &Node{Key: "unassigned-workspace", Name: "未归组", Children: directories})
		}
	case ByActivity:
		roots = byActivity(top, workspaces, projects)
	case ByLocal:
		roots = byDirectoryWithProjects(top, projects)
	case ByRemote:
		roots = byMachine(top)
	default:
		roots = byDirectoryWithProjects(top, projects)
	}
	attachAgents(roots, children)
	return roots
}

func mappedSourceProjects(workspaces []Workspace) map[string]bool {
	out := map[string]bool{}
	for _, w := range workspaces {
		if sp := strings.TrimSpace(w.SourceProject); sp != "" {
			out[sp] = true
		}
	}
	return out
}

// ResolveWorkspaces fills in the workspace for older local rows from their
// registered directory or project. The deepest registered directory wins.
func ResolveWorkspaces(sessions []model.Session, workspaces []Workspace) []model.Session {
	if len(workspaces) == 0 {
		return sessions
	}
	byProject := map[string]Workspace{}
	for _, w := range workspaces {
		if sp := strings.TrimSpace(w.SourceProject); sp != "" {
			byProject[sp] = w
		}
	}
	out := sessions
	copied := false
	for i := range sessions {
		s := &sessions[i]
		if s.Remote || s.WorkspaceOverride == "none" || s.Workspace != "" ||
			s.WorkspaceID != "" || s.WorkspaceGroupID != "" || s.WorkspaceGroup != "" {
			continue
		}
		best := -1
		bestLength := 0
		if s.CWD != "" {
			for j := range workspaces {
				w := &workspaces[j]
				dirs := w.Paths
				if len(dirs) == 0 {
					dirs = []string{w.Path}
				}
				for _, dir := range dirs {
					if len(dir) > bestLength && store.UnderDir(s.CWD, dir) {
						best, bestLength = j, len(dir)
					}
				}
			}
		}
		var matched Workspace
		found := false
		if best >= 0 {
			matched, found = workspaces[best], true
		} else if s.ProjectID != "" {
			if w, ok := byProject[s.Engine+":"+s.ProjectID]; ok {
				matched, found = w, true
			} else if w, ok := byProject[s.ProjectID]; ok {
				matched, found = w, true
			}
		}
		if !found {
			continue
		}
		if !copied {
			out = slices.Clone(sessions)
			copied = true
		}
		out[i].Workspace, out[i].WorkspaceID = matched.Name, matched.ID
		if matched.GroupID != "" {
			out[i].WorkspaceGroupID = matched.GroupID
		}
	}
	return out
}

func localOnly(sessions []model.Session) []model.Session {
	out := make([]model.Session, 0, len(sessions))
	for _, s := range sessions {
		if !s.Remote {
			out = append(out, s)
		}
	}
	return out
}

func remoteOnly(sessions []model.Session) []model.Session {
	out := make([]model.Session, 0, len(sessions))
	for _, s := range sessions {
		if s.Remote {
			out = append(out, s)
		}
	}
	return out
}

// unknownMachine labels a remote session whose machine the store did not name.
const unknownMachine = "其他机器"

// byMachine makes one root per remote machine, holding that machine's own
// directory tree. The tree is the same filesystem hierarchy as the local view,
// so a machine reads like another computer rather than another list.
func byMachine(sessions []model.Session) []*Node {
	groups := map[string][]model.Session{}
	for _, s := range sessions {
		name := strings.TrimSpace(s.Machine)
		if name == "" {
			name = unknownMachine
		}
		groups[name] = append(groups[name], s)
	}
	names := make([]string, 0, len(groups))
	for name := range groups {
		names = append(names, name)
	}
	slices.Sort(names)
	roots := make([]*Node, 0, len(names))
	for _, name := range names {
		projects, unassigned := projectNodes(groups[name], false, nil)
		children := byDirectoryWithProjects(unassigned, projects)
		addDepth(children, 1)
		n := &Node{
			Key: "machine:" + name, Name: name, Machine: name,
			MachineRoot: true, Depth: 0, Children: children,
		}
		n.Count = 0
		for _, c := range children {
			n.Count += c.Count
		}
		roots = append(roots, n)
	}
	return roots
}

// addDepth shifts a subtree down by extra rows, so a tree nested under a
// machine root indents like any other branch.
func addDepth(nodes []*Node, extra int) {
	for _, n := range nodes {
		n.Depth += extra
		addDepth(n.Children, extra)
	}
}

// byDirectory builds the filesystem hierarchy and compresses chains of
// single-child directories, so a sidebar shows "gowork/src/app" as one row
// rather than three.
func byDirectory(sessions []model.Session) []*Node {
	return byDirectoryWithProjects(sessions, nil)
}

// Native projects occupy their project-root directory in the same filesystem
// tree as ordinary sessions. A worktree's execution CWD remains on its session.
func byDirectoryWithProjects(sessions []model.Session, projects []*Node) []*Node {
	root := newDir("", "")
	absolute := newDir("", string(filepath.Separator))
	locate := func(path string) *dir {
		d := root
		if filepath.IsAbs(path) {
			d = absolute
		}
		for _, part := range splitPath(path) {
			d = d.child(part)
		}
		return d
	}
	for i := range sessions {
		s := &sessions[i]
		d := locate(s.CWD)
		d.sessions = append(d.sessions, s)
	}
	var withoutPath []*Node
	for _, project := range projects {
		if strings.TrimSpace(project.ProjectPath) == "" {
			withoutPath = append(withoutPath, project)
			continue
		}
		d := locate(project.ProjectPath)
		d.projects = append(d.projects, project)
	}

	roots := make([]*Node, 0, len(root.children))
	for _, d := range root.children {
		roots = append(roots, convert(d, 0))
	}
	if len(absolute.sessions) > 0 || len(absolute.projects) > 0 {
		// An explicit root-directory session/project owns the absolute tree.
		roots = append(roots, convert(absolute, 0))
	} else {
		// The absolute root is only an anchor for action paths. Do not add an
		// otherwise empty "/" row above the existing compressed directory roots.
		for _, d := range absolute.children {
			roots = append(roots, convert(d, 0))
		}
	}
	sortNodes(roots)
	return append(roots, withoutPath...)
}

type dir struct {
	name     string
	path     string
	children map[string]*dir
	sessions []*model.Session
	projects []*Node
}

func newDir(name, path string) *dir {
	return &dir{name: name, path: path, children: map[string]*dir{}}
}

func (d *dir) child(name string) *dir {
	if c, ok := d.children[name]; ok {
		return c
	}
	path := filepath.Join(d.path, name)
	c := newDir(name, path)
	d.children[name] = c
	return c
}

func convert(d *dir, depth int) *Node {
	// A directory with one subdirectory and no sessions of its own reads as
	// one row: /Users/alexx/gowork/... is more useful than four rows.
	for len(d.sessions) == 0 && len(d.projects) == 0 && len(d.children) == 1 {
		var only *dir
		for _, c := range d.children {
			only = c
		}
		// Keep the parent directory as context for the provider's project
		// name, rather than flattening that project into a sidebar root.
		if len(only.projects) > 0 {
			break
		}
		if d.name == "" {
			d = only
			continue
		}
		merged := newDir(d.name+"/"+only.name, only.path)
		merged.children = only.children
		merged.sessions = only.sessions
		merged.projects = only.projects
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
	if len(d.projects) == 1 && (len(d.sessions) == 0 || projectOwnsDirectory(d.projects[0], d)) {
		// The project itself is this directory's group; an extra directory
		// with the exact same path — and, once sessions ran there, the same
		// name — would read as a folder inside a folder of its own name.
		n = d.projects[0]
		addDepth([]*Node{n}, depth)
	} else {
		for _, project := range d.projects {
			addDepth([]*Node{project}, depth+1)
			n.Children = append(n.Children, project)
		}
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

// projectOwnsDirectory says the project is this very directory: it carries the
// folder's own name, so a directory row above it would show the same heading
// twice and read as a folder nested in itself.
func projectOwnsDirectory(project *Node, d *dir) bool {
	return strings.TrimSpace(project.Name) == d.name &&
		filepath.Clean(project.ProjectPath) == filepath.Clean(d.path)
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
	byKey := map[string][]model.Session{}
	for _, s := range sessions {
		if key := sessionWorkspaceKey(s); key != "" {
			byKey[key] = append(byKey[key], s)
		}
	}
	entries := mergeWorkspaces(sessions, workspaces)
	seen := make(map[string]bool, len(entries))
	roots := make([]*Node, 0, len(entries))
	for _, w := range entries {
		key := workspaceKey(w)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		roots = append(roots, workspaceWithDirectories(w, byKey[key]))
	}
	sortWorkspaceNodes(roots)
	return roots
}

// Keep sessions at the workspace root beside its directory branches.
func workspaceWithDirectories(w Workspace, sessions []model.Session) *Node {
	if w.Path == "" {
		return workspaceNode(w, sessions)
	}
	root := newDir("", w.Path)
	var direct, outside []model.Session
	for _, s := range sessions {
		relative, err := filepath.Rel(w.Path, s.CWD)
		switch {
		case s.CWD == "" || relative == ".":
			direct = append(direct, s)
		case err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)):
			outside = append(outside, s)
		default:
			dir := root
			for part := range strings.SplitSeq(relative, string(filepath.Separator)) {
				dir = dir.child(part)
			}
			dir.sessions = append(dir.sessions, &s)
		}
	}
	n := workspaceNode(w, direct)
	directories := byDirectory(outside)
	addDepth(directories, 1)
	for _, child := range root.children {
		directories = append(directories, convert(child, 1))
	}
	sortNodes(directories)
	var scopeKeys func([]*Node)
	scopeKeys = func(nodes []*Node) {
		for _, dir := range nodes {
			if dir.Session == nil {
				dir.Key = n.Key + ":" + dir.Key
				scopeKeys(dir.Children)
			}
		}
	}
	scopeKeys(directories)
	n.Children = append(n.Children, directories...)
	n.Count = len(sessions)
	return n
}

// mergeWorkspaces adds the workspaces the rows name but the machine's registry
// does not hold. A workspace registered on another machine still groups here;
// hiding its sessions would make the mode lie about what exists.
func mergeWorkspaces(sessions []model.Session, workspaces []Workspace) []Workspace {
	entries := append([]Workspace(nil), workspaces...)
	seen := make(map[string]bool, len(entries))
	for _, w := range entries {
		seen[workspaceKey(w)] = true
	}
	for _, s := range sessions {
		key := sessionWorkspaceKey(s)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		entries = append(entries, sessionWorkspace(s))
	}
	return entries
}

// workspaceKey is a registered workspace's identity across machines: the
// server's ID once it was merged, its own ID otherwise, and its name when it
// has neither.
func workspaceKey(w Workspace) string {
	if id := strings.TrimSpace(w.GroupID); id != "" {
		return id
	}
	if id := strings.TrimSpace(w.ID); id != "" {
		return id
	}
	return strings.TrimSpace(w.Name)
}

// sessionWorkspaceKey is the workspace a row belongs to. The server workspace
// is what rows merged across machines share; WorkspaceID is the machine's own
// ID, and the name is the older rows' fallback.
func sessionWorkspaceKey(s model.Session) string {
	if id := strings.TrimSpace(s.WorkspaceGroupID); id != "" {
		return id
	}
	if id := strings.TrimSpace(s.WorkspaceID); id != "" {
		return id
	}
	return strings.TrimSpace(s.Workspace)
}

// sessionWorkspace is the heading a row adds when no registered workspace
// names its key. The server's name wins, as it is the one every machine sees.
func sessionWorkspace(s model.Session) Workspace {
	return Workspace{
		ID:      s.WorkspaceID,
		GroupID: s.WorkspaceGroupID,
		Name:    firstText(s.WorkspaceGroup, s.Workspace),
	}
}

func firstText(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// byActivity groups the sessions in the window by workspace when the
// workspace is registered, and by directory otherwise. A workspace the user
// set up is a heading, not a directory to dig through.
func byActivity(sessions []model.Session, workspaces []Workspace, projects []*Node) []*Node {
	known := make(map[string]bool, len(workspaces))
	for _, w := range workspaces {
		known[workspaceKey(w)] = true
	}
	// A workspace another machine registered still groups in this view when
	// its rows carry the cross-machine ID. A bare name without one is not
	// enough: only a registered workspace is a heading here.
	entries := append([]Workspace(nil), workspaces...)
	for _, s := range sessions {
		id := strings.TrimSpace(s.WorkspaceGroupID)
		if id == "" {
			id = strings.TrimSpace(s.WorkspaceID)
		}
		if id == "" || known[id] {
			continue
		}
		known[id] = true
		entries = append(entries, sessionWorkspace(s))
	}
	byKey := map[string][]model.Session{}
	var directories []model.Session
	for _, s := range sessions {
		if key := sessionWorkspaceKey(s); key != "" && known[key] {
			byKey[key] = append(byKey[key], s)
			continue
		}
		directories = append(directories, s)
	}
	var roots []*Node
	for _, w := range entries {
		list := byKey[workspaceKey(w)]
		if len(list) == 0 {
			continue
		}
		roots = append(roots, workspaceNode(w, list))
	}
	sortWorkspaceNodes(roots)
	return append(roots, byDirectoryWithProjects(directories, projects)...)
}

// workspaceNode is the heading of one workspace and its sessions.
func workspaceNode(w Workspace, sessions []model.Session) *Node {
	key := workspaceKey(w)
	name := strings.TrimSpace(w.Name)
	if name == "" {
		name = key
	}
	n := &Node{
		Key: "ws:" + key, Name: name, Path: w.Path, Workspace: true,
		Pinned: w.Pinned, Position: w.Position,
	}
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

func sortWorkspaceNodes(nodes []*Node) {
	slices.SortStableFunc(nodes, func(a, b *Node) int {
		if a.Pinned != b.Pinned {
			if a.Pinned {
				return -1
			}
			return 1
		}
		if a.Position != b.Position {
			if a.Position > 0 && b.Position > 0 {
				return cmp.Compare(a.Position, b.Position)
			}
			if a.Position > 0 {
				return -1
			}
			if b.Position > 0 {
				return 1
			}
		}
		return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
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

// VisibleSessions is how many conversations a branch shows before the rest
// wait for an explicit expand, and how many of the newest conversations keep
// their folders open on the first frame. Opening everything pushes the
// folders below them off the screen.
const VisibleSessions = 5

// DefaultOpen is the set of branch keys that start expanded: the ancestors
// of the newest VisibleSessions sessions. Every other branch stays collapsed
// until the user opens it. A branch the user has already opened or closed is
// the view's concern; this only supplies the default.
func DefaultOpen(roots []*Node) map[string]bool {
	type placed struct {
		updated   time.Time
		ancestors []string
	}
	var all []placed
	var walk func(n *Node, ancestors []string)
	walk = func(n *Node, ancestors []string) {
		if n == nil {
			return
		}
		if n.Session != nil {
			all = append(all, placed{updated: n.Session.Updated, ancestors: ancestors})
			return
		}
		next := append(append([]string{}, ancestors...), n.Key)
		for _, child := range n.Children {
			walk(child, next)
		}
	}
	for _, root := range roots {
		walk(root, nil)
	}
	slices.SortStableFunc(all, func(a, b placed) int {
		return cmp.Compare(b.updated.UnixNano(), a.updated.UnixNano())
	})
	if len(all) > VisibleSessions {
		all = all[:VisibleSessions]
	}
	open := map[string]bool{}
	for _, item := range all {
		for _, key := range item.ancestors {
			open[key] = true
		}
	}
	return open
}

// ShownChildren splits an open branch into the sessions to list, the child
// directories, and how many sessions were held back. Directories are always
// returned, so the folders under a long session list stay on screen. The
// caller lists sessions, then the explicit expand row, then the directories.
// showAll releases the session cap.
func ShownChildren(n *Node, showAll bool) (sessions, dirs []*Node, hidden int) {
	if n == nil {
		return nil, nil, 0
	}
	for _, child := range n.Children {
		if child.Session == nil && child.Task == nil {
			dirs = append(dirs, child)
			continue
		}
		if !showAll && len(sessions) >= VisibleSessions {
			hidden++
			continue
		}
		sessions = append(sessions, child)
	}
	return sessions, dirs, hidden
}
