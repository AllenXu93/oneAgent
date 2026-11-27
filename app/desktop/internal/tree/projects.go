package tree

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
)

// ActionPath is the directory a group explicitly offers for a new chat or
// file-manager action. It never changes an existing session's execution CWD.
func (n *Node) ActionPath() string {
	if n.Project {
		return n.ProjectPath
	}
	return n.Path
}

// projectNodes groups only roots carrying an explicit native project ID.
// Worktrees can execute elsewhere; neither their CWD nor a matching display
// name is evidence that they belong to a different (or the same) project.
func projectNodes(sessions []model.Session, preferWorkspace bool, mappedProjects map[string]bool) ([]*Node, []model.Session) {
	byID := map[nativeIdentity]*Node{}
	var roots []*Node
	var unassigned []model.Session
	for i := range sessions {
		s := &sessions[i]
		mapped := s.ProjectID != "" && (mappedProjects[s.Engine+":"+s.ProjectID] || mappedProjects[s.ProjectID])
		if s.ProjectID == "" || s.WorkspaceOverride == "none" || mapped || (preferWorkspace && sessionWorkspaceKey(*s) != "") {
			unassigned = append(unassigned, *s)
			continue
		}
		id := nativeIdentity{s.Machine, s.Engine, s.ProjectID}
		n := byID[id]
		if n == nil {
			n = &Node{
				Key:           fmt.Sprintf("project:%q:%q:%q", id.machine, id.engine, id.id),
				Name:          projectName(*s),
				Project:       true,
				ProjectID:     s.ProjectID,
				ProjectEngine: s.Engine,
				ProjectPath:   s.ProjectPath,
			}
			byID[id] = n
			roots = append(roots, n)
		}
		n.Children = append(n.Children, &Node{
			Key: "session:" + s.Key, Name: s.Title, Path: s.CWD,
			Session: s, Count: 1, Depth: 1,
		})
	}
	for _, n := range roots {
		sortSessionNodes(n.Children)
		n.Count = len(n.Children)
		n.Machine = commonMachine(n.Children)
	}
	sortNodes(roots)
	return roots, unassigned
}

func projectName(s model.Session) string {
	if name := strings.TrimSpace(s.ProjectName); name != "" {
		return name
	}
	if path := strings.TrimSpace(s.ProjectPath); path != "" {
		return filepath.Base(filepath.Clean(path))
	}
	return s.ProjectID
}
