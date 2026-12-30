package view

import (
	"context"
	"testing"
	"time"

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
	if !window.HasText("正在加载会话…") || window.HasText("欢迎使用 oneAgent") {
		t.Fatal(window.Texts())
	}
	app.loadingList = false
	window.Frame()
	window.Advance(250 * time.Millisecond)
	if err := window.Click("新建对话"); err != nil || app.newChat == nil {
		t.Fatalf("first chat: %v, %v", err, window.Texts())
	}
}

func TestLaunchSlowListDoesNotBlockWindowOrReplay(t *testing.T) {
	app := NewDeferred(newFakeSource(t))
	app.loadingList = true
	launch := Launch{}
	window := ui.NewTesterWith(func(c *ui.Context) { launch.View(c, app, nil, nil) }, 1120, 760, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	window.Advance(1500 * time.Millisecond)
	if !window.HasText("时间轴") || window.HasText("欢迎使用 oneAgent") || window.HasText("还没有会话") {
		t.Fatal(window.Texts())
	}
	app.loadingList = false
	app.loadSync()
	window.Frame()
	app.loadingList = true
	window.Frame()
	if !window.HasText("时间轴") || window.HasText("正在加载会话…") {
		t.Fatal(window.Texts())
	}
}
