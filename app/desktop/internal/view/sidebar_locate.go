package view

import (
	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/AllenXu93/oneAgent/store"
)

// locateSessionWorkspace shows a conversation in the workspace tree without
// opening it: it chooses that arrangement, opens every branch on the way to
// the row, releases the branch's folded rows, and marks the row it found.
// The filters are shared by both arrangements, so a search or filter that
// hides the row leaves them alone and says why nothing moved.
func (a *App) locateSessionWorkspace(s model.Session) {
	a.expandSidebar()
	a.sidebarHint = ""
	a.switchSidebarMode(int(tree.ByWorkspace))
	_, rawRoots := a.sidebarTree()
	roots, _ := a.finalTreeRoots(rawRoots)
	path := treeSessionPath(roots, s.Key)
	if len(path) == 0 {
		a.locateKey, a.locateReveal = "", ""
		if a.hiddenInSidebar(&s) {
			a.sidebarHint = "请在「设置 → 工作空间」开启「显示子 Agent」后再定位"
		} else {
			a.sidebarHint = "该会话被当前搜索或筛选隐藏，清除筛选后可定位"
		}
		a.invalidate()
		return
	}
	a.revealTreePath(path)
	a.locateKey, a.locateReveal = s.Key, s.Key
	a.invalidate()
}

// finalTreeRoots returns the tree treeView renders, including the review
// grouping that replaces the first visible member of a related group with its
// task branch. Locating walks this same final tree so its path and keys match
// the rows on screen.
func (a *App) finalTreeRoots(roots []*tree.Node) ([]*tree.Node, map[store.Ref]*reviewGroup) {
	if a.mode != int(tree.ByActivity) && a.mode != int(tree.ByWorkspace) {
		return roots, nil
	}
	groups, membership := a.reviewGroups()
	return groupReviewRows(roots, groups, membership), groups
}

// treeSessionPath is the chain of rows from a root to the session's row, or
// nil when the filtered tree does not hold it.
func treeSessionPath(roots []*tree.Node, key string) []*tree.Node {
	var walk func(n *tree.Node, path []*tree.Node) []*tree.Node
	walk = func(n *tree.Node, path []*tree.Node) []*tree.Node {
		path = append(path, n)
		if n.Session != nil && n.Session.Key == key {
			return path
		}
		for _, child := range n.Children {
			if found := walk(child, path); found != nil {
				return found
			}
		}
		return nil
	}
	for _, root := range roots {
		if found := walk(root, nil); found != nil {
			return found
		}
	}
	return nil
}

// revealTreePath opens the ancestors on a path and releases a folded session
// list only where the row it leads to sits past the first few, so locating
// one conversation does not unfold every branch around it.
func (a *App) revealTreePath(path []*tree.Node) {
	for i := 0; i+1 < len(path); i++ {
		parent, child := path[i], path[i+1]
		if parent.Branch() {
			if a.expanded == nil {
				a.expanded = map[string]bool{}
			}
			a.expanded[parent.Key] = true
		}
		if child.Session == nil && child.Task == nil {
			// Directories are always shown below the row above them.
			continue
		}
		position := 0
		for _, sibling := range parent.Children {
			if sibling.Session == nil && sibling.Task == nil {
				continue
			}
			if sibling == child {
				break
			}
			position++
		}
		if position >= tree.VisibleSessions {
			if a.showAll == nil {
				a.showAll = map[string]bool{}
			}
			a.showAll[parent.Key] = true
		}
	}
}
