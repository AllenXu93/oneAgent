package view

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// Kinds of inline edit.
const (
	editSessionTitle    = "session-title"
	editWorkspaceNew    = "workspace-create"
	editWorkspaceRename = "workspace-rename"
)

// inlineEdit is the small form above the sidebar tree. A context menu starts
// one; the form carries the name being changed and the workspace's old name.
type inlineEdit struct {
	kind    string
	key     string
	path    string
	oldName string
	label   string
	value   string
	err     string
}

func (a *App) beginSessionRename(s *model.Session) {
	a.uiErr = ""
	a.edit = &inlineEdit{
		kind:  editSessionTitle,
		key:   s.Key,
		label: "重命名对话",
		value: s.Title,
	}
}

// pickWorkspaceDir opens the system directory panel, then the name form.
// The dialog blocks, so it runs off the window thread.
func (a *App) pickWorkspaceDir() {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:    a.win,
			Title:     "选择工作空间目录",
			Directory: true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		a.onMain(func() {
			a.mode = int(tree.ByWorkspace)
			a.beginWorkspaceCreate(paths[0])
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

func (a *App) beginWorkspaceCreate(path string) {
	a.uiErr = ""
	a.edit = &inlineEdit{
		kind:  editWorkspaceNew,
		path:  path,
		label: "把 " + shortPath(path) + " 设为 workspace",
		value: filepath.Base(path),
	}
}

func (a *App) beginWorkspaceRename(name string) {
	a.uiErr = ""
	a.edit = &inlineEdit{
		kind:    editWorkspaceRename,
		oldName: name,
		label:   "重命名 workspace",
		value:   name,
	}
}

func (a *App) editForm(c *ui.Context) {
	t := c.Theme()
	e := a.edit
	ui.Column(c).Padding(0, 10, 6, 10).Gap(5).Children(func() {
		ui.Text(c, e.label).FontSize(10).TextColor(t.TextMuted).SingleLine().Tooltip(e.label)
		input := ui.TextInput(c, &e.value).FillWidth().AutoFocus()
		// The same keys the directory editor answers: Enter commits, Esc
		// cancels, so a rename never needs the mouse.
		input.OnTextKey(func(k ui.TextKey) bool {
			switch k.Key {
			case ui.KeyEnter:
				a.commitEdit()
				return true
			case ui.KeyEscape:
				a.edit = nil
				return true
			}
			return false
		})
		if e.err != "" {
			ui.Text(c, e.err).FontSize(10).TextColor(t.Danger).SingleLine().Tooltip(e.err)
		}
		ui.Row(c).Gap(6).Justify(ui.End).Children(func() {
			if ui.Text(c, "取消").FontSize(10).TextColor(t.TextMuted).
				Padding(3, 8).Radius(5).Clicked() {
				a.edit = nil
			}
			if ui.PrimaryButton(c, "确定").Clicked() {
				a.commitEdit()
			}
		})
	})
}

func (a *App) commitEdit() {
	e := a.edit
	if e == nil {
		return
	}
	name := strings.TrimSpace(e.value)
	if name == "" {
		e.err = "名称不能为空"
		return
	}
	e.err = ""
	switch e.kind {
	case editSessionTitle:
		a.runEdit(e, func(ctx context.Context) error {
			return a.src.Rename(ctx, e.key, name)
		}, false)
	case editWorkspaceNew:
		a.runEdit(e, func(ctx context.Context) error {
			return a.src.CreateWorkspace(ctx, name, e.path)
		}, true)
	case editWorkspaceRename:
		a.runEdit(e, func(ctx context.Context) error {
			return a.src.RenameWorkspace(ctx, e.oldName, name)
		}, true)
	}
}

// runEdit applies one form off the window's thread. The form closes only when
// the change landed; an error stays in it so the name can be fixed.
func (a *App) runEdit(e *inlineEdit, run func(context.Context) error, workspaces bool) {
	go func() {
		err := run(context.Background())
		a.onMain(func() {
			if a.edit != e {
				return
			}
			if err != nil {
				e.err = err.Error()
			} else {
				a.edit = nil
				a.reloadList()
				if workspaces {
					a.reloadWorkspaces()
				}
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

func (a *App) setPinned(key string, pinned bool) {
	a.uiErr = ""
	go func() {
		err := a.src.SetPinned(context.Background(), key, pinned)
		a.onMain(func() {
			if err != nil {
				a.uiErr = "置顶失败: " + err.Error()
			} else {
				a.reloadList()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// setFollowed keeps a session in the 关注 view, or lets it age out again.
func (a *App) setFollowed(key string, followed bool) {
	a.uiErr = ""
	go func() {
		err := a.src.SetFollowed(context.Background(), key, followed)
		a.onMain(func() {
			if err != nil {
				a.uiErr = "关注失败: " + err.Error()
			} else {
				a.reloadList()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

func (a *App) setArchived(key string, archived bool) {
	a.uiErr = ""
	go func() {
		err := a.src.SetArchived(context.Background(), key, archived)
		a.onMain(func() {
			if err != nil {
				a.uiErr = "归档失败: " + err.Error()
			} else {
				a.reloadList()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// archiveSessions puts away every session of a directory in one go, through
// the same per-session call the row menu uses. Putting many away at once
// asks first: the rows leave the list together, and a mis-aimed click should
// not empty a directory.
func (a *App) archiveSessions(keys []string) {
	if len(keys) == 0 {
		return
	}
	if a.win != nil {
		choice, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent:  a.win,
			Title:   fmt.Sprintf("归档这 %d 个会话？", len(keys)),
			Message: "归档的会话从列表收起；侧栏底部的「已归档」可以随时找回。",
			Buttons: []string{"归档", "取消"}, DefaultButton: 0, CancelButton: 1,
		})
		if err != nil || choice.Button != 0 {
			return
		}
	}
	a.uiErr = ""
	a.watching.Add(1)
	go func() {
		defer a.watching.Done()
		failed, firstErr := 0, error(nil)
		for _, key := range keys {
			if err := a.src.SetArchived(context.Background(), key, true); err != nil {
				failed++
				if firstErr == nil {
					firstErr = err
				}
			}
		}
		a.onMain(func() {
			if failed > 0 {
				a.uiErr = fmt.Sprintf("归档失败 %d 个: %v", failed, firstErr)
			}
			a.reloadList()
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

func (a *App) removeWorkspace(name string) {
	a.uiErr = ""
	go func() {
		err := a.src.RemoveWorkspace(context.Background(), name)
		a.onMain(func() {
			if err != nil {
				a.uiErr = "取消 workspace 失败: " + err.Error()
			} else {
				a.reloadList()
				a.reloadWorkspaces()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// reloadList rereads the rows after a rename or a workspace change. It does
// not collect the CLI files again; only the rows' metadata changed.
func (a *App) reloadList() {
	go func() {
		ctx := context.Background()
		sessions, err := a.src.List(ctx)
		a.onMain(func() {
			if err != nil {
				a.uiErr = "刷新列表失败: " + err.Error()
			} else {
				a.setSessions(sessions)
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// setWorkspaces replaces the registry the sidebar groups by.
func (a *App) setWorkspaces(list []source.Workspace) {
	a.workspaces = list
	a.workspacesRev++
}

func (a *App) setWorkspaceGroups(groups []source.WorkspaceGroup) {
	a.workspaceGroups = groups
	a.workspacesRev++
}

func (a *App) reloadWorkspaces() {
	go func() {
		list, err := a.src.Workspaces(context.Background())
		groups, groupsErr := a.src.WorkspaceGroups(context.Background())
		a.onMain(func() {
			if err == nil {
				a.setWorkspaces(list)
			}
			if groupsErr == nil {
				a.setWorkspaceGroups(groups)
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// workspaceAt names the workspace registered exactly at path, if any. The
// directory tree shows that name instead of the bare directory.
func (a *App) workspaceAt(path string) string {
	if path == "" {
		return ""
	}
	clean := filepath.Clean(path)
	for _, w := range a.workspaces {
		for _, directory := range w.Directories() {
			if directory != "" && filepath.Clean(directory) == clean {
				return w.Name
			}
		}
	}
	return ""
}

func (a *App) treeWorkspaces() []tree.Workspace {
	out := make([]tree.Workspace, 0, len(a.workspaces))
	for _, w := range a.workspaces {
		out = append(out, tree.Workspace{
			ID: w.ID, Name: w.Name, Path: w.Path, Paths: w.Paths, GroupID: w.GroupID,
			SourceProject: w.SourceProject, Pinned: w.Pinned, Position: w.Position,
		})
	}
	return out
}

func (a *App) workspacePinned(name string) bool {
	for _, w := range a.workspaces {
		if w.Name == name {
			return w.Pinned
		}
	}
	return false
}

func (a *App) setWorkspacePinned(name string, pinned bool) {
	org, ok := a.src.(source.WorkspaceOrganizer)
	if !ok {
		return
	}
	go func() {
		err := org.SetWorkspacePinned(context.Background(), name, pinned)
		a.onMain(func() {
			if err == nil {
				a.reloadWorkspaces()
				if a.settings != nil {
					a.reloadSettings()
				}
			} else if a.settings != nil {
				a.settings.wsErr = "更新置顶状态失败: " + err.Error()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

func (a *App) moveWorkspace(name string, delta int) {
	org, ok := a.src.(source.WorkspaceOrganizer)
	if !ok {
		return
	}
	go func() {
		err := org.MoveWorkspace(context.Background(), name, delta)
		a.onMain(func() {
			if err == nil {
				a.reloadWorkspaces()
				if a.settings != nil {
					a.reloadSettings()
				}
			} else if a.settings != nil {
				a.settings.wsErr = "调整工作空间顺序失败: " + err.Error()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

func (a *App) convertProjectToWorkspace(n *tree.Node) {
	if n == nil || !n.Project || n.ProjectID == "" {
		return
	}
	org, ok := a.src.(source.WorkspaceOrganizer)
	if !ok {
		return
	}
	engineName, projectID, name, fallbackPath := n.ProjectEngine, n.ProjectID, n.Name, n.ProjectPath
	go func() {
		_, err := org.ConvertProjectToWorkspace(context.Background(), engineName, projectID, name, fallbackPath)
		a.onMain(func() {
			if err == nil {
				a.reloadWorkspaces()
				a.reloadList()
				if a.settings != nil {
					a.reloadSettings()
				}
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

func (a *App) setSessionWorkspaceOverride(key, workspaceID string) {
	org, ok := a.src.(source.WorkspaceOrganizer)
	if !ok {
		return
	}
	go func() {
		err := org.SetSessionWorkspaceOverride(context.Background(), key, workspaceID)
		a.onMain(func() {
			if err == nil {
				a.reloadList()
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

func (a *App) archivedCount() int {
	n := 0
	for _, s := range a.sessions {
		if s.Archived {
			n++
		}
	}
	return n
}

// nodeRemote reports whether every session under a directory lives on another
// machine. Registering such a directory as a workspace would name a path this
// machine cannot open.
// nodeMachine names the remote machine a directory row belongs to, or the
// machine of a remote session row. Empty for a local or mixed row.
func nodeMachine(n *tree.Node) string {
	if n.Session != nil {
		if n.Session.Remote {
			return n.Session.Machine
		}
		return ""
	}
	return n.Machine
}

func nodeRemote(n *tree.Node) bool {
	if n.Session != nil {
		return n.Session.Remote
	}
	if len(n.Children) == 0 {
		return false
	}
	for _, child := range n.Children {
		if !nodeRemote(child) {
			return false
		}
	}
	return true
}

func sessionCopyID(s model.Session) string {
	if s.NativeID != "" {
		return s.NativeID
	}
	return s.ManagedID
}

func copyText(text string) {
	if text == "" {
		return
	}
	mygo.Clipboard.WriteText(text)
}

// copiedFlash is how long a copy control shows its confirmation before it
// returns to the plain copy affordance.
const copiedFlash = 1200 * time.Millisecond

// flashCopied marks text as just copied, so the control that copied it can
// show the check, and schedules the repaint that returns the control to
// normal. isCopied is time-based, so a frame after the flash always draws the
// plain control even before the cleanup lands.
func (a *App) flashCopied(text string) {
	if a.copied == nil {
		a.copied = map[string]time.Time{}
	}
	a.copied[text] = time.Now()
	time.AfterFunc(copiedFlash+150*time.Millisecond, func() {
		a.onMain(func() {
			delete(a.copied, text)
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	})
}

func (a *App) isCopied(text string) bool {
	at, ok := a.copied[text]
	return ok && time.Since(at) < copiedFlash
}

// revealPath opens a directory in the system's file manager: Finder on macOS,
// xdg-open elsewhere.
func revealPath(path string) {
	if path == "" {
		return
	}
	cmd := exec.Command("open", path)
	if runtime.GOOS != "darwin" {
		cmd = exec.Command("xdg-open", path)
	}
	if err := cmd.Start(); err != nil {
		return
	}
	// The file manager may stay open for a while; wait so the child is reaped
	// instead of remaining a zombie in the app.
	go func() { _ = cmd.Wait() }()
}
