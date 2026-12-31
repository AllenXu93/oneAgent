package view

import (
	"context"
	"fmt"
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
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/egoist/mygo/ui"
)

// sidebarRegressionSource records the requests the window actually hands to
// NewSession and lets a test hold one open so the optimistic shell row stays
// on screen. Follow answers immediately so the post-send watcher does not wait
// on the fake source's polling interval.
type sidebarRegressionSource struct {
	*sidebarActivitySource
	mu      sync.Mutex
	newReqs []source.NewSessionRequest
	hold    chan struct{}
}

func (s *sidebarRegressionSource) NewSession(ctx context.Context, req source.NewSessionRequest) (source.SendResult, error) {
	s.mu.Lock()
	s.newReqs = append(s.newReqs, req)
	hold := s.hold
	s.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return source.SendResult{}, ctx.Err()
		}
	}
	return s.sidebarActivitySource.NewSession(ctx, req)
}

func (s *sidebarRegressionSource) Follow(context.Context, string, func(bool, []engine.Event)) error {
	return nil
}

func (s *sidebarRegressionSource) newSessionRequests() []source.NewSessionRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]source.NewSessionRequest(nil), s.newReqs...)
}

func (s *sidebarRegressionSource) holdNewSessions(hold chan struct{}) {
	s.mu.Lock()
	s.hold = hold
	s.mu.Unlock()
}

// newSidebarRegressionFixture reuses sidebar_activity_test.go's rows, local
// directories and workspace registry, with a source that records NewSession.
func newSidebarRegressionFixture(t *testing.T, setup ...func(*sidebarActivityFixture)) (*sidebarActivityFixture, *sidebarRegressionSource, *App) {
	t.Helper()
	f := newSidebarActivityFixture(t)
	for _, fn := range setup {
		fn(f)
	}
	src := &sidebarRegressionSource{sidebarActivitySource: f.src}
	app := New(src)
	app.watching.Wait()
	f.app = app
	return f, src, app
}

func hoverSidebarAction(t *testing.T, w *ui.Tester, title, tooltip string) ui.Rect {
	t.Helper()
	r, ok := w.Find(title)
	if !ok {
		t.Fatalf("sidebar row %q missing: %v", title, w.Texts())
	}
	w.Move(r.X+6, r.Y+r.H/2)
	w.Frame()
	slot, ok := sidebarRightSlot(t, w, title, tooltip)
	if !ok {
		t.Fatalf("hovering %q did not reveal %q: %s", title, tooltip, compactAccess(w, testSidebarWidth))
	}
	return slot
}

func visibleSidebarTitle(w *ui.Tester, title string) (ui.Rect, bool) {
	r, ok := w.Find(title)
	if !ok || r.W <= 0 || r.H <= 0 {
		return r, false
	}
	if r.X < 0 || r.X >= testSidebarWidth || r.Y < 0 || r.Y+r.H > 800 {
		return r, false
	}
	return r, true
}

// rightMessageBody bounds a piece of conversation text drawn to the right of
// the sidebar, excluding the pane header's heading so a matching row title or
// header title cannot stand in for the rendered message body.
func rightMessageBody(w *ui.Tester, text string) (ui.Rect, bool) {
	for _, info := range w.AccessAll() {
		if info.Role == ui.RoleHeading || info.Bounds.W <= 0 || info.Bounds.H <= 0 {
			continue
		}
		if info.Bounds.X < testSidebarWidth {
			continue
		}
		if info.Name == text || strings.Contains(info.Name, text) {
			return info.Bounds, true
		}
	}
	return ui.Rect{}, false
}

func waitSidebarTitleVisible(t *testing.T, w *ui.Tester, title string) {
	t.Helper()
	for i := 0; i < 30; i++ {
		w.Advance(50 * time.Millisecond)
		w.Frame()
		if _, ok := visibleSidebarTitle(w, title); ok {
			return
		}
	}
	t.Fatalf("sidebar row %q did not become visible: %v", title, w.Texts())
}

func typeAndSendNewChat(t *testing.T, w *ui.Tester, text string) {
	t.Helper()
	ta, ok := w.AccessByRole(ui.RoleTextField, "")
	if !ok {
		t.Fatalf("new-chat text field missing: %v", w.Texts())
	}
	w.ClickAt(ta.Bounds.X+20, ta.Bounds.Y+ta.Bounds.H/2)
	w.Frame()
	w.Type(text)
	w.Frame()
	if err := w.Click("创建并发送"); err != nil {
		t.Fatalf("click 创建并发送: %v", err)
	}
	w.Frame()
}

func TestSidebarRegressionSameDirFirstSendKeepsRealDir(t *testing.T) {
	cases := []struct {
		name  string
		key   string
		title string
		dir   func(*sidebarActivityFixture) string
	}{
		{"workspace root", "s:root", "Running root chat", func(f *sidebarActivityFixture) string { return f.wsDir }},
		{"subdirectory", "s:sub", "Active subdir chat", func(f *sidebarActivityFixture) string { return f.sub }},
		{"worktree", "s:wt", "Worktree chat", func(f *sidebarActivityFixture) string { return f.wt }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, src, app := newSidebarRegressionFixture(t)
			w := newSidebarActivityTester(t, app, 1200, 800)
			w.Frame()

			slot := hoverSidebarAction(t, w, tc.title, "在同目录新建对话")
			w.ClickAt(slot.X+slot.W/2, slot.Y+slot.H/2)
			w.Frame()
			if app.newChat == nil {
				t.Fatalf("hover ＋ on %s did not open a new conversation", tc.key)
			}
			wantDir := tc.dir(f)
			if app.newChat.Dir != wantDir {
				t.Fatalf("new-chat dir = %q, want %q", app.newChat.Dir, wantDir)
			}
			if !app.newChat.sameDir {
				t.Fatalf("hover ＋ on %s did not mark a same-directory conversation", tc.key)
			}

			typeAndSendNewChat(t, w, "同目录首发")
			app.watching.Wait()

			reqs := src.newSessionRequests()
			if len(reqs) != 1 {
				t.Fatalf("NewSession requests = %d, want 1", len(reqs))
			}
			req := reqs[0]
			if req.Dir != wantDir || req.Machine != "" || req.Workspace != "" ||
				req.CreateWorkspace != "" || req.Worktree != "" {
				t.Fatalf("same-dir request rewrote destination: %+v", req)
			}
			if req.Text != "同目录首发" {
				t.Fatalf("first message = %q, want %q", req.Text, "同目录首发")
			}
		})
	}
}

func TestSidebarRegressionRemoteShellPlusStaysRemote(t *testing.T) {
	f, src, app := newSidebarRegressionFixture(t, func(f *sidebarActivityFixture) {
		f.src.engineCatalog = append(f.src.engineCatalog, source.EngineInfo{
			ID: "agy", Name: "Agy", Installed: true,
			Models: []string{"agy-1"}, DefaultModel: "agy-1",
		})
	})
	hold := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(hold) }) }
	defer func() {
		release()
		app.watching.Wait()
	}()

	w := newSidebarActivityTester(t, app, 1200, 800)
	w.Frame()
	slot := hoverSidebarAction(t, w, "Remote docs chat", "在同目录新建对话")
	w.ClickAt(slot.X+slot.W/2, slot.Y+slot.H/2)
	w.Frame()
	if app.newChat == nil || app.newChat.Machine != "linuxbox" || app.newChat.Dir != "/srv/docs" {
		t.Fatalf("remote same-dir new chat = %+v", app.newChat)
	}

	src.holdNewSessions(hold)
	typeAndSendNewChat(t, w, "远端首发")
	w.Frame()
	if len(app.shells) != 1 {
		t.Fatalf("shell rows = %d, want the remote temporary session before it starts", len(app.shells))
	}
	sh := app.shells[0]
	if !sh.Session.Remote || sh.Session.Machine != "linuxbox" || sh.Session.CWD != "/srv/docs" {
		t.Fatalf("temporary remote session = %+v", sh.Session)
	}
	reqs := src.newSessionRequests()
	if len(reqs) != 1 || reqs[0].Dir != "/srv/docs" || reqs[0].Machine != "linuxbox" ||
		reqs[0].Workspace != "" || reqs[0].CreateWorkspace != "" || reqs[0].Worktree != "" {
		t.Fatalf("remote same-dir first request = %+v", reqs)
	}

	// Clicking ＋ on the optimistic remote row must keep its remote machine.
	slot = hoverSidebarAction(t, w, sh.Session.Title, "在同目录新建对话")
	w.ClickAt(slot.X+slot.W/2, slot.Y+slot.H/2)
	w.Frame()
	if app.newChat == nil {
		t.Fatal("clicking ＋ on the remote temporary row did not open a new conversation")
	}
	if app.newChat.Machine != "linuxbox" || app.newChat.Dir != "/srv/docs" || app.newChat.Workspace != noWorkspace {
		t.Fatalf("＋ on remote temporary row = %+v", app.newChat)
	}
	release()
	app.watching.Wait()
	_ = f
}

func TestSidebarRegressionRecipientSwitchPreservesDraftsAndAttachments(t *testing.T) {
	f, src, app := newSidebarRegressionFixture(t, func(f *sidebarActivityFixture) {
		f.src.mu.Lock()
		for i := range f.src.rows {
			switch f.src.rows[i].Key {
			case "s:root":
				f.src.rows[i].NativeID = "native-root"
			case "s:sub":
				f.src.rows[i].NativeID = "native-sub"
			case "s:override":
				f.src.rows[i].NativeID = "native-override"
			}
		}
		f.src.mu.Unlock()
	})
	a := f.session(t, "s:sub")      // recipient A, claude
	b := f.session(t, "s:override") // recipient B, claude, same CWD
	root := f.session(t, "s:root")  // task source
	rootRef := reviewRef(root, root.NativeID)
	app.reviews.tasks = []handoff.Task{
		{
			Record: handoff.Record{ID: "task-a", Source: rootRef,
				Request: handoff.Request{Machine: a.Machine, Engine: a.Engine}},
			Child: &handoff.Child{NativeID: a.NativeID},
		},
		{
			Record: handoff.Record{ID: "task-b", Source: rootRef,
				Request: handoff.Request{Machine: b.Machine, Engine: b.Engine}},
			Child: &handoff.Child{NativeID: b.NativeID},
		},
	}
	app.invalidate()

	attA := filepath.Join(f.sub, "draft-a.txt")
	attB := filepath.Join(f.sub, "draft-b.txt")
	for path, body := range map[string]string{attA: "a", attB: "b"} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const (
		draftA = "A 的未发送草稿"
		draftB = "B 的未发送草稿"
	)
	app.drafts[b.Key] = draftB
	app.attachmentDrafts[b.Key] = []string{attB}

	app.loadEngines()
	app.openSession(a.Key)
	w := newSidebarActivityTester(t, app, 1400, 900)
	app.reviews.draftOwner = ""
	app.draft = draftA
	app.attachments = []string{attA}
	w.Frame()

	// Switch the related recipient A -> B through the composer's recipient
	// picker. The unsent composer text still belongs to A.
	chipA := "发给 " + reviewRecipientLabel(a)
	if err := w.Click(chipA); err != nil {
		t.Fatalf("open recipient picker %q: %v", chipA, err)
	}
	w.Frame()
	switchToB := "续聊 " + reviewRecipientLabel(b)
	if err := w.Click(switchToB); err != nil {
		t.Fatalf("switch recipient to B %q: %v", switchToB, err)
	}
	w.Frame()
	if app.selected != b.Key || app.reviews.draftOwner != a.Key ||
		app.draft != draftA || !slices.Equal(app.attachments, []string{attA}) {
		t.Fatalf("after A→B switch: selected=%q draftOwner=%q draft=%q att=%v",
			app.selected, app.reviews.draftOwner, app.draft, app.attachments)
	}

	// Open a same-directory conversation from B and send its first message.
	slot := hoverSidebarAction(t, w, b.Title, "在同目录新建对话")
	w.ClickAt(slot.X+slot.W/2, slot.Y+slot.H/2)
	w.Frame()
	if app.newChat == nil || app.newChat.Dir != f.sub || !app.newChat.sameDir {
		t.Fatalf("same-dir chat from B = %+v", app.newChat)
	}
	if app.newChat.Draft != "" || len(app.newChat.Attachments) != 0 {
		t.Fatalf("same-dir new chat inherited draft/attachments: %+v", app.newChat)
	}

	// Hold the source's answer so the optimistic shell stays on screen: the
	// transition after the send is then the synchronous UI state, not a race
	// with the source finishing in the background.
	hold := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(hold) }) }
	defer func() {
		release()
		app.watching.Wait()
	}()
	src.holdNewSessions(hold)
	typeAndSendNewChat(t, w, "首发消息")

	// Sending from B's same-directory conversation opens the new session
	// directly: the old task overview must be gone and the right pane must
	// draw the first message without another click.
	if app.reviews.overview.NativeID != "" {
		t.Fatalf("old task overview remained selected after sending: %+v", app.reviews.overview)
	}
	if w.HasText("任务总览") {
		t.Fatal("old task overview stayed on screen after sending")
	}
	if _, ok := rightMessageBody(w, "首发消息"); !ok {
		t.Fatalf("right pane did not render the new session's first message: %v", w.Texts())
	}
	release()
	app.watching.Wait()

	reqs := src.newSessionRequests()
	if len(reqs) != 1 || reqs[0].Dir != f.sub || reqs[0].Text != "首发消息" {
		t.Fatalf("same-dir first send = %+v", reqs)
	}
	if app.drafts[a.Key] != draftA || !slices.Equal(app.attachmentDrafts[a.Key], []string{attA}) {
		t.Fatalf("A's draft/attachments lost: drafts=%q attachments=%v", app.drafts[a.Key], app.attachmentDrafts[a.Key])
	}
	if app.drafts[b.Key] != draftB || !slices.Equal(app.attachmentDrafts[b.Key], []string{attB}) {
		t.Fatalf("B's draft/attachments overwritten: drafts=%q attachments=%v", app.drafts[b.Key], app.attachmentDrafts[b.Key])
	}

	app.openSession(a.Key)
	if app.draft != draftA || !slices.Equal(app.attachments, []string{attA}) {
		t.Fatalf("reopening A restored draft=%q attachments=%v", app.draft, app.attachments)
	}
	app.openSession(b.Key)
	if app.draft != draftB || !slices.Equal(app.attachments, []string{attB}) {
		t.Fatalf("reopening B restored draft=%q attachments=%v", app.draft, app.attachments)
	}
}

func TestSidebarRegressionLocateFromTopBarExpandsHiddenSidebar(t *testing.T) {
	f, _, app := newSidebarRegressionFixture(t)
	s := f.session(t, "s:notes")
	app.openSession(s.Key)
	w := newSidebarActivityTester(t, app, 1200, 800)
	w.Frame()
	if err := w.Click("收起侧边栏"); err != nil {
		t.Fatalf("collapse sidebar: %v", err)
	}
	w.Frame()
	if !app.sidebarCollapsed {
		t.Fatal("sidebar did not collapse")
	}
	if _, ok := w.Access("展开侧边栏"); !ok {
		t.Fatal("collapsed window has no expand-sidebar control")
	}

	prefix := sessionPrefix(s)
	var chip ui.Rect
	found := false
	for _, info := range w.AccessAll() {
		if info.Name == prefix && info.Bounds.W > 0 && info.Bounds.H > 0 && info.Bounds.H <= 24 {
			chip, found = info.Bounds, true
			break
		}
	}
	if !found {
		t.Fatalf("header directory trigger %q missing while sidebar hidden: %v", prefix, w.Texts())
	}
	w.ClickAt(chip.X+chip.W/2, chip.Y+chip.H/2)
	w.Advance(200 * time.Millisecond)
	w.Frame()
	if menu := w.Menu(); !slices.Contains(menu, "在工作空间中定位") {
		t.Fatalf("header directory menu = %v", menu)
	}
	if err := w.ChooseMenuItem("在工作空间中定位"); err != nil {
		t.Fatalf("locate from header menu: %v", err)
	}
	w.Frame()
	if app.sidebarCollapsed {
		t.Fatal("locating from the top bar left the sidebar collapsed")
	}
	if app.mode != int(tree.ByWorkspace) || app.locateKey != s.Key {
		t.Fatalf("after locate: mode=%d locateKey=%q, want workspace and %q", app.mode, app.locateKey, s.Key)
	}
	waitSidebarTitleVisible(t, w, s.Title)
}

func TestSidebarRegressionLocateExpandsCollapsedRelatedGroup(t *testing.T) {
	f, _, app := newSidebarRegressionFixture(t, func(f *sidebarActivityFixture) {
		now := time.Now().Truncate(time.Second)
		f.src.mu.Lock()
		f.src.rows = append(f.src.rows,
			model.Session{
				Key: "s:rel-src", Engine: "claude", NativeID: "rel-src-native",
				Title: "关联任务源", CWD: f.wsDir, Workspace: "oneAgent", WorkspaceID: "ws-one",
				Machine: "macbook", Status: "completed", Updated: now.Add(-10 * time.Second),
			},
			model.Session{
				Key: "s:rel-child", Engine: "claude", NativeID: "rel-child-native",
				Title: "关联子会话", CWD: f.wsDir, Workspace: "oneAgent", WorkspaceID: "ws-one",
				Machine: "macbook", Status: "completed", Updated: now.Add(-20 * time.Second),
			},
		)
		f.src.mu.Unlock()
	})
	relSrc := f.session(t, "s:rel-src")
	relChild := f.session(t, "s:rel-child")
	ref := reviewRef(relSrc, relSrc.NativeID)
	app.reviews.tasks = []handoff.Task{{
		Record: handoff.Record{ID: "rel-task", Source: ref,
			Request: handoff.Request{Machine: relChild.Machine, Engine: relChild.Engine}},
		Child: &handoff.Child{NativeID: relChild.NativeID},
	}}
	app.invalidate()
	app.openSession(relChild.Key)

	w := newSidebarActivityTester(t, app, 1200, 800)
	if err := w.Click("工作空间"); err != nil {
		t.Fatalf("open workspace tree: %v", err)
	}
	w.Frame()
	waitSidebarTitleVisible(t, w, relChild.Title)

	// Fold the related group with its own chevron.
	title, ok := w.Find(relSrc.Title)
	if !ok || title.W <= 0 || title.H <= 0 {
		t.Fatalf("related task row %q missing: %v", relSrc.Title, w.Texts())
	}
	w.ClickAt(title.X-14, title.Y+title.H/2)
	w.Frame()
	taskKey := "handoff:" + ref.String()
	if expanded, touched := app.expanded[taskKey]; !touched || expanded {
		t.Fatalf("collapsing related task key %q: expanded=%v touched=%v", taskKey, expanded, touched)
	}
	if r, visible := visibleSidebarTitle(w, relChild.Title); visible {
		t.Fatalf("related group child stayed visible after folding: %+v; title=%+v texts=%v", r, title, w.Texts())
	}

	// Locate the child from the detail header's directory menu.
	prefix := sessionPrefix(relChild)
	var chip ui.Rect
	found := false
	for _, info := range w.AccessAll() {
		if info.Name == prefix && info.Bounds.X >= testSidebarWidth && info.Bounds.W > 0 && info.Bounds.H <= 24 {
			chip, found = info.Bounds, true
			break
		}
	}
	if !found {
		t.Fatalf("header directory trigger %q missing: %v", prefix, w.Texts())
	}
	w.ClickAt(chip.X+chip.W/2, chip.Y+chip.H/2)
	w.Advance(200 * time.Millisecond)
	w.Frame()
	if menu := w.Menu(); !slices.Contains(menu, "在工作空间中定位") {
		t.Fatalf("header directory menu = %v", menu)
	}
	if err := w.ChooseMenuItem("在工作空间中定位"); err != nil {
		t.Fatalf("locate inside folded related group: %v", err)
	}
	w.Frame()
	if app.mode != int(tree.ByWorkspace) || app.locateKey != relChild.Key {
		t.Fatalf("after locate: mode=%d locateKey=%q, want workspace and %q", app.mode, app.locateKey, relChild.Key)
	}
	if expanded, touched := app.expanded[taskKey]; !touched || !expanded {
		t.Fatalf("locating inside folded related group left %q closed: expanded=%v touched=%v", taskKey, expanded, touched)
	}
	waitSidebarTitleVisible(t, w, relChild.Title)
}

func TestSidebarRegressionLocateReleasesRowsBeyondVisibleSessions(t *testing.T) {
	f, _, app := newSidebarRegressionFixture(t, func(f *sidebarActivityFixture) {
		now := time.Now()
		f.src.mu.Lock()
		for i := 0; i < 7; i++ {
			f.src.rows = append(f.src.rows, model.Session{
				Key: fmt.Sprintf("s:deep:%d", i), Engine: "claude",
				Title: fmt.Sprintf("Deep session %d", i),
				CWD:   f.sub, Workspace: "oneAgent", WorkspaceID: "ws-one", Machine: "macbook",
				Status: "completed", Updated: now.Add(-time.Duration(i+10) * time.Minute),
			})
		}
		f.src.mu.Unlock()
	})
	target := f.session(t, "s:deep:6")
	app.openSession(target.Key)
	w := newSidebarActivityTester(t, app, 1200, 800)
	w.Frame()

	prefix := sessionPrefix(target)
	var chip ui.Rect
	found := false
	for _, info := range w.AccessAll() {
		if info.Name == prefix && info.Bounds.X >= testSidebarWidth && info.Bounds.W > 0 && info.Bounds.H <= 24 {
			chip, found = info.Bounds, true
			break
		}
	}
	if !found {
		t.Fatalf("header directory trigger %q missing: %v", prefix, w.Texts())
	}
	w.ClickAt(chip.X+chip.W/2, chip.Y+chip.H/2)
	w.Advance(200 * time.Millisecond)
	w.Frame()
	if menu := w.Menu(); !slices.Contains(menu, "在工作空间中定位") {
		t.Fatalf("header directory menu = %v", menu)
	}
	if err := w.ChooseMenuItem("在工作空间中定位"); err != nil {
		t.Fatalf("locate beyond VisibleSessions: %v", err)
	}
	w.Frame()
	if app.mode != int(tree.ByWorkspace) || app.locateKey != target.Key {
		t.Fatalf("after locate: mode=%d locateKey=%q", app.mode, app.locateKey)
	}
	released := false
	for key, all := range app.showAll {
		if all && strings.Contains(key, "ws-one") {
			released = true
			break
		}
	}
	if !released {
		t.Fatalf("locating a row past %d sessions did not release its branch: %+v", tree.VisibleSessions, app.showAll)
	}
	waitSidebarTitleVisible(t, w, target.Title)
}

func TestSidebarRegressionTimelineCmdShortcutReturnsSameMode(t *testing.T) {
	_, _, app := newSidebarRegressionFixture(t)
	w := newSidebarActivityTester(t, app, 1200, 800)
	if app.mode != modeHome {
		t.Fatalf("initial mode = %d, want active sessions", app.mode)
	}
	if err := w.Click("时间轴"); err != nil {
		t.Fatalf("open timeline: %v", err)
	}
	w.Frame()
	if app.recap == nil {
		t.Fatal("timeline did not open")
	}
	w.Key(ui.Cmd, ui.Key1)
	w.Frame()
	if app.recap != nil {
		t.Fatal("Cmd+1 on the timeline in active-sessions mode did not return to the conversation")
	}
	if app.mode != modeHome || app.selected == "" || app.detail == nil {
		t.Fatalf("after Cmd+1: mode=%d selected=%q detail=%v", app.mode, app.selected, app.detail != nil)
	}

	if err := w.Click("工作空间"); err != nil {
		t.Fatalf("switch to workspace mode: %v", err)
	}
	w.Frame()
	if err := w.Click("时间轴"); err != nil {
		t.Fatalf("reopen timeline in workspace mode: %v", err)
	}
	w.Frame()
	if app.recap == nil {
		t.Fatal("timeline did not open in workspace mode")
	}
	w.Key(ui.Cmd, ui.Key2)
	w.Frame()
	if app.recap != nil {
		t.Fatal("Cmd+2 on the timeline in workspace mode did not return to the conversation")
	}
	if app.mode != int(tree.ByWorkspace) || app.selected == "" || app.detail == nil {
		t.Fatalf("after Cmd+2: mode=%d selected=%q detail=%v", app.mode, app.selected, app.detail != nil)
	}
}

func TestSidebarRegressionHoverMoreMenuSurvivesPointerIntoMenu(t *testing.T) {
	_, src, app := newSidebarRegressionFixture(t)
	w := newSidebarActivityTester(t, app, 1200, 800)
	const (
		title = "Unassigned notes chat"
		key   = "s:notes"
	)
	before := app.selected
	slot := hoverSidebarAction(t, w, title, "更多操作")
	w.ClickAt(slot.X+slot.W/2, slot.Y+slot.H/2)
	w.Frame()
	if menu := w.Menu(); !slices.Contains(menu, "关注") || !slices.Contains(menu, "重命名…") {
		t.Fatalf("hover ··· menu = %v", menu)
	}
	if app.selected != before {
		t.Fatalf("opening row menu changed selection to %q", app.selected)
	}
	item, ok := w.Find("关注")
	if !ok || item.W <= 0 || item.H <= 0 {
		t.Fatalf("menu item 关注 not drawn: %v", w.Texts())
	}
	// Move the real pointer off the row and into the menu item.
	w.Move(item.X+item.W/2, item.Y+item.H/2)
	w.Frame()
	if menu := w.Menu(); !slices.Contains(menu, "关注") {
		t.Fatalf("moving pointer into the menu closed or changed it: %v", menu)
	}
	item, ok = w.Find("关注")
	if !ok || item.W <= 0 || item.H <= 0 {
		t.Fatalf("menu item 关注 disappeared after pointer move: %v", w.Texts())
	}
	w.ClickAt(item.X+item.W/2, item.Y+item.H/2)
	w.Frame()
	if menu := w.Menu(); slices.Contains(menu, "关注") {
		t.Fatalf("clicking 关注 left the menu open: %v", menu)
	}
	deadline := time.Now().Add(time.Second)
	for {
		src.mu.Lock()
		followed := slices.Clone(src.followed)
		src.mu.Unlock()
		if slices.Contains(followed, key) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("clicking 关注 in the moved-to menu did not run the action: followed=%v", followed)
		}
		w.Advance(25 * time.Millisecond)
		w.Frame()
	}
}
