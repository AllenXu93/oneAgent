package view

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/egoist/mygo/ui"
)

type settingsWrites struct {
	*gatewaySettingsSource
	updates      []source.RemoteSettingsChange
	beforeReturn func()
	steps        []string
	failAt       string
}

func (f *settingsWrites) SetRemoteSettings(_ context.Context, p source.RemoteSettingsChange) (source.RemoteSettings, error) {
	f.updates = append(f.updates, p)
	if f.beforeReturn != nil {
		f.beforeReturn()
	}
	return source.RemoteSettings{Enabled: p.Enabled, URL: p.URL, CA: p.CA, TokenSet: true}, nil
}

func TestGatewaySwitchPreservesPendingEdits(t *testing.T) {
	f := &settingsWrites{gatewaySettingsSource: &gatewaySettingsSource{fakeSource: newFakeSource(t)}}
	a := New(f)
	a.openSettings()
	s := a.settings
	s.tab = 2
	s.remote.CA = "/old.pem"
	s.remoteURL, s.remoteToken, s.remoteCA = "https://incomplete", "replacement", "/next.pem"
	w := ui.NewTester(a.View, 900, 680)
	w.Frame()
	sw, ok := w.AccessByRole(ui.RoleSwitch, "远程模式")
	if !ok {
		t.Fatal("no gateway switch")
	}
	w.ClickAt(sw.Bounds.X+sw.Bounds.W/2, sw.Bounds.Y+sw.Bounds.H/2)
	w.Frame()
	w.Frame()
	if len(f.updates) != 1 || f.updates[0] != (source.RemoteSettingsChange{URL: "https://gateway.test", CA: "/old.pem", Enabled: false}) {
		t.Fatalf("unexpected switch payload %+v", f.updates)
	}
	if s.remoteOn || !s.remoteDirty() || s.remoteSaved || s.remoteURL != "https://incomplete" || s.remoteToken != "replacement" || s.remoteCA != "/next.pem" {
		t.Fatal("toggling mode lost edits")
	}
	saveRenderIfRequested(t, w, "gateway-pending.png")
	f.beforeReturn = func() { s.remoteURL, s.remoteToken = "https://next", "another" }
	a.saveRemoteSettings()
	if s.remote.URL != "https://incomplete" || s.remoteURL != "https://next" || s.remoteToken != "another" || s.remoteSaved || !s.remoteDirty() {
		t.Fatal("save response overwrote new input")
	}
	f.beforeReturn = nil
	a.saveRemoteSettings()
	if !s.remoteSaved || s.remoteDirty() || s.remoteToken != "" {
		t.Fatal("successful save left pending changes")
	}
}

func (f *settingsWrites) step(step string) error {
	f.steps = append(f.steps, step)
	if f.failAt == step {
		f.failAt = ""
		return errors.New("offline")
	}
	return nil
}
func (f *settingsWrites) RenameWorkspace(_ context.Context, old, name string) error {
	return f.step(old + "->" + name)
}
func (f *settingsWrites) SaveWorkspaceDirectories(_ context.Context, req daemonapi.FleetWorkspaceDirectories) error {
	return f.step("dirs:" + req.Name)
}
func (f *settingsWrites) MergeWorkspaces(_ context.Context, _ []string, name string) (source.WorkspaceGroup, error) {
	return source.WorkspaceGroup{}, f.step("merge:" + name)
}

func TestWorkspaceContinueAfterPartialSave(t *testing.T) {
	for _, fail := range []string{"dirs:next", "merge:next"} {
		t.Run(fail, func(t *testing.T) {
			f := &settingsWrites{gatewaySettingsSource: &gatewaySettingsSource{fakeSource: newFakeSource(t)}, failAt: fail}
			a := New(f)
			a.openSettings()
			a.watching.Wait()
			a.openWorkspaceEdit(source.Workspace{Name: "old", GroupID: "group", Path: "/workspace"})
			s := a.settings
			s.wsEditName, s.wsEditMulti = "next", true
			a.saveWorkspaceEdit()
			a.watching.Wait()
			if s.wsEdit != "next" || !s.wsEditOpen || !s.wsRenamed || s.wsErr == "" || s.wsSaving {
				t.Fatal("lost progress", s.wsEdit, s.wsErr)
			}
			a.saveWorkspaceEdit()
			a.watching.Wait()
			want := []string{"old->next", "dirs:next", fail, "merge:next"}
			if !slices.Equal(f.steps, want) || s.wsEditOpen {
				t.Fatalf("steps %v, want %v", f.steps, want)
			}
		})
	}
}

func TestTimelineReturnAndFilterReset(t *testing.T) {
	src := newFakeSource(t)
	a := New(src)
	a.draft = "留在原会话"
	s := a.detail.Session
	w := ui.NewTester(a.View, 1120, 760)
	a.openRecap()
	a.watching.Wait()
	st := a.recap
	e := st.entries[0]
	st.workspace = "oneAgent"
	st.jumpPreset = "today"
	a.toggleRecapEntry(e)
	a.watching.Wait()
	w.Frame()
	if a.sessionRowSelected(&s) {
		t.Fatal("old session still selected")
	}
	a.enterRecapEntry(e)
	a.watching.Wait()
	w.Frame()
	w.Frame()
	// A page finishing during the detour can insert rows before the target.
	st.addEntries([]*recapEntry{{key: "earlier", started: e.started.Add(-time.Hour), session: e.session, user: "更早一轮"}})
	if err := w.Click("返回时间轴"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if a.recap != st || !st.expanded[e.key] || st.workspace != "oneAgent" || st.jumpPreset != "today" || st.enter != nil || !w.HasText(e.user) {
		t.Fatal("lost timeline snapshot", w.Texts())
	}
	a.openSession(s.Key)
	a.watching.Wait()
	a.homeMachine = "missing"
	a.windowChoice = "今天"
	a.query = "pricing"
	w.Frame()
	w.Frame()
	if err := w.Click("清除筛选"); err != nil {
		t.Fatal(err, w.Texts())
	}
	w.Frame()
	if a.homeMachine != "" || a.windowChoice != "" || a.query != "pricing" || a.draft != "留在原会话" || !w.HasText(s.Title) {
		t.Fatal(a.query, a.draft, w.Texts())
	}
}

func TestTerminalHideKeepsProcessAndOtherKind(t *testing.T) {
	f := newFakeSource(t)
	f.attachCmd = source.AttachCommand{Dir: t.TempDir(), Args: []string{"/bin/cat"}}
	a := New(f)
	defer a.closeTerminals()
	a.detail.Session.CWD = t.TempDir() + "/missing"
	a.openTerminal("attach")
	a.watching.Wait()
	key := a.selected
	original := a.terminals[key]
	if original.term == nil {
		t.Fatal(original.err)
	}
	process := original.term
	w := ui.NewTester(a.View, 1300, 830)
	w.Frame()
	clickAccess(t, w, "隐藏终端")
	w.Frame()
	if !original.hidden || original.term != process {
		t.Fatal("hiding closed the connection")
	}
	clickAccess(t, w, "显示接管 CLI")
	w.Frame()
	if original.hidden || a.terminals[key] != original {
		t.Fatal("resume opened a new process")
	}
	a.toggleSessionTerminal("shell")
	a.watching.Wait()
	shell := a.terminals[key]
	if shell == original || shell.other != original || shell.err == nil {
		t.Fatal("switching kind discarded the original terminal")
	}
	a.toggleSessionTerminal("attach")
	if a.terminals[key] != original || original.term != process {
		t.Fatal("switching restarted CLI")
	}
	a.closeTerminal(key)
	if a.terminals[key] != shell || !shell.hidden {
		t.Fatal("closing one terminal affected the other")
	}
}

func TestUsageLargeNumbersAndZero(t *testing.T) {
	a := New(newFakeSource(t))
	r := usageReport{Priced: true, Costly: true, Days: 7, Total: usageShare{CostUSD: 123456789.12, Calls: 1234567890123}}
	group := usageGroup{Model: "model", Machine: "production-remote-machine-long-name-002", Engine: "CLI", Project: "project", CostUSD: r.Total.CostUSD, Calls: r.Total.Calls}
	w := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Width(usageWidth(c)).Gap(12).Children(func() { a.usageKPIs(c, r); a.usageTable(c, r, []usageGroup{group}) })
	}, 760, 530)
	for _, width := range []int{760, 900, 1440} {
		w.SetSize(width, 530)
		w.Frame()
		w.Frame()
		for _, s := range []string{"$123,456,789.12", "1,234,567,890,123", "1,234,567,890,123 次调用"} {
			box, ok := w.Find(s)
			if !ok || box.X+box.W > float32(width) || box.W < 78 || box.H > 25 {
				t.Fatalf("width %d, %s: %+v", width, s, box)
			}
		}
		saveRenderIfRequested(t, w, fmt.Sprintf("usage-%d.png", width))
	}
	if err := w.Click("1,234,567,890,123"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if w.Clipboard() != "1234567890123" {
		t.Fatalf("copied count = %q", w.Clipboard())
	}
	r.Costly, r.Total.CostUSD = false, 0
	w.Frame()
	if w.HasText("未定价") || !w.HasText(usd(0)) {
		t.Fatal("priced zero hidden")
	}
	r.Priced = false
	w.Frame()
	if !w.HasText("未定价") {
		t.Fatal("missing rate shown as zero")
	}
}

func TestKeyboardNewChatModelAndReturn(t *testing.T) {
	a := New(layoutFakeSource(t))
	w := ui.NewTester(a.View, 1120, 760)
	w.Frame()
	w.Key(ui.Cmd, ui.KeyN)
	w.Frame()
	if a.newChat == nil {
		t.Fatal("new conversation shortcut")
	}
	w.Type("保留输入")
	w.Frame()
	w.Key(ui.Cmd|ui.Shift, ui.KeyM)
	w.Frame()
	w.Frame()
	if a.pickOpen != "new-model" {
		t.Fatal("model menu", a.pickOpen)
	}
	w.Type("sonnet")
	w.Frame()
	w.Key(0, ui.KeyEnter)
	w.Frame()
	w.Frame()
	if a.pickOpen != "" || a.newChat.Model != "claude-sonnet-5" || a.newChat.Draft != "保留输入" {
		t.Fatal(a.pickOpen, a.newChat.Model, a.newChat.Draft)
	}
	focused := false
	for _, node := range w.AccessAll() {
		if node.Focused && (node.Role == ui.RoleTextField || node.Role == ui.RoleButton) {
			focused = true
		}
	}
	if !focused {
		t.Error("picker closed without returning keyboard focus")
	}
	w.Key(0, ui.KeyEscape)
	w.Frame()
	if a.newChat != nil || len(a.newDrafts) != 1 {
		t.Fatal("Esc did not keep draft")
	}
}

func TestQuotaOfflineSelectedMachineCanReturn(t *testing.T) {
	a := New(newFakeSource(t))
	machine := "production-remote-account-very-long-name-002"
	a.settings = &settingsState{quotaMachine: machine, machines: []model.Machine{{Name: machine, Online: false}}}
	w := ui.NewTester(a.settingsQuotaOverview, 560, 580)
	w.Frame()
	a.watching.Wait()
	w.Frame()
	if err := w.Click(machine); err != nil {
		t.Fatal(err, w.Texts())
	}
	w.Frame()
	clickAccess(t, w, "本机")
	a.watching.Wait()
	if a.settings.quotaMachine != "" {
		t.Fatal("stuck on offline machine")
	}
}

func TestKeyboardStopPreservesNextDraft(t *testing.T) {
	f := newFakeSource(t)
	a := New(f)
	a.detail = &model.Detail{Session: f.rows[0], Turns: []*model.Turn{{ID: "current", Status: "running"}}}
	a.details[a.selected] = a.detail
	delete(a.liveTurns, a.selected)
	a.draft = "下一条"
	w := ui.NewTester(a.View, 900, 600)
	w.Frame()
	for _, name := range []string{"停止本轮", "排队", "添加附件"} {
		node, ok := w.AccessByRole(ui.RoleButton, name)
		if !ok || !node.Focusable {
			t.Fatal("not keyboard accessible", name)
		}
	}
	if a.runningTurnID(a.selected) != "current" {
		t.Fatal("no live turn in test")
	}
	w.Key(ui.Cmd, ui.KeyPeriod)
	w.Frame()
	a.watching.Wait()
	if !slices.Equal(f.cancels, []string{"current"}) || a.draft != "下一条" {
		t.Fatal(f.cancels, a.draft, a.sendErr, a.receipt)
	}
}
