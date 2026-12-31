package view

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/egoist/mygo/ui"
)

type slowWorkspaceSource struct {
	*fakeSource
	requested, resume chan struct{}
}

func (s *slowWorkspaceSource) Workspaces(ctx context.Context) ([]source.Workspace, error) {
	close(s.requested)
	select {
	case <-s.resume:
		return nil, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestLaunchOpensRecentChatBeforeWorkspaceMetadata(t *testing.T) {
	src := &slowWorkspaceSource{newFakeSource(t), make(chan struct{}), make(chan struct{})}
	defer close(src.resume)
	app := NewDeferred(src)
	launch := Launch{}
	app.Start()
	select {
	case <-src.requested:
	case <-time.After(3 * time.Second):
		t.Fatal("workspace request did not start")
	}
	window := ui.NewTester(func(c *ui.Context) { launch.View(c, app, nil, nil) }, 1120, 760)
	if !launch.done || app.selected != "m:a" || !window.HasText("时间轴") {
		t.Fatal(window.Texts())
	}
}

func TestLaunchFirstChat(t *testing.T) {
	src := newFakeSource(t)
	src.rows = nil
	app := NewDeferred(src)
	launch := Launch{}
	var connected *App
	window := ui.NewTester(func(c *ui.Context) { launch.View(c, connected, nil, nil) }, 760, 520)
	for _, name := range []string{"Claude", "Codex", "Antigravity", "Pi", "Grok", "正在连接本机服务…"} {
		if !window.HasText(name) {
			t.Fatal(window.Texts())
		}
	}
	connected = app
	app.loadingList = true
	window.Frame()
	if !window.HasText("正在加载本地会话…") || window.HasText("欢迎使用 oneAgent") {
		t.Fatal(window.Texts())
	}
	app.loadingList = false
	window.Frame()
	window.Advance(250 * time.Millisecond)
	if err := window.Click("新建对话"); err != nil || app.newChat == nil {
		t.Fatalf("first chat: %v, %v", err, window.Texts())
	}
}

func TestLaunchSlowListWaitsUntilLocalSnapshot(t *testing.T) {
	app := NewDeferred(newFakeSource(t))
	app.loadingList = true
	launch := Launch{}
	window := ui.NewTesterWith(func(c *ui.Context) { launch.View(c, app, nil, nil) }, 1120, 760, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	window.Advance(2100 * time.Millisecond)
	if launch.done || !window.HasText("正在加载本地会话…") || window.HasText("时间轴") || window.HasText("继续进入") {
		t.Fatal(window.Texts())
	}
	saveRenderIfRequested(t, window, "local-loading.png")
	window.Advance(6 * time.Second)
	if launch.done || !window.HasText("继续进入") || !window.HasText("重试") {
		t.Fatal(window.Texts())
	}
	saveRenderIfRequested(t, window, "local-slow.png")
	app.loadingList = false
	app.loadSync()
	window.Frame()
	window.Advance(250 * time.Millisecond)
	app.loadingList = true
	window.Frame()
	if !launch.done || !window.HasText("时间轴") || window.HasText("正在加载本地会话…") {
		t.Fatal(window.Texts())
	}
}

type delayedLaunchSource struct {
	*fakeSource
	requested chan context.Context
	release   chan struct{}
}

func (s *delayedLaunchSource) FirstSessionLoad() bool { return true }

func (s *delayedLaunchSource) List(ctx context.Context) ([]model.Session, error) {
	s.requested <- ctx
	select {
	case <-s.release:
		return s.fakeSource.List(ctx)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestLaunchRetryCancelsOldList(t *testing.T) {
	src := &delayedLaunchSource{newFakeSource(t), make(chan context.Context, 2), make(chan struct{})}
	app := NewDeferred(src)
	app.Start()
	defer func() { app.refreshCancel() }()
	old := <-src.requested
	launch := Launch{}
	window := ui.NewTester(func(c *ui.Context) { launch.View(c, app, nil, nil) }, 760, 520)
	if !window.HasText("正在导入历史会话…") {
		t.Fatal(window.Texts())
	}
	window.Advance(8100 * time.Millisecond)
	if err := window.Click("重试"); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(old.Err(), context.Canceled) {
		t.Fatal("first request still running")
	}
	window.Frame()
	if window.HasText("继续进入") || launch.done {
		t.Fatal(window.Texts())
	}
	close(src.release)
	waitUntil(t, app, "retry list", func() bool { return !app.refreshing })
	window.Frame()
	if !launch.done || app.selected != "m:a" || app.listErr != "" {
		t.Fatal(window.Texts())
	}
}

func TestLaunchLocalFeedCanFinishFirst(t *testing.T) {
	src := &delayedLaunchSource{newFakeSource(t), make(chan context.Context, 1), make(chan struct{})}
	app := NewDeferred(src)
	app.Start()
	<-src.requested
	launch := Launch{}
	window := ui.NewTester(func(c *ui.Context) { launch.View(c, app, nil, nil) }, 1120, 760)
	app.applyFeed(t.Context(), source.SessionsUpdate{Full: true, Rows: src.rows[3:4]})
	window.Advance(2300 * time.Millisecond)
	if launch.done || app.selected != "" {
		t.Fatal("remote snapshot ended launch")
	}
	app.applyFeed(t.Context(), source.SessionsUpdate{Full: true, LocalSnapshot: true, Rows: src.rows[2:3]})
	window.Frame()
	close(src.release)
	waitUntil(t, app, "older list", func() bool { return !app.refreshing })
	if !launch.done || app.selected != src.rows[2].Key || len(app.sessions) != 1 {
		t.Fatalf("snapshot replaced: selected=%q rows=%d", app.selected, len(app.sessions))
	}
}

func TestLaunchFailureAndContinue(t *testing.T) {
	app := NewDeferred(newFakeSource(t))
	app.awaitingLocal = true
	app.setListErr("读取失败", "test")
	launch := Launch{}
	w := ui.NewTester(func(c *ui.Context) { launch.View(c, app, nil, nil) }, 760, 520)
	if launch.done || !w.HasText("本地会话加载失败") || !w.HasText("重试") {
		t.Fatal(w.Texts())
	}
	if err := w.Click("继续进入"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if !launch.done || !w.HasText("时间轴") {
		t.Fatal(w.Texts())
	}
}

func TestLaunchWaitForChatIsBounded(t *testing.T) {
	app := NewDeferred(newFakeSource(t))
	app.detailLoading = true
	launch := Launch{}
	w := ui.NewTester(func(c *ui.Context) { launch.View(c, app, nil, nil) }, 1120, 760)
	if !w.HasText("正在打开最近的对话…") {
		t.Fatal(w.Texts())
	}
	w.Advance(1300 * time.Millisecond)
	if !launch.done {
		t.Fatal("stuck on slow transcript")
	}
}
