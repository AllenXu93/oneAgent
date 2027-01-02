package view

import (
	"slices"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/tree"
	"github.com/egoist/mygo/ui"
)

var splitAgentMark = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24">
<g fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">
<rect x="3" y="4" width="18" height="16" rx="3"/><path d="M12 4v16M5.8 9h3.4M6 12h2M15 9h3M15 12h2"/></g></svg>`))

type sessionTarget int

const (
	switchHere sessionTarget = iota
	switchNewTab
	switchBeside
)

type sessionTabs struct {
	keys        []string
	index       map[string]int
	rev         uint64
	right       string
	target      sessionTarget
	searchInTab bool // ordinary search defaults to side-by-side when space permits
	reveal      string
	preview     *sideConversation
	searchHit   *messageHit // selected excerpt only, never the entire results slice
	ratio       float32
	// Width assigned during the current frame, shared by the header and composer.
	mainWidth     float32
	foldedSidebar bool
}

func (a *App) tabsAvailable() bool {
	return a.board == nil && a.selected != "" && a.newChat == nil && a.assistant == nil && a.recap == nil && a.settings == nil && !a.isReadingPaper() && a.reviews.overview.NativeID == "" && a.shellAt(a.selected) == nil
}

func (a *App) tabSession(key string) (model.Session, bool) {
	s, ok := a.listedSession(key)
	return s, ok && !s.Archived && !completionOnly(s) && a.shellAt(key) == nil
}

// Unlike session, this excludes details that outlived their catalog entry.
func (a *App) listedSession(key string) (model.Session, bool) {
	t := &a.tabs
	if t.index == nil || t.rev != a.sessionsRev {
		t.index = make(map[string]int, len(a.sessions))
		for i := range a.sessions {
			t.index[a.sessions[i].Key] = i
		}
		t.rev = a.sessionsRev
	}
	if i, ok := t.index[key]; ok && i < len(a.sessions) && a.sessions[i].Key == key {
		return a.sessions[i], true
	}
	return model.Session{}, false
}

func (a *App) chooseSessionFor(target sessionTarget) {
	a.tabs.target = target
	a.tabs.searchInTab = false
	a.stopMessageSearch()
	a.includeMessages = false
	a.switchList = ui.ListState{}
	a.switchRows = a.homeSessions()
	if target != switchHere {
		a.switchRows = slices.DeleteFunc(a.switchRows, func(s model.Session) bool {
			return s.Key == a.selected || s.Archived || completionOnly(s) || a.shellAt(s.Key) != nil
		})
	}
	a.pickOpen, a.pickQuery, a.pickIndex, a.pickReveal = "switch-session", "", 0, 0
	a.invalidate()
}

func (a *App) openTab(key string, target sessionTarget) bool {
	return a.openTabAt(key, target, nil)
}

func (a *App) openTabAt(key string, target sessionTarget, hit *messageHit) bool {
	if _, ok := a.tabSession(key); !ok || !a.tabsAvailable() || key == a.selected {
		return false
	}
	if _, ok := a.tabSession(a.selected); !ok {
		return false
	}
	t := &a.tabs
	if len(t.keys) == 0 {
		t.keys = []string{a.selected}
	}
	if !slices.Contains(t.keys, key) {
		t.keys = append(t.keys, key)
	}
	if target == switchBeside {
		if a.btw != nil {
			a.btw.collapsed = true
		}
		// Explicitly opening a peer takes the right pane. A file or diff
		// opened later can still suspend the pair as usual.
		a.closeTurnResult()
		a.filePane = nil
		t.searchHit = hit
		if t.preview != nil {
			t.preview.matchShown = false
		}
		t.right = key
		t.reveal = key
		if !a.sidebarCollapsed && a.layoutWidth > 0 && a.layoutWidth-a.sidebarWidth < minSessionPair {
			t.foldedSidebar = true
			a.sidebarCollapsed = true
		}
	} else if hit != nil {
		a.openMessageHit(*hit)
	} else {
		a.openSession(key)
	}
	a.invalidate()
	return true
}

// A regular sidebar selection replaces only the foreground tab. Activating
// the peer swaps roles. Only the main pane owns the editable conversation.
func (a *App) tabSelected(key string) {
	t := &a.tabs
	if len(t.keys) == 0 || key == a.selected {
		return
	}
	if key == t.right {
		t.searchHit = nil
		t.right = a.selected
		t.stopPreview()
	}
	if !slices.Contains(t.keys, key) {
		if n := slices.Index(t.keys, a.selected); n >= 0 {
			t.keys[n] = key
		} else {
			t.keys = append(t.keys, key)
		}
	}
	t.reveal = key
}

func (a *App) exitPair() {
	t := &a.tabs
	t.searchHit = nil
	t.right = ""
	t.stopPreview()
	if t.foldedSidebar {
		a.sidebarCollapsed = false
		t.foldedSidebar = false
	}
}

func (a *App) closeTab(key string) {
	t := &a.tabs
	index := slices.Index(t.keys, key)
	if index < 0 {
		return
	}
	t.keys = slices.Delete(t.keys, index, index+1)
	if key == t.right {
		a.exitPair()
	}
	if key == a.selected && len(t.keys) > 0 {
		next := t.keys[min(index, len(t.keys)-1)]
		if next == t.right {
			a.exitPair()
		}
		a.openSession(next)
	}
	if len(t.keys) < 2 {
		t.keys = nil
		t.index = nil
		a.exitPair()
	}
	a.invalidate()
}

func (a *App) pruneTabs() {
	t := &a.tabs
	if len(t.keys) == 0 {
		return
	}
	t.keys = slices.DeleteFunc(t.keys, func(key string) bool { _, ok := a.tabSession(key); return !ok })
	if len(t.keys) < 2 {
		t.keys = nil
		t.index = nil
	}
	if !slices.Contains(t.keys, t.right) {
		a.exitPair()
	}
}

func (a *App) cycleTab(step int) {
	keys := a.tabs.keys
	if len(keys) < 2 {
		return
	}
	n := slices.Index(keys, a.selected)
	if n >= 0 {
		a.openSession(keys[(n+step+len(keys))%len(keys)])
		a.invalidate()
	}
}

func (a *App) sessionTabBar(c *ui.Context) {
	t := &a.tabs
	th := c.Theme()
	ink := a.colors(c).action
	width := a.sessionPanesTotalWidth(c)
	itemWidth := max(154, min(226, (width-86)/float32(len(t.keys))))
	ui.Row(c).FillWidth().Height(39).Padding(4, 8, 0, 8).Gap(5).AlignItems(ui.Center).Background(a.colors(c).sidebar).DragWindow().Children(func() {
		ui.ScrollHorizontal(c).Grow(1).MinWidth(0).Height(35).Children(func() {
			ui.Row(c).Gap(3).Children(func() {
				for _, key := range t.keys {
					s, ok := a.tabSession(key)
					if !ok {
						continue
					}
					title := tree.AgentLabel(s)
					if title == "" {
						title = "未命名会话"
					}
					active := key == a.selected
					c.Key(key)
					tab := ui.Row(c).Width(itemWidth).Height(34).AlignItems(ui.Center).Padding(0, 5, 0, 0).Radius(8)
					if active {
						tab.Background(th.Background).Border(1, th.Border)
					} else if tab.Hovered() {
						tab.Background(th.SurfaceHover)
					} else if key == t.right {
						tab.Background(tint(ink, .075))
					}
					if key == t.reveal {
						tab.ScrollIntoView()
						t.reveal = ""
					}
					closeTab, activate := false, false
					tab.Children(func() {
						body := ui.ButtonBase(c).Grow(1).Shrink(1).MinWidth(0).Height(32).Gap(6).Padding(0, 4, 0, 9).AlignItems(ui.Center).Label("标签 · " + title).AccessSelected(active).Tooltip(a.sessionTip(&s))
						body.Children(func() {
							engineAvatar(c, s.Engine, 15)
							label := ui.Text(c, title).FontSize(12).SingleLine().Grow(1).Shrink(1).MinWidth(0)
							if active {
								label.FontWeight(600).TextColor(th.Text)
							} else {
								label.TextColor(th.TextMuted)
							}
							if key == t.right {
								ui.Icon(c, splitAgentMark).Size(13, 13).TextColor(ink).Label("右侧会话")
							} else {
								a.sessionStateMark(c, &s)
							}
						})
						activate = body.Clicked()
						x := ui.ButtonBase(c).Size(20, 22).Radius(5).Label("关闭标签 · " + title).Tooltip("关闭标签，保留会话和草稿").Center()
						if x.Hovered() {
							x.Background(tint(th.Text, .09))
						}
						x.Children(func() { ui.Icon(c, xMark).Size(10, 10).TextColor(th.TextMuted) })
						closeTab = x.Clicked()
					})
					if closeTab {
						a.closeTab(key)
						break
					}
					if activate && !active {
						a.openSession(key)
						break
					}
				}
			})
		})
		if a.headerGlyph(c, plusMark, "新标签页", th.TextMuted, false).Tooltip("选择会话在新标签页打开").Clicked() {
			a.chooseSessionFor(switchNewTab)
		}
		if a.headerGlyph(c, splitAgentMark, "切换分屏", th.TextMuted, t.right != "").Tooltip("并排查看或退出分屏").Clicked() {
			if t.right != "" {
				a.exitPair()
			} else {
				for _, k := range t.keys {
					if k != a.selected {
						a.openTab(k, switchBeside)
						break
					}
				}
			}
		}
	})
}

const minSessionPair = 740

func (a *App) prepareSessionPair(width float32) {
	t := &a.tabs
	t.mainWidth = 0
	// The same follower and split layout serve assistant sources and search.
	// The assistant owns only its target, never the regular tab selection.
	var s model.Session
	var ok bool
	if width >= minSessionPair && !a.hasSidePane() {
		if st := a.assistant; st != nil {
			if st.peerKey != "" {
				s, ok = a.listedSession(st.peerKey)
				if !ok {
					st.peerKey = ""
				}
			}
		} else if t.right != "" && a.tabsAvailable() && t.right != a.selected {
			s, ok = a.tabSession(t.right)
		}
	}
	if !ok {
		t.stopPreview()
		return
	}
	if t.ratio == 0 {
		t.ratio = .55
	}
	t.mainWidth = clampFloat32((width-1)*t.ratio, 410, width-321)
	if t.preview == nil || t.preview.session.Key != s.Key {
		t.stopPreview()
		a.startSideConversation(s)
	} else {
		t.preview.session = s
	}
}
