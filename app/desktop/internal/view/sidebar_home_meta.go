package view

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/store"
)

// homeRowMeta is the active list's second line: where the conversation lives,
// and the hover text with the facts the short line leaves out.
type homeRowMeta struct {
	label string
	tip   string
}

// homeWorkspace is the workspace the second line names, with the directories
// it was registered under. dirs stays empty when the row only carries a name,
// so no relative path is invented for a location this window cannot check.
type homeWorkspace struct {
	name string
	dirs []string
	path string
}

// homeWorkspaceDir is one registered directory, longest first so a workspace
// inside another one claims the session under it.
type homeWorkspaceDir struct {
	path      string
	workspace source.Workspace
}

// homeWorkspaceIndex resolves rows against the local registry and the server
// groups once, rather than rescanning both for every row.
type homeWorkspaceIndex struct {
	localByID    map[string]source.Workspace
	localByName  map[string]source.Workspace
	groupsByID   map[string]store.WorkspaceGroup
	groupsByName map[string]store.WorkspaceGroup
	memberByRef  map[[2]string]homeWorkspaceMember
	nameCounts   map[string]int
	localDirs    []homeWorkspaceDir
}

type homeWorkspaceMember struct {
	group  store.WorkspaceGroup
	member store.WorkspaceRef
}

func newHomeWorkspaceIndex(local []source.Workspace, groups []store.WorkspaceGroup) *homeWorkspaceIndex {
	idx := &homeWorkspaceIndex{
		localByID:    map[string]source.Workspace{},
		localByName:  map[string]source.Workspace{},
		groupsByID:   map[string]store.WorkspaceGroup{},
		groupsByName: map[string]store.WorkspaceGroup{},
		memberByRef:  map[[2]string]homeWorkspaceMember{},
		nameCounts:   map[string]int{},
	}
	for _, workspace := range local {
		if workspace.ID != "" {
			idx.localByID[workspace.ID] = workspace
		}
		if workspace.Name != "" {
			idx.localByName[workspace.Name] = workspace
		}
		for _, dir := range workspace.Directories() {
			if dir != "" {
				idx.localDirs = append(idx.localDirs, homeWorkspaceDir{path: dir, workspace: workspace})
			}
		}
	}
	slices.SortStableFunc(idx.localDirs, func(a, b homeWorkspaceDir) int {
		return len(b.path) - len(a.path)
	})
	for _, group := range groups {
		if group.ID != "" {
			idx.groupsByID[group.ID] = group
		}
		if group.Name != "" {
			idx.groupsByName[group.Name] = group
		}
		for _, member := range group.Members {
			idx.memberByRef[[2]string{member.Machine, member.Key}] = homeWorkspaceMember{group: group, member: member}
		}
	}
	// A local workspace merged into a server group takes that group's name;
	// counting both would qualify a name that is not actually repeated.
	for _, group := range groups {
		if group.Name != "" {
			idx.nameCounts[group.Name]++
		}
	}
	for _, workspace := range local {
		if workspace.Name == "" {
			continue
		}
		if group, ok := idx.groupsByID[workspace.GroupID]; ok && group.Name == workspace.Name {
			continue
		}
		idx.nameCounts[workspace.Name]++
	}
	return idx
}

// homeRowMetas labels every row in one pass. Directory names that repeat get
// just enough parent path to tell them apart; the workspace names that repeat
// get a short qualifier from their own directory or machine.
func (a *App) homeRowMetas(rows []model.Session) map[string]homeRowMeta {
	idx := newHomeWorkspaceIndex(a.workspaces, a.workspaceGroups)
	out := make(map[string]homeRowMeta, len(rows))
	unregistered := make([]string, 0, len(rows))
	type rowWorkspace struct {
		workspace homeWorkspace
		found     bool
	}
	resolved := make([]rowWorkspace, len(rows))
	for i := range rows {
		workspace, found := idx.resolve(rows[i])
		resolved[i] = rowWorkspace{workspace: workspace, found: found}
		if !found && !rows[i].IsWorktree {
			unregistered = append(unregistered, rows[i].CWD)
		}
	}
	dirLabels := uniqueDirLabels(unregistered)
	for i := range rows {
		s := rows[i]
		resolved := resolved[i]
		label := "未记录目录"
		tip := s.CWD
		if tip == "" {
			tip = "未记录工作目录"
		}
		if s.IsWorktree {
			label = "未归组"
			if resolved.found {
				label = resolved.workspace.name
			}
			tip = label + " · 独立工作树"
		} else if resolved.found {
			label = resolved.workspace.name
			if relative, dir := workspaceRelative(resolved.workspace.dirs, s.CWD); relative != "" {
				label += " / " + relative
				tip += "\n工作空间 · " + resolved.workspace.name
				if dir != "" {
					tip += "\n" + dir
				}
			} else if resolved.workspace.name != "" {
				tip += "\n工作空间 · " + resolved.workspace.name
				if resolved.workspace.path != "" {
					tip += "\n" + resolved.workspace.path
				}
			}
		} else if name := dirLabels[s.CWD]; name != "" {
			label = name
		}
		if s.Remote && s.Machine != "" {
			label += " · " + s.Machine
		}
		if s.Machine != "" {
			tip += "\n机器 · " + s.Machine
		}
		if label == "" {
			label = "未记录目录"
		}
		out[s.Key] = homeRowMeta{label: label, tip: tip}
	}
	return out
}

func (idx *homeWorkspaceIndex) resolve(s model.Session) (homeWorkspace, bool) {
	if s.WorkspaceOverride == "none" {
		return homeWorkspace{}, false
	}
	if override := strings.TrimSpace(s.WorkspaceOverride); override != "" {
		if workspace, ok := idx.localByID[override]; ok {
			return idx.localWorkspace(workspace), true
		}
		if workspace, ok := idx.localByName[override]; ok {
			return idx.localWorkspace(workspace), true
		}
		if member, ok := idx.memberByRef[[2]string{s.Machine, override}]; ok {
			return idx.groupWorkspace(member.group, member.member), true
		}
		if member, ok := idx.memberByAnyMachine(override); ok {
			return idx.groupWorkspace(member.group, member.member), true
		}
		// An override whose workspace disappeared is not a workspace this
		// row can name truthfully, and its path says nothing about the CWD.
		return homeWorkspace{}, false
	}
	if s.Remote {
		if group, ok := idx.groupsByID[s.WorkspaceGroupID]; ok {
			member, _ := idx.memberInGroup(group, s)
			return idx.groupWorkspace(group, member), true
		}
		if member, ok := idx.memberByRef[[2]string{s.Machine, s.WorkspaceID}]; ok {
			return idx.groupWorkspace(member.group, member.member), true
		}
		if name := homeFirstText(s.WorkspaceGroup, s.Workspace); name != "" {
			return homeWorkspace{name: name}, true
		}
		return homeWorkspace{}, false
	}
	if group, ok := idx.groupsByID[s.WorkspaceGroupID]; ok {
		if workspace, found := idx.localByID[s.WorkspaceID]; found {
			return homeWorkspace{
				name: idx.groupName(group),
				dirs: workspace.Directories(),
				path: workspace.Path,
			}, true
		}
		member, _ := idx.memberInGroup(group, s)
		return idx.groupWorkspace(group, member), true
	}
	if workspace, ok := idx.localByID[s.WorkspaceID]; ok {
		return idx.localWorkspace(workspace), true
	}
	if workspace, ok := idx.localByName[s.Workspace]; ok {
		return idx.localWorkspace(workspace), true
	}
	if name := homeFirstText(s.WorkspaceGroup, s.Workspace); name != "" {
		if group, ok := idx.groupsByName[name]; ok {
			member, _ := idx.memberInGroup(group, s)
			return idx.groupWorkspace(group, member), true
		}
		return homeWorkspace{name: name}, true
	}
	if workspace, ok := idx.localUnder(s.CWD); ok {
		return idx.localWorkspace(workspace), true
	}
	return homeWorkspace{}, false
}

func (idx *homeWorkspaceIndex) localUnder(cwd string) (source.Workspace, bool) {
	if cwd == "" {
		return source.Workspace{}, false
	}
	for _, dir := range idx.localDirs {
		if store.UnderDir(cwd, dir.path) {
			return dir.workspace, true
		}
	}
	return source.Workspace{}, false
}

func (idx *homeWorkspaceIndex) localWorkspace(workspace source.Workspace) homeWorkspace {
	if group, ok := idx.groupsByID[workspace.GroupID]; ok {
		return homeWorkspace{
			name: idx.groupName(group),
			dirs: workspace.Directories(),
			path: workspace.Path,
		}
	}
	return homeWorkspace{
		name: idx.qualify(workspace.Name, workspace.Path, ""),
		dirs: workspace.Directories(),
		path: workspace.Path,
	}
}

func (idx *homeWorkspaceIndex) groupWorkspace(group store.WorkspaceGroup, member store.WorkspaceRef) homeWorkspace {
	paths := member.AllPaths()
	path := member.Path
	if path == "" && len(paths) > 0 {
		path = paths[0]
	}
	return homeWorkspace{name: idx.groupName(group), dirs: paths, path: path}
}

func (idx *homeWorkspaceIndex) memberInGroup(group store.WorkspaceGroup, s model.Session) (store.WorkspaceRef, bool) {
	if s.Machine != "" {
		for _, member := range group.Members {
			if member.Machine != s.Machine {
				continue
			}
			if s.WorkspaceID == "" || member.Key == s.WorkspaceID {
				return member, true
			}
		}
	}
	for _, member := range group.Members {
		if s.WorkspaceID != "" && member.Key == s.WorkspaceID {
			return member, true
		}
		if s.Workspace != "" && member.Name == s.Workspace {
			return member, true
		}
	}
	if len(group.Members) > 0 {
		return group.Members[0], true
	}
	return store.WorkspaceRef{}, false
}

func (idx *homeWorkspaceIndex) memberByAnyMachine(key string) (homeWorkspaceMember, bool) {
	if key == "" {
		return homeWorkspaceMember{}, false
	}
	for _, member := range idx.memberByRef {
		if member.member.Key == key {
			return member, true
		}
	}
	return homeWorkspaceMember{}, false
}

func (idx *homeWorkspaceIndex) groupName(group store.WorkspaceGroup) string {
	if idx.nameCounts[group.Name] <= 1 || group.Name == "" {
		return group.Name
	}
	var qualifier string
	if len(group.Members) > 0 {
		member := group.Members[0]
		qualifier = pathQualifier(member.Path, group.Name)
		if qualifier == "" {
			qualifier = member.Machine
		}
	}
	if qualifier == "" {
		qualifier = repoName(group.Repo)
	}
	return qualifyName(group.Name, qualifier)
}

func (idx *homeWorkspaceIndex) qualify(name, path, machine string) string {
	if idx.nameCounts[name] <= 1 || name == "" {
		return name
	}
	qualifier := pathQualifier(path, name)
	if qualifier == "" {
		qualifier = machine
	}
	return qualifyName(name, qualifier)
}

func qualifyName(name, qualifier string) string {
	if qualifier == "" || qualifier == name {
		return name
	}
	return name + "（" + qualifier + "）"
}

func pathQualifier(path, name string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	base := filepath.Base(filepath.Clean(path))
	if base != name && base != "." && base != string(filepath.Separator) {
		return base
	}
	parent := filepath.Base(filepath.Dir(filepath.Clean(path)))
	if parent != "." && parent != string(filepath.Separator) && parent != base {
		return parent
	}
	return ""
}

func repoName(repo string) string {
	repo = strings.TrimSuffix(strings.TrimSpace(repo), ".git")
	if repo == "" {
		return ""
	}
	return filepath.Base(repo)
}

// workspaceRelative names the part of a session's directory below the
// workspace's registered directory. A row manually assigned to a workspace
// somewhere else has no such part, and none is made up for it.
func workspaceRelative(dirs []string, cwd string) (relative, under string) {
	if cwd == "" || len(dirs) == 0 {
		return "", ""
	}
	best := ""
	for _, dir := range dirs {
		if dir == "" || !store.UnderDir(cwd, dir) {
			continue
		}
		if len(dir) > len(best) {
			best = dir
		}
	}
	if best == "" {
		return "", ""
	}
	relative, err := filepath.Rel(best, cwd)
	if err != nil || relative == "." || relative == ".." ||
		strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", ""
	}
	return filepath.ToSlash(relative), best
}

// uniqueDirLabels names each directory by its basename, and by as many parent
// segments as it takes to be unique in this list. The full path stays in the
// row's tooltip.
func uniqueDirLabels(paths []string) map[string]string {
	unique := make([]string, 0, len(paths))
	seen := map[string]bool{}
	for _, path := range paths {
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		unique = append(unique, path)
	}
	counts := map[string]int{}
	for _, path := range unique {
		parts := dirParts(path)
		for depth := 1; depth <= len(parts); depth++ {
			counts[strings.Join(parts[len(parts)-depth:], "/")]++
		}
	}
	labels := make(map[string]string, len(unique))
	for _, path := range unique {
		parts := dirParts(path)
		label := ""
		for depth := 1; depth <= len(parts); depth++ {
			name := strings.Join(parts[len(parts)-depth:], "/")
			if counts[name] == 1 || depth == len(parts) {
				label = name
				break
			}
		}
		if label == "" {
			label = filepath.Base(filepath.Clean(path))
		}
		labels[path] = label
	}
	return labels
}

func dirParts(path string) []string {
	clean := filepath.Clean(path)
	volume := filepath.VolumeName(clean)
	rest := strings.TrimPrefix(clean, volume)
	rest = strings.Trim(rest, string(filepath.Separator))
	if rest == "" {
		if volume != "" {
			return []string{volume}
		}
		return []string{clean}
	}
	parts := strings.Split(rest, string(filepath.Separator))
	if volume != "" {
		parts = append([]string{volume}, parts...)
	}
	return parts
}

func homeFirstText(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
