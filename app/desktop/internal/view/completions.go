package view

import (
	"cmp"
	"context"
	"log"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

type completionReader interface {
	TurnCompletions(context.Context, int64, int) (source.TurnCompletionPage, error)
}

type completionPrefs interface {
	UnreadCompletions() []source.TurnCompletion
	SetUnreadCompletions([]source.TurnCompletion) error
}

type notificationPrefs interface {
	NotificationsEnabled() bool
	SetNotificationsEnabled(bool) error
}

// notificationsEnabled defaults to on for sources that predate the setting.
func (a *App) notificationsEnabled() bool {
	if p, ok := a.src.(notificationPrefs); ok {
		return p.NotificationsEnabled()
	}
	return true
}

func (a *App) setNotificationsEnabled(enabled bool) {
	p, ok := a.src.(notificationPrefs)
	if !ok {
		return
	}
	a.sidebarResult("保存通知设置", p.SetNotificationsEnabled(enabled))
	if a.win != nil {
		a.win.Invalidate()
	}
}

type completionState struct {
	seen                         map[[2]string]bool
	unread                       []source.TurnCompletion
	cards                        []source.TurnCompletion
	cardShowing                  bool
	target                       source.TurnCompletion
	searchTarget, searchQuestion bool
	// Visible() describes the last frame, even if a feed already replaced detail.
	rendered *model.Detail
}

func (a *App) startCompletions(win *mygo.Window) {
	ctx, cancel := context.WithCancel(context.Background())
	win.OnClosed(cancel)
	a.startAssistantNotifications(ctx, win)
	src, ok := a.src.(completionReader)
	if !ok {
		return
	}
	go pollCompletions(ctx, src, 2*time.Second, func(items []source.TurnCompletion) {
		win.Update(func() {
			if ctx.Err() != nil {
				return
			}
			foreground := a.foreground()
			a.receiveCompletions(items, foreground, func(opts mygo.NotificationOptions) {
				a.showSystemBanner(ctx, opts)
			})
		})
	})
}

func (a *App) showSystemBanner(ctx context.Context, opts mygo.NotificationOptions) {
	// On first use the OS may wait for a permission decision.
	go func() {
		err := mygo.NewNotification(opts).ShowContext(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			log.Printf("桌面完成提醒: %v", err)
		}
		// A denied permission is otherwise invisible: the banner simply
		// never appears. Surface it once in the window's status line.
		a.onMain(func() {
			a.sidebarResult("系统通知发送", err)
			a.invalidate()
		})
	}()
}

func pollCompletions(ctx context.Context, src completionReader, interval time.Duration, receive func([]source.TurnCompletion)) {
	const limit = 64
	var after int64
	wait := interval
	for ctx.Err() == nil {
		page, err := src.TurnCompletions(ctx, after, limit)
		if err == nil {
			wait = interval
			switch {
			case page.Next < after:
				// The journal was replaced. Establish a fresh baseline.
				after = 0
			case page.Next > after:
				if after != 0 && len(page.Items) > 0 {
					fresh := slices.DeleteFunc(page.Items, func(e source.TurnCompletion) bool {
						return e.ID <= after || e.ID > page.Next
					})
					if len(fresh) > 0 {
						receive(fresh)
					}
				}
				after = page.Next
				if len(page.Items) >= limit {
					continue
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if err != nil {
			wait = min(wait*2, 30*time.Second)
		}
	}
}

func (a *App) foreground() bool {
	return a.win == nil || (a.win.IsVisible() && !a.win.IsMinimized() && mygo.App.IsActive())
}

func completionOnly(session model.Session) bool {
	_, ok := (store.Ref{NativeID: session.NativeID}).ManagedCompletionID()
	return ok
}

func (a *App) completionVisible(e source.TurnCompletion) bool {
	d := a.completions.rendered
	if a.board != nil || a.pickOpen == "switch-session" || a.reviews.overview.NativeID != "" || a.newChat != nil || a.settings != nil || a.selected != e.Session || d == nil || d.Session.Key != e.Session {
		return false
	}
	if a.win != nil && !a.win.IsFocused() {
		return false
	}
	first, last := a.chat.Visible()
	for i := max(0, first); i <= last && i < len(d.Turns); i++ {
		if d.Turns[i].ID == e.TurnID {
			return true
		}
	}
	return false
}

func completionLabel(e source.TurnCompletion) string {
	if e.Status == "failed" {
		return "任务失败"
	}
	return "任务完成"
}

func (a *App) isSubagentSession(key string) bool {
	if key == "" {
		return false
	}
	for _, s := range a.sessions {
		if s.Key == key {
			return s.ParentThreadID != ""
		}
	}
	return false
}

func (a *App) receiveCompletions(items []source.TurnCompletion, foreground bool, notify func(mygo.NotificationOptions)) {
	before := len(a.completions.unread)
	for _, e := range items {
		key := [2]string{e.Session, e.TurnID}
		if e.Session == "" || e.TurnID == "" || (e.Status != "completed" && e.Status != "failed") || a.completions.seen[key] {
			continue
		}
		a.completions.seen[key] = true
		if a.isSubagentSession(e.Session) {
			continue
		}
		if foreground && a.completionVisible(e) {
			continue
		}
		a.completions.unread = append(a.completions.unread, e)
		// The OS banner is the notification; a card would repeat it. Without
		// banners, the foreground keeps its in-app card.
		if a.notificationsEnabled() {
			q := url.Values{"session": {e.Session}, "turn": {e.TurnID}}
			notify(mygo.NotificationOptions{
				ID: "turn-completion?" + q.Encode(), Silent: true,
				Title: "oneAgent · " + completionLabel(e),
			})
		} else if foreground {
			a.completions.cards = append(a.completions.cards, e)
		}
	}
	if len(a.completions.unread) != before {
		a.saveUnreadCompletions()
	}
}

func (a *App) saveUnreadCompletions() {
	if prefs, ok := a.src.(completionPrefs); ok {
		a.sidebarResult("保存未读提醒", prefs.SetUnreadCompletions(a.completions.unread))
	}
}

// NotificationClick also handles a banner from an earlier run. Its opaque
// routing keys are sufficient even before the session feed has caught up.
func (a *App) NotificationClick(id string) {
	dest, assistant := assistantDestination(id)
	raw, ok := strings.CutPrefix(id, "turn-completion?")
	q, err := url.ParseQuery(raw)
	if !assistant && (!ok || err != nil || q.Get("session") == "" || q.Get("turn") == "") {
		return
	}
	if a.win != nil {
		mygo.App.Show()
		if a.win.IsMinimized() {
			a.win.Restore()
		}
		a.win.Show()
		mygo.App.Focus()
		a.win.Focus()
	}
	if assistant {
		if a.assistant == nil && a.assistantReturn != nil {
			a.assistant = a.assistantReturn
			a.assistantReturn = nil
		}
		if st := a.assistant; st != nil {
			st.busy = false
			st.creating = false
			st.profile = nil
			st.edit = nil
			st.peerKey = ""
		}
		a.enterAssistant(dest)
		return
	}
	a.openCompletion(source.TurnCompletion{Session: q.Get("session"), TurnID: q.Get("turn")})
}

func (a *App) openCompletion(e source.TurnCompletion) {
	a.closeBoard()
	if a.pickOpen == "switch-session" {
		a.pickOpen = ""
	}
	a.completions.target = e
	a.openSessionRoute(e.Session)
	if a.win != nil {
		a.win.Invalidate()
	}
}

var failureMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<g fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round">
<circle cx="12" cy="12" r="9"/><path d="M9 9l6 6m0-6-6 6"/></g></svg>`))

func (a *App) completionCard(c *ui.Context) {
	for !a.completions.cardShowing && len(a.completions.cards) > 0 {
		e := a.completions.cards[0]
		a.completions.cards = a.completions.cards[1:]
		if !slices.Contains(a.completions.unread, e) {
			continue
		}
		a.completions.cardShowing = true
		c.AddToast(ui.Toast{
			ID: "turn-completion", Title: completionLabel(e), Type: e.Status,
			Description: cmp.Or(e.Title, "未命名会话") + " · " + cmp.Or(e.Machine, "本机"),
			Action:      "查看",
			OnAction:    func() { a.openCompletion(e) },
			Timeout:     8 * time.Second,
			OnClose: func() {
				a.completions.cardShowing = false
				if len(a.completions.cards) > 0 && a.win != nil {
					a.win.Invalidate()
				}
			},
		})
	}
	ui.ToastViewportBase(c, func(viewport ui.Element, toasts []ui.Toast) {
		viewport.Padding(16).AlignItems(ui.End)
		t := c.Theme()
		for _, toast := range toasts {
			p := ui.ToastBase(c, toast)
			p.Root.Column().Width(276).Padding(12).Gap(6).Radius(10).Background(t.Surface).
				Border(1, t.Border).Shadow(0, 3, 12, 0, ui.RGBA(0, 0, 0, 0.12)).Children(func() {
				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					icon, color := checkMark, t.Success
					if toast.Type == "failed" {
						icon, color = failureMark, t.Danger
					}
					ui.Icon(c, icon).Size(14, 14).TextColor(color)
					ui.Text(c, toast.Title).FontSize(13).Bold().Grow(1)
					p.CloseButton().Padding(3, 6).Label("关闭").Children(func() {
						ui.Text(c, "关闭").FontSize(11).TextColor(t.TextMuted)
					})
				})
				ui.Text(c, toast.Description).FontSize(12).SingleLine().Tooltip(toast.Description)
				p.ActionButton().Padding(4, 8).Radius(5).Background(t.SurfaceHover).Children(func() {
					ui.Text(c, toast.Action).FontSize(12)
				})
			})
		}
	})
}

// Seeing one turn acknowledges just that turn, even with several completions
// in the same session. A transcript fetch by itself is not a read receipt.
func (a *App) readVisibleCompletions() {
	items := a.completions.unread
	if len(items) == 0 || !a.foreground() {
		return
	}
	a.completions.unread = slices.DeleteFunc(items, a.completionVisible)
	if len(items) != len(a.completions.unread) {
		a.saveUnreadCompletions()
		if a.win != nil {
			a.win.Invalidate()
		}
	}
}
