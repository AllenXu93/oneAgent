package view

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/egoist/mygo/ui"
)

func TestAgentBoardLiveScopeAndNavigation(t *testing.T) {
	src := benchSource(t, 500, 0)
	target := &src.rows[52]
	target.Status, target.IncompleteReason, target.Title, target.Active = "incomplete", "input_required", "Confirm migration", true
	target.Updated = time.Now().Add(-72 * time.Hour)
	src.rows[53].Title, src.rows[53].Remote, src.rows[53].Machine = "Confirm remote", true, "linux"
	src.rows[54].Title, src.rows[54].Archived = "Confirm archived", true
	src.rows[1].Unread = true
	src.rows[2].IsWorktree = true
	src.rows[2].CWD = "/repo/.worktrees/private-task"
	src.rows[2].Title = src.rows[2].CWD
	a := New(src)
	a.homeMachine = homeLocal
	a.sidebarCollapsed = true
	a.draft = "unsent"
	w := ui.NewTester(a.View, 760, 520)
	w.Frame()
	w.Key(ui.Cmd, ui.KeyJ)
	w.Frame()
	w.Frame()
	b := a.board
	if b == nil || len(b.rows[boardAttention]) != 1 || len(b.rows[boardRunning]) != 1 || len(b.rows[boardDone]) != 496 {
		t.Fatal("wrong machine, age, archive or status scope")
	}
	first, ok := w.Access("预览会话 · session 1")
	question, found := w.Access("预览会话 · Confirm migration")
	closeButton, shown := w.Access("关闭看板")
	if !ok || !found || !shown || first.Bounds.Y != question.Bounds.Y || first.Bounds.Y <= closeButton.Bounds.Y+closeButton.Bounds.H {
		t.Fatalf("misaligned columns: %+v %+v close %+v", first, question, closeButton)
	}
	if _, ok := w.Access("预览会话 · session 100"); ok {
		t.Fatal("offscreen card rendered")
	}
	if !b.rows[boardDone][0].Unread {
		t.Fatal("board consumed unread session")
	}
	if _, ok := w.Access("预览会话 · 未命名会话 · 独立工作树"); !ok || w.HasText(src.rows[2].CWD) || strings.Contains(a.sessionTip(&src.rows[2]), src.rows[2].CWD) {
		t.Fatalf("worktree card present=%t, tip=%q", ok, a.sessionTip(&src.rows[2]))
	}
	w.Type("confirm")
	w.Frame()
	w.Frame()
	if len(b.rows[boardDone]) != 0 || len(b.rows[boardAttention]) != 1 {
		t.Fatalf("board search %q", b.query)
	}
	rows := slices.Clone(a.sessions)
	for i, s := range rows {
		if s.Key == target.Key {
			rows[i].Status, rows[i].IncompleteReason = "working", ""
		}
	}
	a.setSessions(rows)
	w.Frame()
	if len(b.rows[boardAttention]) != 0 || len(b.rows[boardRunning]) != 1 {
		t.Fatal("live changes not reflected")
	}
	w.Key(0, ui.KeyEnter)
	w.Frame()
	if a.board != b || b.preview == nil || b.preview.session.Key != target.Key || a.draft != "unsent" {
		t.Fatal("Enter should preview and preserve draft")
	}
	clickAccess(t, w, "进入对话")
	if a.board != nil || a.selected != target.Key || a.query != "" || a.draft != "" || !a.sidebarCollapsed {
		t.Fatalf("navigation to %q draft=%q", a.selected, a.draft)
	}
	w.Key(ui.Cmd, ui.KeyJ)
	w.Frame()
	clickAccess(t, w, "预览会话 · the open session")
	clickAccess(t, w, "进入对话")
	if a.draft != "unsent" {
		t.Fatal("draft not restored")
	}
}

func TestAgentBoardDefersReadUntilTranscriptVisible(t *testing.T) {
	for _, leave := range []bool{false, true} {
		src := newFakeSource(t)
		a := New(src)
		w := ui.NewTester(a.View, 1200, 800)
		w.Frame()
		key := a.selected
		a.showAgentBoard()
		at := a.readAt[key].Add(time.Minute)
		a.markRead(key, at)
		w.Frame()
		if !a.readAt[key].Before(at) {
			t.Fatal("read a live update behind the board")
		}
		if leave {
			a.openBoardSession(src.rows[1].Key)
		} else {
			a.backFromBoard()
		}
		w.Frame()
		if a.readAt[key].Before(at) != leave {
			t.Fatalf("incorrect read mark after switching away=%t", leave)
		}
	}
}

func TestAgentBoardEscapeKeepsDiff(t *testing.T) {
	a := New(&resultTestSource{fakeSource: newFakeSource(t)})
	a.openTurnResult(a.selected, testResultTurn, false)
	w := ui.NewTester(a.View, 1120, 760)
	w.Frame()
	clickAccess(t, w, "app.go")
	panel := a.results.panel
	clickAccess(t, w, "看板")
	if a.board == nil {
		t.Fatal("no board")
	}
	w.Key(0, ui.KeyEscape)
	w.Frame()
	if a.board != nil || a.results.panel != panel || !w.HasText("app.go") {
		t.Fatal("Escape should only close the board")
	}
}

func TestAgentBoardHandoffKeepsRecipient(t *testing.T) {
	src := newFakeSource(t)
	src.rows[0].NativeID = "original"
	src.rows[1].NativeID = "review"
	a := New(src)
	a.openSession(src.rows[1].Key)
	ref := reviewRef(src.rows[0], "original")
	a.reviews.tasks = []handoff.Task{{Record: handoff.Record{ID: "linked", Source: ref, Request: handoff.Request{Engine: "codex", Machine: "macbook"}}, Child: &handoff.Child{NativeID: "review"}}}
	a.showAgentBoard()
	w := ui.NewTester(a.View, 1120, 760)
	w.Frame()
	clickAccess(t, w, "预览会话 · "+src.rows[0].Title)
	if err := w.Click("任务总览"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if a.board != nil || a.reviews.overview != ref || a.selected != src.rows[1].Key {
		t.Fatalf("lost task or recipient %v %q", a.reviews.overview, a.selected)
	}
}

func TestAgentFamilyWaitingShortcut(t *testing.T) {
	src := newFakeSource(t)
	src.rows = sidebarAgentRows()
	src.rows[0].Status = "completed"
	src.rows[1].Status = "working"
	a := New(src)
	a.openSession("codex:parent")
	w := ui.NewTester(a.View, 960, 640)
	w.Frame()
	if w.HasText("1 待回答") {
		t.Fatal("running child marked waiting")
	}
	rows := slices.Clone(a.sessions)
	for i, s := range rows {
		if s.Key == "codex:child" {
			rows[i].Status = "waiting"
		}
	}
	a.setSessions(rows)
	w.Frame()
	clickAccess(t, w, "1 待回答")
	if a.selected != "codex:child" {
		t.Fatal("did not open waiting child")
	}
	a.mode = int(tree.ByWorkspace)
	a.statusChoices = []string{"待回答"}
	a.showAgentBoard()
	w.Frame()
	if len(a.board.rows[boardDone]) != 0 || len(a.board.rows[boardAttention]) != 1 {
		t.Fatal("context ancestor became a match")
	}
}

func TestAgentBoardGroupStatus(t *testing.T) {
	rows := []model.Session{{Status: "completed"}, {Status: "waiting", Active: true}, {Status: "incomplete", IncompleteReason: "input_required"}, {Active: true}, {Status: "failed"}}
	for _, tt := range []struct {
		rows []model.Session
		want string
	}{
		{rows, "2 待回答 · 1 运行中 · 1 失败"}, {rows[:1], "已完成"}, {rows[4:], "1 失败"},
		{[]model.Session{{Status: "incomplete", IncompleteReason: "interrupted"}}, "1 已中断"},
		{[]model.Session{{}}, "1 状态未知"},
	} {
		if got, _ := reviewGroupStatus(tt.rows, &ui.Theme{}); got != tt.want {
			t.Errorf("got %q want %q", got, tt.want)
		}
	}
}

type boardWindowSource struct {
	*fakeSource
	keys          []string
	tail          int
	fail, revoked bool
}

func (s *boardWindowSource) ReadWindow(ctx context.Context, key string, tail int) (source.ConversationWindow, error) {
	s.keys = append(s.keys, key)
	s.tail = tail
	if s.fail {
		return source.ConversationWindow{}, context.DeadlineExceeded
	}
	return source.ConversationWindow{Events: []engine.Event{userEvent(0, 1, "test", "preview text "+key)}, Revoked: s.revoked}, nil
}

func TestAgentBoardTabFiltersAndReadOnlyPreview(t *testing.T) {
	f := newPresetSource(t)
	f.rows[0].WorkspaceGroupID = "team"
	f.rows[1].WorkspaceGroupID = "other"
	f.rows[1].Workspace = "other"
	f.rows[1].Unread = true
	f.rows[2].WorkspaceGroupID = "other"
	f.rows[2].Workspace = "other"
	f.rows[2].Updated = time.Now().Add(-4 * time.Hour)
	s := &boardWindowSource{fakeSource: f.fakeSource}
	a := New(s)
	a.windowChoice = "1 天"
	a.draft = "unsent prompt"
	w := ui.NewTester(a.View, 1500, 800)
	w.Frame()
	timeline, _ := w.Access("时间轴")
	tab, ok := w.Access("看板")
	if !ok || tab.Bounds.Y <= timeline.Bounds.Y || tab.Bounds.X != timeline.Bounds.X {
		t.Fatalf("not a separate tab: %+v %+v", tab, timeline)
	}
	clickAccess(t, w, "看板")
	w.Frame()
	if a.board == nil || len(s.keys) != 0 {
		t.Fatal("board fetched transcripts before preview")
	}
	pick := func(label, option string) {
		t.Helper()
		clickAccess(t, w, label)
		w.Advance(200 * time.Millisecond)
		w.Frame()
		// A workspace name also occurs in sidebar metadata. Click the popover.
		found := false
		for _, item := range w.AccessAll() {
			if item.Name == option && item.Bounds.X > a.sidebarWidth && item.Bounds.Y > 84 {
				r := item.Bounds
				w.ClickAt(r.X+r.W/2, r.Y+r.H/2)
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("no option %q in %v", option, w.Texts())
		}
		w.Frame()
		w.Frame()
	}
	pick("看板时间", "1 小时")
	if a.board.window != "1 小时" || a.windowChoice != "1 天" {
		t.Fatal("time scope leaked")
	}
	pick("看板工作空间", "other")
	b := a.board
	if b == nil || b.workspaceKey != "ws:other" || len(b.rows[boardRunning]) != 1 || len(b.rows[boardDone]) != 0 || len(a.workspaceChoices) != 0 {
		t.Fatalf("workspace/time mismatch: %v", w.Texts())
	}
	const key = "c:codex:n1"
	clickAccess(t, w, "预览会话 · Wire the desktop")
	w.Frame()
	active, _ := a.session(key)
	if !active.Unread || !w.HasText("preview text "+key) || !slices.Equal(s.keys, []string{key}) || s.tail != firstConversationPage || a.draft != "unsent prompt" || a.selected != "m:a" || a.detail.Session.Key != "m:a" {
		t.Fatalf("preview mutated active session or read state: %v", w.Texts())
	}
	w.Key(0, ui.KeyEscape)
	w.Frame()
	w.Frame()
	if a.board != b || b.preview != nil || b.window != "1 小时" || b.workspaceKey != "ws:other" {
		t.Fatal("Escape lost filter context")
	}
	pick("看板时间", "不限时间")
	if len(b.rows[boardDone]) != 1 {
		t.Fatal("clear time did not restore older conversation")
	}
	clickAccess(t, w, "预览会话 · Pagination test")
	w.Frame()
	if !w.HasText("preview text c:codex:n2") {
		t.Fatal("second preview unavailable")
	}
	pick("看板时间", "1 小时")
	if b.preview != nil || w.HasText("preview text c:codex:n2") {
		t.Fatal("filtered preview still visible")
	}
	w.Key(ui.Cmd, ui.Key2)
	w.Frame()
	if a.board != nil || a.mode != int(tree.ByWorkspace) || a.draft != "unsent prompt" {
		t.Fatal("workspace navigation lost draft")
	}
}

func TestAgentBoardPreviewRetryAndRemoval(t *testing.T) {
	s := &boardWindowSource{fakeSource: newFakeSource(t), fail: true}
	a := New(s)
	a.showAgentBoard()
	w := ui.NewTester(a.View, 1120, 760)
	w.Frame()
	clickAccess(t, w, "预览会话 · Pagination test")
	w.Frame()
	if !w.HasText("暂时无法读取最近消息") {
		t.Fatal("failed read not reported")
	}
	s.fail = false
	clickAccess(t, w, "刷新预览")
	w.Frame()
	if !w.HasText("preview text c:codex:n2") {
		t.Fatal("preview didn't recover")
	}
	s.revoked = true
	clickAccess(t, w, "刷新预览")
	w.Frame()
	enter, ok := w.Access("进入对话")
	if !ok || !enter.Disabled || w.HasText("preview text c:codex:n2") || !w.HasText("会话已删除或无权读取") {
		t.Fatal("revoked preview retained text or navigation")
	}
	a.setSessions(slices.DeleteFunc(slices.Clone(a.sessions), func(s model.Session) bool { return s.Key == "c:codex:n2" }))
	w.Frame()
	if a.board == nil || a.board.preview != nil {
		t.Fatal("removed session still previewing")
	}
}
