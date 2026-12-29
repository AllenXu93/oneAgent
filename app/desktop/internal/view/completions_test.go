package view

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

type completionQuery func(context.Context, int64, int) (source.TurnCompletionPage, error)

func (f completionQuery) TurnCompletions(ctx context.Context, after int64, limit int) (source.TurnCompletionPage, error) {
	return f(ctx, after, limit)
}

func TestCompletionPollingBaselineRetryAndReplay(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var cursors, delivered []int64
	query := func(_ context.Context, after int64, limit int) (source.TurnCompletionPage, error) {
		cursors = append(cursors, after)
		switch len(cursors) {
		case 1:
			return source.TurnCompletionPage{Next: 20, Items: []source.TurnCompletion{{ID: 20}}}, nil
		case 2:
			return source.TurnCompletionPage{}, errors.New("daemon disconnected")
		case 3:
			page := source.TurnCompletionPage{Next: 19 + int64(limit)}
			for id := int64(20); id <= page.Next; id++ {
				page.Items = append(page.Items, source.TurnCompletion{ID: id})
			}
			return page, nil
		case 4:
			return source.TurnCompletionPage{Next: after + 1, Items: []source.TurnCompletion{{ID: after}, {ID: after + 1}}}, nil
		default:
			cancel()
			return source.TurnCompletionPage{}, ctx.Err()
		}
	}
	pollCompletions(ctx, completionQuery(query), time.Millisecond, func(items []source.TurnCompletion) {
		for _, e := range items {
			delivered = append(delivered, e.ID)
		}
	})
	if !slices.Equal(cursors, []int64{0, 20, 20, 83, 84}) || len(delivered) != 64 {
		t.Fatalf("cursors %v, delivered %v", cursors, delivered)
	}
	for i, id := range delivered {
		if id != 21+int64(i) {
			t.Fatalf("delivery %d = %d", i, id)
		}
	}
}

func TestCompletionVisibleTurnAndCard(t *testing.T) {
	f := newFakeSource(t)
	disabled := false
	f.notifications = &disabled
	app := New(f)
	tt := ui.NewTester(app.View, 1120, 760)
	tt.Frame()
	failNotify := func(mygo.NotificationOptions) { t.Fatal("unexpected OS notification") }
	visible := source.TurnCompletion{Session: app.selected, TurnID: "t1", Status: "completed"}
	app.receiveCompletions([]source.TurnCompletion{visible}, true, failNotify)
	if len(app.completions.cards) != 0 || len(app.unreadSessions()) != 0 {
		t.Fatal("turn on screen produced a reminder")
	}
	e := source.TurnCompletion{Session: app.selected, TurnID: "next", Title: "编译", Status: "failed", Machine: "mac"}
	cancelled := e
	cancelled.Status, cancelled.TurnID = "cancelled", "cancelled"
	next := e
	next.TurnID, next.Status = "third", "completed"
	app.receiveCompletions([]source.TurnCompletion{e, e, cancelled, next}, true, failNotify)
	tt.Frame()
	if !tt.HasText("任务失败") || !tt.HasText("编译 · mac") || !tt.HasText("查看") || !tt.HasText("关闭") {
		t.Fatalf("missing card: %v", tt.Texts())
	}
	r, ok := tt.Find("查看")
	if !ok || r.X < 1120/2 || r.Y < 760/2 {
		t.Fatalf("查看 outside lower right: %+v", r)
	}
	if err := tt.Click("关闭"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("任务完成") || len(app.unreadSessions()) != 2 {
		t.Fatal("closing the first card must reveal the next and retain both entries")
	}

	tt.Move(5, 5)
	tt.Advance(9 * time.Second)
	if tt.HasText("查看") || len(app.unreadSessions()) != 2 {
		t.Fatalf("expiry should leave both turns unread: %v", tt.Texts())
	}
	app.markAllUnread()
	if len(app.unreadSessions()) != 0 {
		t.Fatal("mark all left completion entries")
	}
}

func TestCompletionNotificationsPreference(t *testing.T) {
	f := newFakeSource(t)
	app := New(f)
	tt := ui.NewTester(app.View, 1120, 760)
	tt.Frame()
	var notifications []mygo.NotificationOptions
	collect := func(n mygo.NotificationOptions) { notifications = append(notifications, n) }
	turn := source.TurnCompletion{Session: app.selected, TurnID: "notify-on", Status: "completed"}
	app.receiveCompletions([]source.TurnCompletion{turn}, true, collect)
	if len(notifications) != 1 || len(app.completions.cards) != 0 {
		t.Fatalf("enabled foreground = notifications %v, cards %v", notifications, app.completions.cards)
	}

	app.setNotificationsEnabled(false)
	if f.NotificationsEnabled() {
		t.Fatal("preference was not saved")
	}
	next := turn
	next.TurnID = "notify-off"
	app.receiveCompletions([]source.TurnCompletion{next}, true, collect)
	if len(notifications) != 1 || len(app.completions.cards) != 1 {
		t.Fatalf("disabled foreground = notifications %v, cards %v", notifications, app.completions.cards)
	}
	background := turn
	background.TurnID = "notify-off-background"
	app.receiveCompletions([]source.TurnCompletion{background}, false, collect)
	if len(notifications) != 1 || len(app.completions.cards) != 1 {
		t.Fatalf("disabled background = notifications %v, cards %v", notifications, app.completions.cards)
	}
	if len(app.completions.unread) != 3 {
		t.Fatalf("unread = %d", len(app.completions.unread))
	}
}

func TestCompletionBackgroundClickAndLateRemoteTurn(t *testing.T) {
	f := newFakeSource(t)
	app := New(f)
	tt := ui.NewTester(app.View, 1120, 760)
	tt.Frame()
	local := source.TurnCompletion{Session: app.selected, TurnID: "t1", Status: "completed"}
	remote := source.TurnCompletion{Session: "r:linuxbox:agy:n3", TurnID: "t/1+2", Status: "failed", Title: "private title", Machine: "linuxbox"}
	var notifications []mygo.NotificationOptions
	app.receiveCompletions([]source.TurnCompletion{local, remote, remote}, false, func(n mygo.NotificationOptions) {
		notifications = append(notifications, n)
	})
	if len(notifications) != 2 || len(app.unreadSessions()) != 2 || len(app.completions.cards) != 0 {
		t.Fatalf("background delivery = %v, unread %v", notifications, app.unreadSessions())
	}
	n := notifications[1]
	if !n.Silent || n.Title != "oneAgent · 任务失败" || n.Body != "" || n.Subtitle != "" || strings.Contains(n.ID, remote.Title) {
		t.Fatalf("unexpected notification metadata %+v", n)
	}

	// The banner remains routable when the process that displayed it is gone.
	app = New(f)
	app.reviews.overview, app.settings = store.Ref{NativeID: "task"}, &settingsState{}
	app.NotificationClick(n.ID)
	tt = ui.NewTester(app.View, 1120, 760)
	tt.Frame()
	if app.selected != remote.Session || app.reviews.overview.NativeID != "" || app.settings != nil || !tt.HasText("正在等待目标轮次同步…") {
		t.Fatalf("missing pending deep link: %s %v", app.selected, tt.Texts())
	}
	var events []engine.Event
	for i := range 35 {
		id := fmt.Sprintf("turn-%d", i)
		if i == 3 {
			id = remote.TurnID
		}
		events = append(events, engine.Event{Turn: i + 1, TurnID: id, Type: engine.TypeUser, Text: id})
	}
	row, _ := app.session(remote.Session)
	app.applyEvents(row, events)
	tt.Frame()
	if !app.completionVisible(remote) || app.completions.target.Session != "" || tt.HasText("正在等待目标轮次同步…") {
		t.Fatal("late transcript did not reveal the requested older turn")
	}
	// A different turn in the selected session is below the viewport. With OS
	// banners off, the foreground falls back to the in-app card.
	off := false
	f.notifications = &off
	last := remote
	last.TurnID = "turn-34"
	app.receiveCompletions([]source.TurnCompletion{last}, true, func(mygo.NotificationOptions) { t.Fatal("unexpected OS notification") })
	tt.Frame()
	if !tt.HasText("查看") {
		t.Fatal("offscreen turn should show a card")
	}
	// Use the normal reading source when opening a completion.
	f.events[remote.Session] = events
	if err := tt.Click("查看"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !app.completionVisible(last) || len(app.unreadSessions()) != 0 {
		t.Fatal("查看 did not reveal and acknowledge the exact turn")
	}
}

func TestCompletionVisibilityRequiresConversationPane(t *testing.T) {
	app := New(newFakeSource(t))
	tt := ui.NewTester(app.View, 1120, 760)
	tt.Frame()
	e := source.TurnCompletion{Session: app.selected, TurnID: "t1"}
	if !app.completionVisible(e) {
		t.Fatal("fixture must show the target turn")
	}
	app.showAgentBoard()
	if app.completionVisible(e) {
		t.Fatal("board counted as seeing the turn")
	}
	app.openCompletion(e)
	if app.board != nil {
		t.Fatal("notification left board over conversation")
	}
	app.startSessionSwitch()
	if app.completionVisible(e) {
		t.Fatal("switcher counted as seeing the turn")
	}
	app.openCompletion(e)
	if app.pickOpen != "" {
		t.Fatal("notification left switcher over conversation")
	}
	app.reviews.overview = store.Ref{NativeID: "task"}
	if app.completionVisible(e) {
		t.Fatal("task overview counted as seeing the turn")
	}
	app.reviews.overview, app.settings = store.Ref{}, &settingsState{}
	if app.completionVisible(e) {
		t.Fatal("settings counted as seeing the turn")
	}
	app.settings, app.newChat = nil, &newChatState{}
	if app.completionVisible(e) {
		t.Fatal("composer counted as seeing the turn")
	}
}
