package view

import (
	"context"
	"fmt"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/egoist/mygo/ui"
)

// sidebarActivitySource wraps fakeSource with the workspace-organizer half of
// the daemon API so right-click 「移入工作空间 / 移出工作空间 / 恢复自动归属」
// can be exercised end to end without a real daemon.
type sidebarActivitySource struct {
	*fakeSource
	orgMu     sync.Mutex
	overrides []sidebarOverrideCall
}

type sidebarOverrideCall struct {
	key, workspaceID string
}

func (s *sidebarActivitySource) SetSessionWorkspaceOverride(_ context.Context, key, workspaceID string) error {
	s.orgMu.Lock()
	s.overrides = append(s.overrides, sidebarOverrideCall{key: key, workspaceID: workspaceID})
	s.orgMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.rows {
		if s.rows[i].Key != key {
			continue
		}
		s.rows[i].WorkspaceOverride = workspaceID
		switch workspaceID {
		case "":
			s.rows[i].Workspace, s.rows[i].WorkspaceID = "", ""
		case "none":
			s.rows[i].Workspace, s.rows[i].WorkspaceID = "", ""
		default:
			for _, w := range s.workspaces {
				if w.ID == workspaceID {
					s.rows[i].Workspace, s.rows[i].WorkspaceID = w.Name, w.ID
				}
			}
		}
	}
	return nil
}

func (s *sidebarActivitySource) SetWorkspacePinned(context.Context, string, bool) error {
	return nil
}

func (s *sidebarActivitySource) MoveWorkspace(context.Context, string, int) error {
	return nil
}

func (s *sidebarActivitySource) ConvertProjectToWorkspace(context.Context, string, string, string, string) (source.Workspace, error) {
	return source.Workspace{}, nil
}

func (s *sidebarActivitySource) lastOverride() (sidebarOverrideCall, bool) {
	s.orgMu.Lock()
	defer s.orgMu.Unlock()
	if len(s.overrides) == 0 {
		return sidebarOverrideCall{}, false
	}
	return s.overrides[len(s.overrides)-1], true
}

type sidebarActivityFixture struct {
	app   *App
	src   *sidebarActivitySource
	root  string
	wsDir string
	sub   string
	wt    string
	notes string
	other string
}

// newSidebarActivityFixture builds local directories on disk (including a
// repository and a linked worktree) so same-directory actions that stat local
// paths behave the same in tests as on a real machine.
func newSidebarActivityFixture(t *testing.T) *sidebarActivityFixture {
	t.Helper()
	root := t.TempDir()
	wsDir := filepath.Join(root, "oneAgent")
	sub := filepath.Join(wsDir, "app", "desktop")
	wt := filepath.Join(root, "worktrees", "feature-x")
	notes := filepath.Join(root, "scratch", "notes")
	notes2 := filepath.Join(root, "elsewhere", "notes")
	other := filepath.Join(root, "other")
	for _, dir := range []string{sub, wt, notes, notes2, other, filepath.Join(wsDir, ".git")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// A linked worktree has a .git file rather than a directory.
	if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+filepath.Join(wsDir, ".git", "worktrees", "feature-x")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fs := newFakeSource(t)
	now := time.Now().Truncate(time.Second)
	fs.rows = []model.Session{
		{
			Key: "s:sub", Engine: "claude", Title: "Active subdir chat",
			CWD: sub, Workspace: "oneAgent", WorkspaceID: "ws-one", Machine: "macbook",
			Status: "completed", Model: "claude-opus-5.5", Effort: "high",
			Updated: now,
		},
		{
			Key: "s:root", Engine: "codex", Title: "Running root chat",
			CWD: wsDir, Workspace: "oneAgent", WorkspaceID: "ws-one", Machine: "macbook",
			Status: "in_progress", Active: true, Model: "gpt-5.6-sol", Effort: "medium",
			Updated: now.Add(-time.Minute),
		},
		{
			Key: "s:wt", Engine: "claude", Title: "Worktree chat",
			CWD: wt, Machine: "macbook", Status: "completed",
			Model: "claude-sonnet-5", Effort: "low",
			Updated: now.Add(-90 * time.Second),
		},
		{
			Key: "s:notes", Engine: "claude", Title: "Unassigned notes chat",
			CWD: notes, Machine: "macbook", Status: "completed",
			Updated: now.Add(-2 * time.Minute),
		},
		{
			Key: "s:notes2", Engine: "claude", Title: "Other notes chat",
			CWD: notes2, Machine: "macbook", Status: "completed",
			Updated: now.Add(-150 * time.Second),
		},
		{
			Key: "s:override", Engine: "claude", Title: "Manually assigned chat",
			CWD: sub, Workspace: "other", WorkspaceID: "ws-other", WorkspaceOverride: "ws-other",
			Machine: "macbook", Status: "completed", Model: "claude-opus-5.5",
			Updated: now.Add(-3 * time.Minute),
		},
		{
			Key: "s:remote", Engine: "agy", Title: "Remote docs chat",
			CWD: "/srv/docs", Workspace: "cloud-docs", WorkspaceID: "ws-cloud",
			Machine: "linuxbox", Remote: true, Status: "completed",
			Updated: now.Add(-4 * time.Minute),
		},
		{
			Key: "s:nopath", Engine: "claude", Title: "Missing path chat",
			CWD: "", Machine: "macbook", Status: "completed",
			Updated: now.Add(-5 * time.Minute),
		},
	}
	fs.engineCatalog = []source.EngineInfo{
		{
			ID: "claude", Name: "Claude Code", Installed: true,
			Models: []string{"claude-opus-5.5", "claude-sonnet-5"}, DefaultModel: "claude-opus-5.5",
			Efforts: []string{"low", "medium", "high", "max"},
		},
		{
			ID: "codex", Name: "Codex", Installed: true,
			Models: []string{"gpt-5.6-sol"}, DefaultModel: "gpt-5.6-sol",
			Efforts: []string{"low", "medium", "high"},
		},
	}
	fs.workspaces = []source.Workspace{
		{ID: "ws-one", Name: "oneAgent", Path: wsDir},
		{ID: "ws-other", Name: "other", Path: other},
	}
	_ = fs.SetAgentDefaults("", "claude", source.AgentDefaults{Model: "claude-sonnet-5", Effort: "medium"})

	src := &sidebarActivitySource{fakeSource: fs}
	app := New(src)
	app.watching.Wait()
	return &sidebarActivityFixture{
		app: app, src: src, root: root,
		wsDir: wsDir, sub: sub, wt: wt, notes: notes, other: other,
	}
}

func newSidebarActivityTester(t *testing.T, app *App, width, height int) *ui.Tester {
	t.Helper()
	w := ui.NewTester(app.View, width, height)
	w.SetTitleBar(ui.TitleBar{Height: testTitleBarHeight, Left: testTitleBarLeft})
	w.Frame()
	return w
}

func compactAccess(w *ui.Tester, maxX float32) string {
	var parts []string
	for _, a := range w.AccessAll() {
		if a.Bounds.X > maxX || a.Bounds.W <= 0 || a.Bounds.H <= 0 {
			continue
		}
		parts = append(parts, fmt.Sprintf("%v %q %q %+v", a.Role, a.Name, a.Description, a.Bounds))
	}
	return strings.Join(parts, " | ")
}

func (f *sidebarActivityFixture) session(t *testing.T, key string) model.Session {
	t.Helper()
	s, ok := f.app.session(key)
	if !ok {
		t.Fatalf("fixture session %q missing", key)
	}
	return s
}

// sidebarRightSlot locates a hover-only action on the sidebar row showing
// title by the action's tooltip/description and its vertical alignment with
// that row's title line.
func sidebarRightSlot(t *testing.T, w *ui.Tester, title, tooltipHint string) (ui.Rect, bool) {
	t.Helper()
	label, ok := w.Find(title)
	if !ok {
		return ui.Rect{}, false
	}
	midY := label.Y + label.H/2
	for _, info := range w.AccessAll() {
		if info.Bounds.W < 16 || info.Bounds.W > 26 || info.Bounds.H < 16 || info.Bounds.H > 26 {
			continue
		}
		cy := info.Bounds.Y + info.Bounds.H/2
		if math.Abs(float64(cy-midY)) <= 22 &&
			(strings.Contains(info.Name, tooltipHint) || strings.Contains(info.Description, tooltipHint)) {
			return info.Bounds, true
		}
	}
	return ui.Rect{}, false
}

// TestSidebarDirectNavigationAndCmdShortcuts covers the always-visible
// 会话 / 工作空间 rows at the top left and Cmd+1 / Cmd+2.
func TestSidebarDirectNavigationAndCmdShortcuts(t *testing.T) {
	f := newSidebarActivityFixture(t)
	app := f.app
	w := newSidebarActivityTester(t, app, 1200, 800)

	if _, ok := w.Access("视图"); ok {
		t.Fatal("the old 视图 dropdown is still rendered next to the direct rows")
	}
	activity, actOK := w.Access("会话")
	workspace, wsOK := w.Access("工作空间")
	machine, machOK := w.Access("机器")
	if !actOK || !wsOK || !machOK {
		t.Fatalf("missing top-left navigation: active=%v workspace=%v machine=%v (%v)", actOK, wsOK, machOK, w.Texts())
	}
	if workspace.Bounds.X != activity.Bounds.X || workspace.Bounds.Y < activity.Bounds.Y+activity.Bounds.H || workspace.Bounds.Y >= machine.Bounds.Y {
		t.Fatalf("top-left order = active %+v, workspace %+v, machine %+v; want active above workspace above filters",
			activity.Bounds, workspace.Bounds, machine.Bounds)
	}

	// Only show the add button while hovering the workspace tab.
	if _, ok := w.Access("新建工作空间"); ok {
		t.Fatal("workspace add button visible before hover")
	}
	wsText, _ := w.Find("工作空间")
	w.Move(wsText.X+4, wsText.Y+wsText.H/2)
	w.Frame()
	if _, ok := sidebarRightSlot(t, w, "工作空间", "新建工作空间"); !ok {
		t.Fatal("hovering 工作空间 did not reveal 新建工作空间")
	}

	if err := w.Click("工作空间"); err != nil {
		t.Fatalf("click 工作空间: %v", err)
	}
	w.Frame()
	if app.mode != int(tree.ByWorkspace) || app.pickOpen != "" {
		t.Fatalf("after clicking 工作空间: mode=%d pickOpen=%q, want direct workspace mode with no menu", app.mode, app.pickOpen)
	}

	w.Key(ui.Cmd, ui.Key1)
	w.Frame()
	if app.mode != modeHome {
		t.Fatalf("Cmd+1 mode = %d, want active sessions (%d)", app.mode, modeHome)
	}
	w.Key(ui.Cmd, ui.Key2)
	w.Frame()
	if app.mode != int(tree.ByWorkspace) {
		t.Fatalf("Cmd+2 mode = %d, want workspace (%d)", app.mode, tree.ByWorkspace)
	}

	// Switching arrangements must not replace or reset the open conversation.
	if app.selected != "s:root" || app.detail == nil || app.detail.Session.Key != "s:root" {
		t.Fatalf("navigation changed the open session: selected=%q detail=%+v", app.selected, app.detail)
	}
}

// TestSidebarSwitchPreservesDraftAndScroll checks that switching with the
// pointer or Cmd+1/2 keeps the composer's unsent draft, the transcript scroll,
// and each sidebar arrangement's own scroll offset.
func TestSidebarSwitchPreservesDraftAndScroll(t *testing.T) {
	f := newSidebarActivityFixture(t)
	app := f.app
	// Give the active list enough rows to scroll.
	now := time.Now()
	for i := 0; i < 24; i++ {
		f.src.rows = append(f.src.rows, model.Session{
			Key: fmt.Sprintf("s:bulk:%02d", i), Engine: "claude", Title: fmt.Sprintf("Bulk session %02d", i),
			CWD: f.notes, Status: "completed", Updated: now.Add(-time.Duration(i+10) * time.Minute),
		})
	}
	app.setSessions(f.src.rows)
	w := newSidebarActivityTester(t, app, 1200, 800)

	ta, ok := w.AccessByRole(ui.RoleTextField, "")
	if !ok {
		t.Fatal("composer text field missing")
	}
	w.ClickAt(ta.Bounds.X+12, ta.Bounds.Y+ta.Bounds.H/2)
	w.Frame()
	w.Type("尚未发送的草稿")
	w.Frame()
	if app.draft != "尚未发送的草稿" {
		t.Fatalf("initial typed draft = %q", app.draft)
	}
	w.Type("追加输入")
	w.Frame()
	if app.draft != "尚未发送的草稿追加输入" {
		t.Fatalf("typed draft = %q", app.draft)
	}
	app.chat.FollowEnd = false
	activeScroll := app.sidebarScroll()
	activeScroll.Y = 140
	w.Frame()
	activeOffset := activeScroll.Y

	if err := w.Click("工作空间"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	wsScroll := app.sidebarScroll()
	wsScroll.Y = 36
	w.Frame()
	if wsScroll == activeScroll {
		t.Fatal("active list and workspace tree share one scroll state")
	}

	w.Key(ui.Cmd, ui.Key1)
	w.Frame()
	if app.sidebarScroll() != activeScroll || math.Abs(float64(app.sidebarScroll().Y-activeOffset)) > 1 {
		t.Fatalf("returning to active list lost its scroll: got %+v, want offset %.1f", app.sidebarScroll(), activeOffset)
	}
	if app.draft != "尚未发送的草稿追加输入" {
		t.Fatalf("switching views lost the session draft: %q", app.draft)
	}
	if ta, _ := w.AccessByRole(ui.RoleTextField, ""); ta.Value != app.draft {
		t.Fatalf("composer field = %q, want %q", ta.Value, app.draft)
	}
	if app.chat.FollowEnd {
		t.Fatal("switching sidebar views snapped the transcript back to the end")
	}
	w.Key(ui.Cmd, ui.Key2)
	w.Frame()
	if math.Abs(float64(app.sidebarScroll().Y-wsScroll.Y)) > 1 {
		t.Fatalf("returning to workspace lost its scroll: %+v", app.sidebarScroll())
	}
}

// TestSidebarActivityTwoLineMetaAndWorkspaceSingleLine verifies the two-line
// active list (workspace / relative dir, unassigned dir, remote machine,
// manual override) and that workspace-tree session rows stay single-line.
func TestSidebarActivityTwoLineMetaAndWorkspaceSingleLine(t *testing.T) {
	f := newSidebarActivityFixture(t)
	app := f.app
	w := newSidebarActivityTester(t, app, 1200, 800)

	metas := app.homeRowMetas(app.homeSessions())
	cases := []struct {
		key      string
		contains []string
	}{
		{"s:sub", []string{"oneAgent", "app/desktop"}},
		{"s:notes", []string{"scratch/notes"}},
		{"s:override", []string{"other"}},
		{"s:remote", []string{"cloud-docs", "linuxbox"}},
		{"s:nopath", []string{"未记录目录"}},
	}
	for _, tc := range cases {
		meta, ok := metas[tc.key]
		if !ok {
			t.Fatalf("no second-line meta for %s", tc.key)
		}
		for _, want := range tc.contains {
			if !strings.Contains(meta.label, want) {
				t.Errorf("%s second line = %q, want it to contain %q", tc.key, meta.label, want)
			}
		}
	}
	// A manual override outside the workspace's directory must not invent a
	// relative path from that workspace to the session's CWD.
	if got := metas["s:override"].label; strings.Contains(got, "/") || strings.Contains(got, "..") {
		t.Fatalf("manual override invented a relative path: %q", got)
	}

	for _, tc := range cases[:4] {
		s := f.session(t, tc.key)
		var title ui.Rect
		titleOK := false
		for _, info := range w.AccessAll() {
			if info.Name == tree.AgentLabel(s) && info.Bounds.H > 0 && info.Bounds.H < 20 {
				title, titleOK = info.Bounds, true
				break
			}
		}
		if !titleOK {
			t.Fatalf("active row title text %q missing: %v", s.Title, w.Texts())
		}
		metaText, ok := w.Find(metas[tc.key].label)
		if !ok {
			t.Fatalf("active row %q did not draw second line %q: %v", s.Title, metas[tc.key].label, w.Texts())
		}
		if metaText.Y < title.Y+title.H-1 {
			t.Fatalf("%s second line is not below the title: title=%+v meta=%+v", s.Title, title, metaText)
		}
		if metaText.Y+metaText.H-title.Y < 28 {
			t.Fatalf("%s row did not grow to two stacked lines: title=%+v meta=%+v", s.Title, title, metaText)
		}
	}

	// In the workspace tree, session rows keep the single-line layout.
	if err := w.Click("工作空间"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	singleTitle, ok := w.Find("Active subdir chat")
	if !ok {
		t.Fatalf("workspace tree did not show Active subdir chat: %v", w.Texts())
	}
	if _, hasSecondLine := w.Find("oneAgent / app/desktop"); hasSecondLine {
		t.Fatal("workspace tree session row drew the active list's second line")
	}
	activeTitle, _ := w.Find("Active subdir chat")
	if singleTitle.H != activeTitle.H {
		t.Fatalf("single-line title metrics changed unexpectedly: %+v vs %+v", singleTitle, activeTitle)
	}
	if row, ok := w.Access("Active subdir chat"); ok && row.Bounds.H > 36 {
		t.Fatalf("workspace tree session row grew to two lines: %+v", row.Bounds)
	}
}

// TestSidebarActivityRowActionsAndManualOverride drives title click, second-line
// locate, hover ＋ / ··· non-bubbling, and right-click manual assignment.
func TestSidebarActivityRowActionsAndManualOverride(t *testing.T) {
	f := newSidebarActivityFixture(t)
	app := f.app
	app.draft = "保留当前草稿"
	w := newSidebarActivityTester(t, app, 1200, 800)

	// 1. Title click opens the session.
	if err := w.Click("Running root chat"); err != nil {
		t.Fatalf("click title: %v", err)
	}
	w.Frame()
	if app.selected != "s:root" {
		t.Fatalf("title click selected %q, want s:root", app.selected)
	}

	// 2. Hover ＋ opens a same-directory conversation without bubbling into
	// opening the row underneath it.
	notesTitle, ok := w.Find("Unassigned notes chat")
	if !ok {
		t.Fatal("Unassigned notes chat row missing")
	}
	w.Move(notesTitle.X+6, notesTitle.Y+notesTitle.H/2)
	w.Frame()
	plus, ok := sidebarRightSlot(t, w, "Unassigned notes chat", "在同目录新建对话")
	if !ok {
		t.Fatalf("hovering active row did not reveal ＋: %s", compactAccess(w, 310))
	}
	w.ClickAt(plus.X+plus.W/2, plus.Y+plus.H/2)
	w.Frame()
	if app.selected != "s:root" {
		t.Fatalf("clicking hover ＋ bubbled into opening the row: selected=%q", app.selected)
	}
	if app.newChat == nil {
		t.Fatal("clicking hover ＋ did not open a new conversation")
	}
	if app.newChat.Dir != f.notes {
		t.Fatalf("hover ＋ directory = %q, want %q", app.newChat.Dir, f.notes)
	}
	if app.newChat.Draft != "" {
		t.Fatalf("new conversation inherited a draft: %q", app.newChat.Draft)
	}
	w.Key(0, ui.KeyEscape)
	w.Frame()
	if app.newChat != nil {
		t.Fatal("Esc did not close the new conversation")
	}
	if app.draft != "保留当前草稿" {
		t.Fatalf("closing new conversation lost the current session draft: %q", app.draft)
	}

	// 3. Hover ··· opens the row menu without opening the session.
	w.Move(notesTitle.X+6, notesTitle.Y+notesTitle.H/2)
	w.Frame()
	more, ok := sidebarRightSlot(t, w, "Unassigned notes chat", "更多操作")
	if !ok {
		t.Fatal("hovering active row did not reveal ···")
	}
	w.ClickAt(more.X+more.W/2, more.Y+more.H/2)
	w.Frame()
	menu := w.Menu()
	if !slices.Contains(menu, "重命名…") || !slices.Contains(menu, "在工作空间中定位") || !slices.Contains(menu, "移入工作空间") {
		t.Fatalf("··· opened %v, want the session row menu", menu)
	}
	if app.selected != "s:root" {
		t.Fatalf("clicking hover ··· bubbled into opening the row: selected=%q", app.selected)
	}
	w.CloseMenu()

	// 4. Right-click retains manual workspace assignment.
	if err := w.RightClick("Active subdir chat"); err != nil {
		t.Fatalf("right-click active row: %v", err)
	}
	if menu := w.Menu(); !slices.Contains(menu, "移入工作空间") || slices.Contains(menu, "移入工作空间 · other") {
		t.Fatalf("right-click menu lost manual workspace assignment: %v", menu)
	}
	if err := w.ChooseMenuItem("移入工作空间", "oneAgent"); err == nil {
		t.Fatal("current workspace should not be a destination")
	}
	if err := w.ChooseMenuItem("移入工作空间", "other"); err != nil {
		t.Fatalf("choose manual workspace: %v", err)
	}
	app.watching.Wait()
	w.Frame()
	call, ok := f.src.lastOverride()
	if !ok || call.key != "s:sub" || call.workspaceID != "ws-other" {
		t.Fatalf("manual override call = %+v, %v", call, ok)
	}
	waitSidebarLabel(t, w, app, "s:sub", "other")
	if app.draft != "保留当前草稿" {
		t.Fatalf("row actions lost the current draft: %q", app.draft)
	}

	// 5. Clicking the second line opens the conversation and keeps the active
	// list; locating in the workspace tree is an explicit menu action.
	notesMeta := app.homeRowMetas(app.homeSessions())["s:notes"].label
	if err := w.Click(notesMeta); err != nil {
		t.Fatalf("click second line %q: %v", notesMeta, err)
	}
	w.Frame()
	if app.selected != "s:notes" || app.detail == nil || app.detail.Session.Key != "s:notes" {
		t.Fatalf("clicking second line opened selected=%q, want s:notes", app.selected)
	}
	if app.mode != modeHome {
		t.Fatalf("clicking second line left active mode: mode=%d, want %d", app.mode, modeHome)
	}
	if app.locateKey != "" {
		t.Fatalf("clicking second line triggered workspace locate: %q", app.locateKey)
	}

	// A workspace-backed second line behaves the same way.
	app.openSession("s:sub")
	w.Frame()
	rootMeta := app.homeRowMetas(app.homeSessions())["s:root"].label
	// The workspace shares its name with the title bar. Click its
	// location within this particular session, not the first matching text.
	rootRow, ok := w.AccessByRole(ui.RoleListItem, "Running root chat")
	if !ok {
		t.Fatal("root activity row missing")
	}
	clicked := false
	for _, item := range w.AccessAll() {
		b, r := item.Bounds, rootRow.Bounds
		if item.Name == rootMeta && b.X >= r.X && b.X < r.X+r.W && b.Y > r.Y+r.H/2 && b.Y < r.Y+r.H {
			w.ClickAt(b.X+b.W/2, b.Y+b.H/2)
			clicked = true
			break
		}
	}
	if !clicked {
		t.Fatalf("workspace line %q not in row %+v", rootMeta, rootRow.Bounds)
	}
	w.Frame()
	if app.selected != "s:root" || app.mode != modeHome {
		t.Fatalf("clicking workspace second line: selected=%q mode=%d, want s:root in active mode", app.selected, app.mode)
	}

	// 6. Right-click 「在工作空间中定位」 reveals the row in the workspace
	// tree without opening it.
	if err := w.RightClick("Unassigned notes chat"); err != nil {
		t.Fatalf("right-click active row for locate: %v", err)
	}
	if menu := w.Menu(); !slices.Contains(menu, "在工作空间中定位") {
		t.Fatalf("right-click menu lost 在工作空间中定位: %v", menu)
	}
	if err := w.ChooseMenuItem("在工作空间中定位"); err != nil {
		t.Fatalf("choose 在工作空间中定位 from right-click menu: %v", err)
	}
	w.Frame()
	if app.mode != int(tree.ByWorkspace) || app.locateKey != "s:notes" {
		t.Fatalf("right-click locate: mode=%d locateKey=%q, want workspace and s:notes", app.mode, app.locateKey)
	}
	if app.selected != "s:root" {
		t.Fatalf("locating a row opened it: selected=%q", app.selected)
	}
	locateSidebarRowVisible(t, w, "Unassigned notes chat")
	if app.draft != "保留当前草稿" {
		t.Fatalf("locating lost the current draft: %q", app.draft)
	}

	// The hover ··· menu offers the same explicit locate action.
	w.Key(ui.Cmd, ui.Key1)
	w.Frame()
	more = hoverSidebarAction(t, w, "Unassigned notes chat", "更多操作")
	w.ClickAt(more.X+more.W/2, more.Y+more.H/2)
	w.Frame()
	if err := w.ChooseMenuItem("在工作空间中定位"); err != nil {
		t.Fatalf("choose 在工作空间中定位 from ··· menu: %v", err)
	}
	w.Frame()
	if app.mode != int(tree.ByWorkspace) || app.locateKey != "s:notes" || app.selected != "s:root" {
		t.Fatalf("··· locate: mode=%d locateKey=%q selected=%q", app.mode, app.locateKey, app.selected)
	}
	locateSidebarRowVisible(t, w, "Unassigned notes chat")
}

func waitSidebarLabel(t *testing.T, w *ui.Tester, app *App, key, want string) {
	t.Helper()
	for i := 0; i < 30; i++ {
		w.Advance(50 * time.Millisecond)
		w.Frame()
		if got := app.homeRowMetas(app.homeSessions())[key].label; got == want {
			return
		}
	}
	t.Fatalf("after manual assignment second line = %q, want %q", app.homeRowMetas(app.homeSessions())[key].label, want)
}

func locateSidebarRowVisible(t *testing.T, w *ui.Tester, title string) {
	t.Helper()
	for i := 0; i < 20; i++ {
		w.Advance(50 * time.Millisecond)
		w.Frame()
		if r, ok := w.Find(title); ok && r.Y >= 0 && r.Y+r.H <= 800 && r.X >= 0 && r.X < testSidebarWidth {
			return
		}
	}
	t.Fatalf("locate did not scroll %q into the visible sidebar: %v", title, w.Texts())
}

func TestSidebarActivityWorkspaceMenuWithoutDestinations(t *testing.T) {
	f := newSidebarActivityFixture(t)
	f.app.workspaces = f.app.workspaces[:1]
	w := newSidebarActivityTester(t, f.app, 1200, 800)
	for _, title := range []string{"Active subdir chat", "Remote docs chat"} {
		if err := w.RightClick(title); err != nil {
			t.Fatal(err)
		}
		items := w.Menu()
		if slices.Contains(items, "移入工作空间") {
			t.Fatalf("unexpected submenu for %s", title)
		}
		if title == "Active subdir chat" && !slices.Contains(items, "移出工作空间") {
			t.Fatal("lost remove action")
		}
		w.CloseMenu()
	}
}

// TestLocateSessionWorkspace covers direct locate calls: deep branches past
// VisibleSessions, filtered-out rows, and missing paths.
func TestLocateSessionWorkspace(t *testing.T) {
	f := newSidebarActivityFixture(t)
	app := f.app
	w := newSidebarActivityTester(t, app, 1200, 800)

	// A session older than the first VisibleSessions in its branch is folded
	// behind 「展开其余 N 个」 until locate releases that branch.
	now := time.Now()
	for i := 0; i < 7; i++ {
		f.src.rows = append(f.src.rows, model.Session{
			Key: fmt.Sprintf("s:deep:%d", i), Engine: "claude", Title: fmt.Sprintf("Deep session %d", i),
			CWD: f.sub, Workspace: "oneAgent", WorkspaceID: "ws-one", Machine: "macbook",
			Status: "completed", Updated: now.Add(-time.Duration(i+10) * time.Minute),
		})
	}
	app.setSessions(f.src.rows)
	if err := w.Click("工作空间"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if _, ok := w.Find("Deep session 6"); ok {
		t.Fatal("test setup expected Deep session 6 to start folded")
	}
	deep, _ := app.session("s:deep:6")
	app.locateSessionWorkspace(deep)
	w.Frame()
	if app.mode != int(tree.ByWorkspace) || app.locateKey != "s:deep:6" {
		t.Fatalf("locate state: mode=%d locateKey=%q", app.mode, app.locateKey)
	}
	foundShowAll := false
	for key, all := range app.showAll {
		if all && strings.Contains(key, "ws-one") {
			foundShowAll = true
		}
	}
	if !foundShowAll {
		t.Fatalf("locating a folded row did not release showAll: %+v", app.showAll)
	}
	locateSidebarRowVisible(t, w, "Deep session 6")

	// A filter that hides the row explains why nothing moved instead of
	// silently clearing the user's filter.
	app.query = "no-such-conversation"
	app.invalidate()
	hidden, _ := app.session("s:sub")
	app.locateSessionWorkspace(hidden)
	w.Frame()
	if app.sidebarHint == "" {
		t.Fatal("locating a filtered-out session gave no hint")
	}
	if app.query != "no-such-conversation" || app.locateKey != "" {
		t.Fatalf("locate altered filters or kept a stale target: query=%q locateKey=%q", app.query, app.locateKey)
	}
	app.query = ""
	app.invalidate()

	// Missing path never panics and never discards the open draft.
	app.draft = "still here"
	app.locateSessionWorkspace(f.session(t, "s:nopath"))
	w.Frame()
	if app.draft != "still here" {
		t.Fatalf("locate lost the draft: %q", app.draft)
	}
}

// TestOpenSameDirChatAndCanOpenSameDirChat verifies the three new APIs across
// local subdirectories, worktrees, mismatched manual assignments, remote
// sessions, and missing paths, plus draft/send isolation and conditional
// CLI model/effort prefill.
func TestOpenSameDirChatAndCanOpenSameDirChat(t *testing.T) {
	f := newSidebarActivityFixture(t)
	app := f.app
	app.watching.Wait()

	f.src.mu.Lock()
	f.src.rows = append(f.src.rows, model.Session{
		Key: "s:stale-model", Engine: "claude", Title: "Stale model chat",
		CWD: f.sub, Machine: "macbook", Status: "completed",
		Model: "retired-model", Effort: "high", Updated: time.Now(),
	})
	f.src.mu.Unlock()
	app.setSessions(f.src.rows)

	cases := []struct {
		name      string
		key       string
		can       bool
		wantDir   string
		wantMach  string
		wantWs    string
		wantModel string
		wantEff   string
	}{
		{
			name: "local subdirectory inherits its own CLI model and effort",
			key:  "s:sub", can: true, wantDir: f.sub, wantWs: "oneAgent",
			wantModel: "claude-opus-5.5", wantEff: "high",
		},
		{
			name: "git worktree opens in the worktree directory",
			key:  "s:wt", can: true, wantDir: f.wt, wantModel: "claude-sonnet-5", wantEff: "low",
		},
		{
			name: "manual assignment elsewhere still uses the session CWD",
			key:  "s:override", can: true, wantDir: f.sub,
		},
		{
			name: "remote session opens on its own machine and path",
			key:  "s:remote", can: true, wantDir: "/srv/docs", wantMach: "linuxbox", wantWs: noWorkspace,
		},
		{
			name: "missing path cannot open a same-directory conversation",
			key:  "s:nopath", can: false,
		},
		{
			name: "remote session without a machine cannot silently run locally",
			key:  "s:remote-no-machine", can: false,
		},
		{
			name: "model missing from the CLI catalog is not prefilled",
			key:  "s:stale-model", can: true, wantDir: f.sub, wantModel: "", wantEff: "high",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var s model.Session
			if tc.key == "s:remote-no-machine" {
				s = model.Session{Key: tc.key, CWD: "/srv/docs", Remote: true, Machine: "  "}
			} else {
				s = f.session(t, tc.key)
			}
			if got := app.canOpenSameDirChat(s); got != tc.can {
				t.Fatalf("canOpenSameDirChat(%s) = %v, want %v", tc.key, got, tc.can)
			}
			app.newChat = nil
			app.openSameDirChat(s)
			if !tc.can {
				if app.newChat != nil {
					t.Fatalf("openSameDirChat opened %+v for an unusable session", app.newChat)
				}
				return
			}
			nc := app.newChat
			if nc == nil {
				t.Fatal("openSameDirChat did not open the new-conversation card")
			}
			if nc.Dir != tc.wantDir || nc.Machine != tc.wantMach {
				t.Fatalf("new chat target = (%q, %q), want (%q, %q)", nc.Dir, nc.Machine, tc.wantDir, tc.wantMach)
			}
			if tc.wantWs != "" && nc.Workspace != tc.wantWs {
				t.Fatalf("workspace = %q, want %q", nc.Workspace, tc.wantWs)
			}
			if tc.key == "s:override" && nc.workspacePath != "" && nc.Dir != nc.workspacePath {
				t.Fatalf("mismatched workspace %q would override CWD %q", nc.Workspace, nc.Dir)
			}
			if tc.wantModel != "" && nc.Model != tc.wantModel {
				t.Fatalf("model = %q, want %q", nc.Model, tc.wantModel)
			}
			if tc.name == "model missing from the CLI catalog is not prefilled" && nc.Model == "retired-model" {
				t.Fatal("stale CLI model was prefilled")
			}
			if tc.wantEff != "" && nc.Effort != tc.wantEff {
				t.Fatalf("effort = %q, want %q", nc.Effort, tc.wantEff)
			}
			if nc.Draft != "" || nc.forkKey != "" || nc.pendingSend {
				t.Fatalf("same-dir chat inherited history or queued a send: %+v", nc)
			}
		})
	}

	// Opening a same-directory chat from a session with an unsent draft and
	// prompt history must keep that draft with its session and send nothing.
	app.newChat = nil
	app.openSession("s:root")
	app.draft = "根会话未发送草稿"
	app.rememberPrompt("s:root", "历史第一条")
	app.rememberPrompt("s:root", "历史第二条")
	beforeEvents := len(f.src.events["s:root"])
	app.openSameDirChat(f.session(t, "s:sub"))
	app.watching.Wait()
	if app.draft != "根会话未发送草稿" {
		t.Fatalf("opening same-dir chat clobbered the open draft: %q", app.draft)
	}
	app.openSession("s:root")
	if app.draft != "根会话未发送草稿" {
		t.Fatalf("returning to the source session lost its draft: %q", app.draft)
	}
	f.src.mu.Lock()
	sent := len(f.src.newReqs)
	afterEvents := len(f.src.events["s:root"])
	f.src.mu.Unlock()
	if sent != 0 || afterEvents != beforeEvents {
		t.Fatalf("same-dir chat sent messages: newReqs=%d events=%d→%d", sent, beforeEvents, afterEvents)
	}
}

// TestNewChatDirectoryMenuStaysSingleLine opens the destination/directory menu
// from a same-directory conversation and checks every option row stays on one
// line at both the wide and narrow window sizes.
func TestNewChatDirectoryMenuStaysSingleLine(t *testing.T) {
	f := newSidebarActivityFixture(t)
	app := f.app
	for _, size := range [][2]int{{1512, 880}, {760, 520}} {
		app.newChat = nil
		app.openSameDirChat(f.session(t, "s:sub"))
		app.watching.Wait()
		w := newSidebarActivityTester(t, app, size[0], size[1])
		chipLabel := "oneAgent"
		if _, ok := w.Find(chipLabel); !ok {
			chipLabel = filepath.Base(f.sub)
		}
		var chip ui.Rect
		chipFound := false
		for _, info := range w.AccessAll() {
			if info.Name == chipLabel && info.Bounds.X >= testSidebarWidth && info.Bounds.H <= 40 {
				chip, chipFound = info.Bounds, true
				break
			}
		}
		if !chipFound {
			t.Fatalf("%v: new-chat directory chip %q not found in main pane: %v", size, chipLabel, w.Texts())
		}
		w.ClickAt(chip.X+chip.W/2, chip.Y+chip.H/2)
		w.Advance(200 * time.Millisecond)
		w.Frame()
		if !w.HasText("输入目录路径…") {
			t.Fatalf("%v: directory menu did not open: %v", size, w.Texts())
		}
		// Option labels fill the popover's row width and must each render as a
		// single text line with a uniform single-line row pitch. Anchor to the
		// search box so the check holds at both window sizes.
		searchRect, _ := w.Find("输入目录路径…")
		var panel ui.Rect
		panelOK := false
		for _, info := range w.AccessAll() {
			if info.Bounds.W >= 400 && info.Bounds.W <= 460 && info.Bounds.H >= 150 && info.Bounds.H <= 400 &&
				searchRect.X >= info.Bounds.X && searchRect.X <= info.Bounds.X+info.Bounds.W {
				panel, panelOK = info.Bounds, true
				break
			}
		}
		if !panelOK {
			t.Fatalf("%v: directory popover panel not found: %s", size, compactAccess(w, float32(size[0])))
		}
		var rowCenters []float32
		for _, info := range w.AccessAll() {
			if info.Offscreen || info.Bounds.W < panel.W-80 || info.Bounds.H > 18 || info.Description == "" {
				continue
			}
			cy := info.Bounds.Y + info.Bounds.H/2
			if info.Bounds.X >= panel.X && info.Bounds.X+info.Bounds.W <= panel.X+panel.W &&
				cy >= panel.Y && cy <= searchRect.Y-10 {
				rowCenters = append(rowCenters, cy)
			}
		}
		if len(rowCenters) < 3 {
			t.Fatalf("%v: expected single-line directory rows, got %s", size, compactAccess(w, float32(size[0])))
		}
		slices.Sort(rowCenters)
		for i := 1; i < len(rowCenters); i++ {
			pitch := rowCenters[i] - rowCenters[i-1]
			if pitch >= 18 && pitch <= 36 {
				continue
			}
			// A wider gap is only allowed across a section header (工作区 / 目录).
			midY := (rowCenters[i] + rowCenters[i-1]) / 2
			hasHeader := false
			for _, header := range []string{"工作区", "目录"} {
				if r, ok := w.Find(header); ok && r.Y > rowCenters[i-1] && r.Y+r.H < rowCenters[i] && math.Abs(float64(r.Y+r.H/2-midY)) < 28 {
					hasHeader = true
				}
			}
			if !hasHeader {
				t.Fatalf("%v: directory menu row pitch = %.2f without a section header: %v", size, pitch, rowCenters)
			}
		}
		w.Key(0, ui.KeyDown)
		w.Frame()
		w.Key(0, ui.KeyEnter)
		w.Frame()
		if app.newChat.Dir != f.other {
			t.Fatalf("%v: picking other workspace set Dir = %q, want %q", size, app.newChat.Dir, f.other)
		}

		// The session header's own directory menu must also stay single-line.
		w.Key(0, ui.KeyEscape)
		app.openSession("s:sub")
		w.Frame()
		prefix := sessionPrefix(f.session(t, "s:sub"))
		var headerChip ui.Rect
		headerOK := false
		for _, info := range w.AccessAll() {
			if info.Name == prefix && info.Bounds.X >= testSidebarWidth && info.Bounds.H <= 24 {
				headerChip, headerOK = info.Bounds, true
				break
			}
		}
		if !headerOK {
			t.Fatalf("%v: session header directory trigger %q missing: %v", size, prefix, w.Texts())
		}
		w.ClickAt(headerChip.X+headerChip.W/2, headerChip.Y+headerChip.H/2)
		w.Advance(200 * time.Millisecond)
		w.Frame()
		menu := w.Menu()
		if !slices.Contains(menu, "在同目录新建对话") || !slices.Contains(menu, "在工作空间中定位") {
			t.Fatalf("%v: header directory menu = %v", size, menu)
		}
		if err := w.ChooseMenuItem("在同目录新建对话"); err != nil {
			t.Fatalf("%v: choose same-dir chat from header menu: %v", size, err)
		}
		w.Frame()
		if app.newChat == nil || app.newChat.Dir != f.sub || app.newChat.forkKey != "" {
			t.Fatalf("%v: header same-dir chat = %+v", size, app.newChat)
		}
	}
}

// sidebarListRowBounds returns the full list-item row (not just its title
// text) for an active-list session.
func sidebarListRowBounds(t *testing.T, w *ui.Tester, title string) ui.Rect {
	t.Helper()
	for _, info := range w.AccessAll() {
		if info.Role == ui.RoleListItem && info.Name == title && info.Bounds.W > 0 && info.Bounds.H > 0 {
			return info.Bounds
		}
	}
	t.Fatalf("active list row %q missing: %s", title, compactAccess(w, testSidebarWidth))
	return ui.Rect{}
}

func assertActiveSessionOpened(t *testing.T, app *App, key, target string) {
	t.Helper()
	if app.selected != key || app.detail == nil || app.detail.Session.Key != key {
		t.Fatalf("%s: selected=%q detailOpen=%v, want session %q open", target, app.selected, app.detail != nil, key)
	}
	if app.mode != modeHome {
		t.Fatalf("%s: sidebar mode = %d, want active list (%d)", target, app.mode, modeHome)
	}
	if app.locateKey != "" {
		t.Fatalf("%s: unexpected workspace locate target %q", target, app.locateKey)
	}
}

// TestSidebarActivityRowClickTargets clicks the title, the second-line
// workspace/directory name, and the blank right edge of a row, both in the
// plain active list and in search results: every one opens the conversation
// in active mode rather than switching to the workspace tree.
func TestSidebarActivityRowClickTargets(t *testing.T) {
	for _, scenario := range []struct {
		name  string
		query string
	}{
		{name: "普通列表"},
		{name: "搜索结果", query: "oneAgent"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			f := newSidebarActivityFixture(t)
			app := f.app
			w := newSidebarActivityTester(t, app, 1200, 800)

			if scenario.query != "" {
				if err := w.Click("筛选"); err != nil {
					t.Fatal(err)
				}
				w.Frame()
				if err := w.Click("筛选当前列表"); err != nil {
					t.Fatalf("expand search: %v", err)
				}
				w.Frame()
				w.Type(scenario.query)
				w.Frame()
				if _, ok := w.Find("Active subdir chat"); !ok {
					t.Fatalf("search %q hid the target row: %v", scenario.query, w.Texts())
				}
			}

			// 1. Title opens the session in active mode.
			if err := w.Click("Active subdir chat"); err != nil {
				t.Fatalf("click title: %v", err)
			}
			w.Frame()
			assertActiveSessionOpened(t, app, "s:sub", "title click")

			// 2. Second-line workspace/directory name opens the session too.
			if err := w.Click("Running root chat"); err != nil {
				t.Fatalf("switch to root chat: %v", err)
			}
			w.Frame()
			assertActiveSessionOpened(t, app, "s:root", "title click on root")
			metaLabel := app.homeRowMetas(app.homeSessions())["s:sub"].label
			if err := w.Click(metaLabel); err != nil {
				t.Fatalf("click second line %q: %v", metaLabel, err)
			}
			w.Frame()
			assertActiveSessionOpened(t, app, "s:sub", "second-line click")

			// 3. Blank right edge of the row (on the second line, away from the
			// first-line hover ＋ / ··· buttons) also opens the session.
			if err := w.Click("Running root chat"); err != nil {
				t.Fatalf("switch back to root chat: %v", err)
			}
			w.Frame()
			row := sidebarListRowBounds(t, w, "Active subdir chat")
			meta, ok := w.Find(metaLabel)
			if !ok {
				t.Fatalf("second line %q missing: %v", metaLabel, w.Texts())
			}
			w.ClickAt(row.X+row.W-4, meta.Y+meta.H/2)
			w.Frame()
			assertActiveSessionOpened(t, app, "s:sub", "right-edge blank click")

			// An unassigned row's second line opens it the same way in the
			// plain list (covered with a search query in the ··· / right-click
			// test above for workspace-backed rows).
			if scenario.query == "" {
				if err := w.Click("Running root chat"); err != nil {
					t.Fatalf("switch to root chat: %v", err)
				}
				w.Frame()
				notesMeta := app.homeRowMetas(app.homeSessions())["s:notes"].label
				if err := w.Click(notesMeta); err != nil {
					t.Fatalf("click unassigned second line %q: %v", notesMeta, err)
				}
				w.Frame()
				assertActiveSessionOpened(t, app, "s:notes", "unassigned second-line click")
			}
		})
	}
}

// sidebarSearchNavY records the vertical anchors below the sidebar's search
// row so expanding, typing, clearing, and cancelling can be checked for
// pushing the navigation down.
type sidebarSearchNavY struct {
	timeline, active, workspace, machine float32
}

func measureSidebarSearchNav(t *testing.T, w *ui.Tester) sidebarSearchNavY {
	t.Helper()
	var out sidebarSearchNavY
	for _, anchor := range []struct {
		label string
		dst   *float32
	}{{"时间轴", &out.timeline}, {"会话", &out.active}, {"工作空间", &out.workspace}, {"机器", &out.machine}} {
		r, ok := w.Find(anchor.label)
		if !ok || r.W <= 0 || r.H <= 0 {
			t.Fatalf("sidebar navigation anchor %q missing: %v", anchor.label, w.Texts())
		}
		*anchor.dst = r.Y
	}
	return out
}

func (n sidebarSearchNavY) assertNear(t *testing.T, stage string, base sidebarSearchNavY) {
	t.Helper()
	for _, pair := range []struct {
		label     string
		got, want float32
	}{{"时间轴", n.timeline, base.timeline}, {"会话", n.active, base.active},
		{"工作空间", n.workspace, base.workspace}, {"机器", n.machine, base.machine}} {
		if diff := float32(math.Abs(float64(pair.got - pair.want))); diff > 2 {
			t.Fatalf("%s: %s shifted by %.2fpt (y=%.2f, want %.2f ±2pt)", stage, pair.label, diff, pair.got, pair.want)
		}
	}
}

// sidebarSearchField returns the sidebar's search text input from the
// accessibility tree (ignoring the conversation composer's text field).
func sidebarHasText(w *ui.Tester, label string) bool {
	r, ok := w.Find(label)
	return ok && r.X < testSidebarWidth
}

func sidebarSearchField(t *testing.T, w *ui.Tester) ui.AccessInfo {
	t.Helper()
	for _, info := range w.AccessAll() {
		if info.Role == ui.RoleTextField && info.Bounds.X < testSidebarWidth && info.Bounds.W > 0 && info.Bounds.H > 0 {
			return info
		}
	}
	t.Fatalf("sidebar search text field missing: %s", compactAccess(w, testSidebarWidth))
	return ui.AccessInfo{}
}

func sidebarSearchClearButton(w *ui.Tester) (ui.Rect, bool) {
	for _, info := range w.AccessAll() {
		if info.Role != ui.RoleButton || info.Bounds.X >= testSidebarWidth || info.Bounds.W <= 0 {
			continue
		}
		if info.Name == "Clear" || info.Name == "清除" || info.Name == "清空" {
			return info.Bounds, true
		}
	}
	return ui.Rect{}, false
}

// TestSidebarSearchRegression covers the left sidebar's in-place search at
// both normal (1512×880) and narrow (760×520) window sizes: expanding focuses
// the field, typing reveals a clear button and filters rows, and neither
// clearing nor cancelling pushes the navigation below out of place or clips
// the search controls.
func TestSidebarSearchRegression(t *testing.T) {
	for _, size := range [][2]int{{1512, 880}, {760, 520}} {
		t.Run(fmt.Sprintf("%dx%d", size[0], size[1]), func(t *testing.T) {
			f := newSidebarActivityFixture(t)
			app := f.app
			w := newSidebarActivityTester(t, app, size[0], size[1])

			assertInsideSidebar := func(stage string, r ui.Rect) {
				t.Helper()
				if r.X < 0 || r.X+r.W > testSidebarWidth || r.Y < 0 || r.Y+r.H > float32(size[1]) {
					t.Fatalf("%s: search control clipped or outside sidebar: %+v", stage, r)
				}
			}

			// Collapsed 「搜索」 row: ~28pt whole row.
			searchLabel, ok := w.Find("搜索")
			if !ok {
				t.Fatalf("collapsed 搜索 row missing: %v", w.Texts())
			}
			assertInsideSidebar("collapsed", searchLabel)
			baseNav := measureSidebarSearchNav(t, w)
			// 时间轴 sits one row + 1pt gap below: its center-to-center pitch
			// is the whole search row's height (~28pt).
			timelineLabel, _ := w.Find("时间轴")
			collapsedPitch := baseNav.timeline + timelineLabel.H/2 - (searchLabel.Y + searchLabel.H/2)
			if collapsedPitch < 25 || collapsedPitch > 32 {
				t.Fatalf("collapsed 搜索 row pitch = %.2f, want ~28pt", collapsedPitch)
			}

			// Expand: the field takes keyboard focus immediately (~26pt box).
			if err := w.Click("筛选"); err != nil {
				t.Fatal(err)
			}
			w.Frame()
			if err := w.Click("筛选当前列表"); err != nil {
				t.Fatalf("click 搜索: %v", err)
			}
			w.Frame()
			field := sidebarSearchField(t, w)
			assertInsideSidebar("expanded", field.Bounds)
			expandedNav := measureSidebarSearchNav(t, w)
			expandedPitch := expandedNav.timeline - (field.Bounds.Y + field.Bounds.H/2) + timelineLabel.H/2
			if expandedPitch < 24 || expandedPitch > 32 {
				t.Fatalf("expanded search row pitch = %.2f (field=%+v), want ~26-28pt", expandedPitch, field.Bounds)
			}
			if !field.Focused {
				t.Fatalf("expanding search did not focus the input: %+v", field)
			}
			if field.Placeholder != "搜索会话" {
				t.Fatalf("search placeholder = %q, want 搜索会话", field.Placeholder)
			}
			cancel, ok := w.Find("取消")
			if !ok {
				t.Fatalf("expanded search missing 取消: %v", w.Texts())
			}
			assertInsideSidebar("expanded cancel", cancel)
			measureSidebarSearchNav(t, w).assertNear(t, "expanded", baseNav)

			// Typing without clicking again filters the active list and shows
			// the clear button inside the field.
			w.Type("notes")
			w.Frame()
			if app.query != "notes" {
				t.Fatalf("typing into expanded search left query=%q", app.query)
			}
			field = sidebarSearchField(t, w)
			assertInsideSidebar("typed", field.Bounds)
			if field.Value != "notes" {
				t.Fatalf("search field value = %q, want notes", field.Value)
			}
			if !sidebarHasText(w, "Unassigned notes chat") {
				t.Fatalf("search did not keep matching row: %v", w.Texts())
			}
			if !sidebarHasText(w, "Other notes chat") {
				t.Fatalf("search did not keep second matching row: %v", w.Texts())
			}
			if sidebarHasText(w, "Active subdir chat") {
				t.Fatal("search did not filter out non-matching Active subdir chat")
			}
			if sidebarHasText(w, "Running root chat") {
				t.Fatal("search did not filter out non-matching Running root chat")
			}
			if !w.HasText("2 / 8") {
				t.Fatalf("filtered footer count missing 2 / 8: %v", w.Texts())
			}
			clearRect, hasClear := sidebarSearchClearButton(w)
			if !hasClear {
				t.Fatalf("typing into search did not reveal a clear button: %s", compactAccess(w, testSidebarWidth))
			}
			assertInsideSidebar("clear button", clearRect)
			cancel, _ = w.Find("取消")
			assertInsideSidebar("typed cancel", cancel)
			if clearRect.X+clearRect.W > cancel.X {
				t.Fatalf("clear button %+v overlaps 取消 %+v", clearRect, cancel)
			}
			measureSidebarSearchNav(t, w).assertNear(t, "typed with clear button", baseNav)

			// Clearing keeps the field expanded and restores every row without
			// moving the navigation below.
			w.ClickAt(clearRect.X+clearRect.W/2, clearRect.Y+clearRect.H/2)
			w.Frame()
			if app.query != "" || !app.searching {
				t.Fatalf("clear left query=%q searching=%v", app.query, app.searching)
			}
			if _, ok := sidebarSearchClearButton(w); ok {
				t.Fatal("clear button stayed after clearing the query")
			}
			if !sidebarHasText(w, "Active subdir chat") {
				t.Fatalf("clearing search did not restore rows: %v", w.Texts())
			}
			measureSidebarSearchNav(t, w).assertNear(t, "cleared", baseNav)

			// Type again and cancel: the row collapses back to 「搜索」 and the
			// navigation below stays put.
			field = sidebarSearchField(t, w)
			w.ClickAt(field.Bounds.X+40, field.Bounds.Y+field.Bounds.H/2)
			w.Frame()
			w.Type("notes")
			w.Frame()
			if app.query != "notes" {
				t.Fatalf("re-typed query = %q", app.query)
			}
			if err := w.Click("取消"); err != nil {
				t.Fatalf("click 取消: %v", err)
			}
			w.Frame()
			if app.searching || app.query != "" {
				t.Fatalf("cancel left searching=%v query=%q", app.searching, app.query)
			}
			if _, ok := w.Find("取消"); ok {
				t.Fatal("取消 stayed visible after collapsing search")
			}
			if !sidebarHasText(w, "搜索") {
				t.Fatalf("collapsed 搜索 row did not return: %v", w.Texts())
			}
			if !sidebarHasText(w, "Running root chat") {
				t.Fatal("cancelling search did not restore filtered-out rows")
			}
			measureSidebarSearchNav(t, w).assertNear(t, "cancelled", baseNav)
		})
	}
}

func saveSidebarShot(t *testing.T, w *ui.Tester, out, scene string, width, height int) {
	t.Helper()
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	name := fmt.Sprintf("%s-%dx%d.png", scene, width, height)
	file, err := os.Create(filepath.Join(out, name))
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(file, w.Image()); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestSidebarSearchCapture writes collapsed, focused-empty, and filtered
// sidebar-search PNGs at 1512×880 and 760×520 when ONEAGENT_RENDER_DIR is set.
func TestSidebarSearchCapture(t *testing.T) {
	out := os.Getenv("ONEAGENT_RENDER_DIR")
	if out == "" {
		t.Skip("set ONEAGENT_RENDER_DIR to capture sidebar search screenshots")
	}
	for _, size := range [][2]int{{1512, 880}, {760, 520}} {
		f := newSidebarActivityFixture(t)
		app := f.app
		w := newSidebarActivityTester(t, app, size[0], size[1])
		saveSidebarShot(t, w, out, "sidebar-search-collapsed", size[0], size[1])

		if err := w.Click("筛选"); err != nil {
			t.Fatal(err)
		}
		w.Frame()
		if err := w.Click("筛选当前列表"); err != nil {
			t.Fatal(err)
		}
		w.Frame()
		saveSidebarShot(t, w, out, "sidebar-search-expanded", size[0], size[1])

		w.Type("notes")
		w.Frame()
		saveSidebarShot(t, w, out, "sidebar-search-filtered", size[0], size[1])
	}
}

// TestSidebarActivityCapture writes representative 1512×880 and 760×520 PNGs
// when ONEAGENT_RENDER_DIR is set (e.g. ../sidebar-shots).
func TestSidebarActivityCapture(t *testing.T) {
	out := os.Getenv("ONEAGENT_RENDER_DIR")
	if out == "" {
		t.Skip("set ONEAGENT_RENDER_DIR to capture sidebar activity screenshots")
	}
	for _, size := range [][2]int{{1512, 880}, {760, 520}} {
		f := newSidebarActivityFixture(t)
		app := f.app
		w := newSidebarActivityTester(t, app, size[0], size[1])
		saveSidebarShot(t, w, out, "sidebar-activity", size[0], size[1])

		// At minimum height the fourth session starts below the viewport.
		// Scroll the actual list before capturing its hover and click states.
		if size[1] == 520 {
			app.sidebarScroll().Y = 116
			w.Frame()
		}
		title, ok := w.Find("Unassigned notes chat")
		if !ok {
			t.Fatal("active row missing for hover capture")
		}
		w.Move(title.X+6, title.Y+title.H/2)
		w.Frame()
		saveSidebarShot(t, w, out, "sidebar-activity-hover", size[0], size[1])

		if err := w.Click("Unassigned notes chat"); err != nil {
			t.Fatal(err)
		}
		w.Frame()
		saveSidebarShot(t, w, out, "sidebar-activity-opened", size[0], size[1])

		if err := w.RightClick("Unassigned notes chat"); err != nil {
			t.Fatal(err)
		}
		if err := w.ChooseMenuItem("在工作空间中定位"); err != nil {
			t.Fatal(err)
		}
		w.Advance(300 * time.Millisecond)
		saveSidebarShot(t, w, out, "sidebar-workspace-located", size[0], size[1])

		app.openSameDirChat(f.session(t, "s:sub"))
		app.watching.Wait()
		w.Frame()
		saveSidebarShot(t, w, out, "sidebar-same-dir-newchat", size[0], size[1])
	}
}

func TestWorktreeIconWithoutSidebarPath(t *testing.T) {
	f := newSidebarActivityFixture(t)
	s := f.session(t, "s:wt")
	s.IsWorktree = true
	s.Workspace, s.WorkspaceID = "oneAgent", "ws-one"
	f.app.setSessions([]model.Session{s})
	w := newSidebarActivityTester(t, f.app, 1120, 760)
	if meta := f.app.homeRowMetas(f.app.homeSessions())[s.Key]; meta.label != "oneAgent" || strings.Contains(meta.tip, f.wt) {
		t.Fatalf("worktree label: %+v", meta)
	}
	for _, mode := range []string{"会话", "工作空间"} {
		if err := w.Click(mode); err != nil {
			t.Fatal(err)
		}
		w.Frame()
		if !strings.Contains(compactAccess(w, 300), "独立工作树") {
			t.Fatalf("missing worktree mark in %s: %s", mode, compactAccess(w, 300))
		}
	}
}
