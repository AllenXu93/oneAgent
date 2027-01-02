package view

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/present"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

func TestTerminalPanelUsesTheOpenSessionsDirectory(t *testing.T) {
	app := New(newFakeSource(t))
	cwd := filepath.Join(t.TempDir(), "missing-worktree")
	app.detail.Session.CWD = cwd
	window := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() {
			app.terminalPanel(c)
		})
	}, 680, 520)
	app.toggleTerminal()
	app.watching.Wait()
	window.Frame()
	pane := app.terminals[app.selected]
	if pane == nil || pane.cwd != cwd || pane.attach {
		t.Fatalf("terminal pane = %+v, want a directory shell in the selected session's directory", pane)
	}
	if pane.err == nil || pane.term != nil {
		t.Fatal("a missing working directory must not open a shell in another directory")
	}
	clickAccess(t, window, "关闭终端")
	window.Frame()
	if app.terminals[app.selected] != nil {
		t.Fatal("terminal panel stayed open")
	}
}

// The pane's other kind: the session's own CLI attached to the conversation.
func TestTerminalPanelAttachesTheSessionsCLI(t *testing.T) {
	src := newFakeSource(t)
	src.attachCmd = source.AttachCommand{Dir: t.TempDir(), Args: []string{"/bin/cat"}}
	app := New(src)
	window := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() {
			app.terminalPanel(c)
		})
	}, 680, 520)
	app.openTerminal("attach")
	app.watching.Wait()
	window.Frame()
	pane := app.terminals[app.selected]
	if pane == nil || !pane.attach || pane.err != nil || pane.term == nil {
		t.Fatalf("attach terminal = %+v, want a running attached CLI", pane)
	}
	defer app.closeTerminals()
	window.Frame()
	clickAccess(t, window, "在外部终端打开")
	app.watching.Wait()
	if src.attachKey != app.selected {
		t.Fatal("opening externally did not hand the session to the source's attach")
	}
}

// A copy control confirms its click: the mark flips to the check for the
// flash window and returns to normal after it.
func TestCopyFlashConfirmsTheCopy(t *testing.T) {
	app := New(newFakeSource(t))
	app.flashCopied("text")
	if !app.isCopied("text") {
		t.Fatal("a fresh copy did not show its confirmation")
	}
	app.copied["text"] = time.Now().Add(-2 * copiedFlash)
	if app.isCopied("text") {
		t.Fatal("the confirmation outlived its flash")
	}
}

func TestSessionDetailsExposeCopyID(t *testing.T) {
	for _, tc := range []struct {
		name string
		row  model.Session
		want string
	}{
		{name: "native", row: model.Session{NativeID: "native-id", ManagedID: "managed-id"}, want: "native-id"},
		{name: "managed only", row: model.Session{ManagedID: "managed-id"}, want: "managed-id"},
		{name: "no ID", row: model.Session{Key: "internal-key"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := sessionCopyID(tc.row); got != tc.want {
				t.Fatalf("sessionCopyID = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSessionHeaderShowsDirectoryAndBranch(t *testing.T) {
	app := New(newFakeSource(t))
	const cwd, branch = "/workspace/projects/kubernetes", "feature/k8s-regression-develop"
	app.detail.Session.CWD = cwd
	app.detail.Session.Workspace = "kubernetes"
	app.detail.Session.Machine = "local-test"
	app.composerGit = &composerGit{dir: cwd, branch: branch}

	// The one-line header carries the workspace and the branch; the full
	// path waits in the detail section the ⓘ unfolds.
	app.sidebarCollapsed = true // the tester draws the header alone
	header := ui.NewTester(app.header, 900, 200)
	header.Frame()
	if !header.HasText("kubernetes") || !header.HasText(branch) {
		t.Fatalf("header should show workspace and branch: %v", header.Texts())
	}
	if header.HasText(cwd) {
		t.Fatal("the full path belongs to the folded detail section")
	}

	app.headerDetail = true
	header.Frame()
	if !header.HasText(cwd) {
		t.Fatalf("the unfolded detail should show the full path: %v", header.Texts())
	}
	app.headerDetail = false

	composer := ui.NewTester(app.composer, 650, 260)
	composer.Frame()
	if composer.HasText(cwd) || composer.HasText(branch) {
		t.Fatal("the composer should not repeat session location")
	}

	// Narrow headers keep the branch in details, on a single line.
	app.headerDetail = true
	short := ui.NewTester(app.header, 410, 260)
	short.Frame()
	shortHeight := float32(0)
	if r, ok := short.Find(branch); ok {
		shortHeight = r.H
	}
	longBranch := branch + "-" + strings.Repeat("long-topic-", 8) + "end"
	app.composerGit.branch = longBranch
	narrow := ui.NewTester(app.header, 410, 260)
	narrow.Frame()
	git, hasGit := narrow.Find(longBranch)
	if !hasGit || git.H > shortHeight+0.5 {
		t.Fatalf("a long branch should truncate on one line, not wrap: %+v vs height %v", git, shortHeight)
	}
}

func TestCodexLiveStepsBetweenReplies(t *testing.T) {
	app := New(newFakeSource(t))
	s := model.Session{Engine: "codex", Status: "in_progress", Key: "codex:live"}
	events := []engine.Event{
		{Type: engine.TypeUser, Text: "开始"},
		{Type: engine.TypeAssistant, Text: "第一轮"},
		{Type: engine.TypeToolUse, Tool: "exec", CallID: "a", Summary: "第一条"},
		{Type: engine.TypeToolResult, CallID: "a"},
		{Type: engine.TypeToolUse, Tool: "wait", CallID: "b"},
		{Type: engine.TypeToolResult, CallID: "b"},
		{Type: engine.TypeToolUse, Tool: "exec_command", CallID: "c", Summary: "第二条"},
		{Type: engine.TypeToolResult, CallID: "c"},
		{Type: engine.TypeAssistant, Text: "第二轮"},
		{Type: engine.TypeToolUse, Tool: "commandExecution", CallID: "d", Summary: "第三条"},
	}
	reload := func() {
		for i := range events {
			events[i].Turn = 1
			events[i].TurnID = "turn_live_commands"
		}
		next := present.Detail(s, events)
		preserveOpen(app.detail, next)
		app.detail = next
	}
	reload()
	window := ui.NewTester(func(c *ui.Context) {
		app.turn(c, transcriptView{detail: app.detail, md: &app.md}, app.detail.Turns[0])
	}, 840, 740)
	window.Frame()
	var y float32
	for _, text := range []string{"第一轮", "已运行 2 条命令", "第二轮", "正在执行 1 条命令"} {
		r, ok := window.Find(text)
		if !ok || r.Y <= y {
			t.Fatalf("missing or out of order %q in %v", text, window.Texts())
		}
		y = r.Y
	}
	if window.HasText("正在思考") || window.HasText("正在执行…") {
		t.Fatal(window.Texts())
	}
	clickAccess(t, window, "已运行 2 条命令")
	events = append(events, engine.Event{Type: engine.TypeToolResult, CallID: "d", IsError: true})
	reload()
	window.Frame()
	if !window.HasText("第一条") || window.HasText("第三条") || !window.HasText("已运行 1 条命令") ||
		!window.HasText("· 1 次失败") || !window.HasText("正在思考") {
		t.Fatal(window.Texts())
	}
	s.Status = "completed"
	events = append(events, engine.Event{Type: engine.TypeAssistant, Text: "完成"})
	reload()
	window.Frame()
	if !window.HasText("完成") || window.HasText("正在思考") || !window.HasText("已运行 2 条命令") || !window.HasText("第一轮") || !window.HasText("第二轮") {
		t.Fatal(window.Texts())
	}
}

func TestCodexWriterWaitShowsInTurnStatus(t *testing.T) {
	const waiting = "Codex 持有此会话的写入权，正在重试（最多 60 秒）。"
	app := New(newFakeSource(t))
	session := model.Session{Engine: "codex", Status: "in_progress"}
	now := time.Now()
	events := []engine.Event{
		{Time: now, Turn: 1, Type: engine.TypeUser, Text: "继续"},
		{Time: now, Turn: 1, Type: engine.TypeNotice, Kind: engine.NoticeWriterBusy, Text: waiting},
	}
	app.detail = present.Detail(session, events)
	window := ui.NewTester(func(c *ui.Context) {
		app.turn(c, transcriptView{detail: app.detail, md: &app.md}, app.detail.Turns[0])
	}, 840, 300)
	window.Frame()
	if !window.HasText(waiting) || window.HasText("正在执行…") {
		t.Fatal("a blocked turn should show the Codex writer wait in its status line")
	}

	events = append(events, engine.Event{Time: now, Turn: 1, Type: engine.TypeNotice, Text: "消息已自动发送。"})
	app.detail = present.Detail(session, events)
	window.Frame()
	if window.HasText(waiting) || !window.HasText("正在执行…") {
		t.Fatal("a turn should show its running status once the message was sent")
	}
}

func TestCodexQueueAppearsOnlyInTheCurrentTurnStatus(t *testing.T) {
	const queued = "已加入 Codex 队列，等待原会话执行。将沿用原会话的设置。"
	const started = "Codex 已在原会话开始执行。"
	const unsent = "等待 Codex 释放写入权超时，消息未发送: engine: session is in use by another writer"
	const otherNotice = "已加载工作区规则"
	app := New(newFakeSource(t))
	session := model.Session{Engine: "codex", Status: "in_progress"}
	now := time.Now()
	events := []engine.Event{
		{Time: now.Add(-2 * time.Minute), Turn: 1, Type: engine.TypeUser, Text: "先前请求"},
		{Time: now.Add(-time.Minute), Turn: 1, Type: engine.TypeError, Text: unsent},
		{Time: now, Turn: 2, Type: engine.TypeUser, Text: "新请求"},
		{Time: now, Turn: 2, Type: engine.TypeNotice, Kind: engine.NoticeWriterBusy, Text: queued},
	}
	window := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() {
			for _, turn := range app.detail.Turns {
				turn.Open = true
				app.turn(c, transcriptView{detail: app.detail, md: &app.md}, turn)
			}
		})
	}, 840, 450)
	render := func() {
		app.detail = present.Detail(session, events)
		window.Frame()
	}
	render()
	if !window.HasText("未发送") || !window.HasText("Codex 排队中…") ||
		window.HasText(unsent) || window.HasText(queued) || window.HasText("中间步骤 · 1 项") {
		t.Fatalf("unexpected queue or historical warning: %v", window.Texts())
	}

	events = append(events, engine.Event{Time: now, Turn: 2, Type: engine.TypeNotice, Text: started})
	render()
	if !window.HasText("正在执行…") || window.HasText("Codex 排队中…") ||
		window.HasText(queued) || window.HasText(started) || window.HasText("中间步骤 · 2 项") {
		t.Fatalf("queue notices should not appear in the running trace: %v", window.Texts())
	}

	events = append(events, engine.Event{Time: now, Turn: 2, Type: engine.TypeNotice, Text: otherNotice})
	render()
	if !window.HasText(otherNotice) || !window.HasText("中间步骤 · 1 项") {
		t.Fatalf("other notices should remain in the trace: %v", window.Texts())
	}

	events = append(events, engine.Event{Time: now.Add(time.Second), Turn: 2, Type: engine.TypeAssistant, Text: "完成"})
	session.Status = "completed"
	render()
	if !window.HasText("完成") || !window.HasText("未发送") || window.HasText(queued) ||
		window.HasText(started) || window.HasText("Codex 排队中…") || window.HasText("正在执行…") {
		t.Fatalf("completed turns should retain their message and outcome: %v", window.Texts())
	}
}

func TestCompletedSessionDotDisappearsAfterOpening(t *testing.T) {
	f := newFakeSource(t)
	app := New(f)
	s := app.sessions[1]
	s.Status, s.Active, s.Unread = "completed", false, true
	app.sessions = []model.Session{s}
	theme := ui.LightTheme()
	hasUnreadDot := func() bool {
		img := ui.Render(func(c *ui.Context) {
			c.SetTheme(theme)
			tr := ui.TreeBase(c)
			tr.Root.Children(func() {
				open := false
				app.sessionRow(c, tr.Item(nil), &tree.Node{Session: &app.sessions[0]}, &open, false)
			})
		}, 380, 40, 1)
		for i := 0; i < len(img.Pix); i += 4 {
			pixel := img.Pix[i : i+4]
			if pixel[0] == theme.Success.R && pixel[1] == theme.Success.G && pixel[2] == theme.Success.B {
				return true
			}
		}
		return false
	}
	if !hasUnreadDot() {
		t.Fatal("unread completed session has no unread dot")
	}
	app.openSession(s.Key)
	if app.sessions[0].Unread {
		t.Fatal("opening the transcript did not mark the session as read")
	}
	if hasUnreadDot() {
		t.Fatal("completed session still shows an unread dot after reading")
	}
}

// TestFinishedSessionStopsSpinning draws a running session and then the same
// session once its turn has ended. A running row spins, so its frames differ
// as the spokes turn; a finished row must come to rest, or the window keeps
// showing work that is over.
func TestFinishedSessionStopsSpinning(t *testing.T) {
	f := newFakeSource(t)
	now := time.Now()
	f.rows = []model.Session{{
		Key: "c:codex:01a1d8f4", Engine: "codex", Title: "对比线上 Dynamo 模型兼容性",
		CWD: "/repo/oneAgent", Machine: "macbook",
		Status: "in_progress", Active: true, Updated: now,
	}}
	f.events = map[string][]engine.Event{}

	app := New(f)
	tt := ui.NewTester(app.View, 1100, 700)
	tt.Frame()
	if !animates(tt) {
		t.Fatal("a running session should spin in the sidebar")
	}

	// The turn ends, and the next list read carries the new status.
	f.mu.Lock()
	f.rows[0].Status, f.rows[0].Active = "completed", false
	f.rows[0].Updated = now.Add(time.Minute)
	done := f.rows[0]
	f.mu.Unlock()
	// Use the path a list read takes, so the sidebar cache sees the new rows.
	app.setSessions([]model.Session{done})
	if app.detail != nil {
		app.detail.Session.Status, app.detail.Session.Active = "completed", false
	}
	tt.Frame()
	if animates(tt) {
		t.Fatal("a finished session still spins, so the row keeps showing work")
	}
}

// animates reports whether the window draws something different a moment
// later, as a spinner does.
func animates(tt *ui.Tester) bool {
	before := tt.Image()
	tt.Advance(150 * time.Millisecond)
	tt.Frame()
	return !bytes.Equal(before.Pix, tt.Image().Pix)
}
