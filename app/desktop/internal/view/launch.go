package view

import (
	"math"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/resources"
	"github.com/egoist/mygo/ui"
)

// Launch owns the first window frames, including the time before a Source
// exists. Once it hands off to App, refreshes never cover the window again.
type Launch struct {
	connected time.Time
	opening   time.Time
	done      bool
}

func (l *Launch) View(c *ui.Context, app *App, failure error, retry func()) {
	if app != nil && app.win == nil && !l.done {
		app.drainMain()
	}
	ui.Column(c).Fill().Children(func() {
		if l.done {
			app.View(c)
			return
		}
		theme, status := autoPalette, "正在连接本机服务…"
		slow, failed := false, false
		if a := app; a != nil {
			if l.connected.IsZero() {
				l.connected = c.Now()
			}
			theme = a.theme
			// Explicit destinations do not need the session sidebar.
			switch {
			case a.assistant != nil || a.settings != nil || a.completions.target.Session != "":
				status = ""
			case a.loadingList || a.awaitingLocal:
				status = "正在加载本地会话…"
				if a.firstImport {
					status = "正在导入历史会话…"
				}
				failed = a.awaitingLocal && !a.loadingList
				left := 8*time.Second - c.Now().Sub(l.connected)
				slow = left <= 0
				if failed {
					status = "本地会话加载失败"
				} else if !slow {
					c.After(left)
				}
			case a.detailLoading:
				// A slow transcript (possibly remote) must not block a ready list.
				if l.opening.IsZero() {
					l.opening = c.Now()
				}
				left := 1200*time.Millisecond - c.Now().Sub(l.opening)
				if left > 0 {
					status = "正在打开最近的对话…"
					c.After(left)
				} else {
					status = ""
				}
			default:
				status = ""
			}
			if status == "" {
				l.done = true
				a.View(c)
				return
			}
		}
		t := themeFor(theme, c.Theme())
		c.SetTheme(t)
		ui.Column(c).Key("launch").Fill().Background(t.Background).ZIndex(1).
			Transition(ui.ElementTransition{Exit: &ui.Motion{}, Duration: 200 * time.Millisecond}).
			Children(func() {
				dragBand(c)
				ui.Column(c).Fill().Center().Padding(0, 36, 54, 36).Children(func() {
					if failure == nil && !failed {
						launchMark(c, 1, !c.Preferences().ReduceMotion)
					} else {
						ui.Image(c, resources.AppIcon).Size(96, 96)
					}
					ui.Text(c, "oneAgent").FontSize(30).FontWeight(700).LetterSpacing(-1)
					if failure != nil {
						ui.Text(c, "无法连接本机服务").Margin(16, 0, 6, 0).TextColor(t.Danger).Role(ui.RoleStatus)
						ui.Text(c, failure.Error()).MaxWidth(480).FontSize(12).TextAlign(ui.Center).TextColor(t.TextMuted)
						if retry == nil {
							ui.Text(c, "连接中断，稍后自动重试").Margin(16, 0).TextColor(t.TextMuted)
						} else if ui.PrimaryButton(c, "重新连接").Margin(16, 0).Clicked() {
							retry()
						}
						return
					}
					if failed {
						ui.Text(c, status).Role(ui.RoleStatus).FontSize(13).Margin(16, 0, 0, 0).TextColor(t.Danger).Tooltip(app.listErrTip())
					} else {
						launchProgress(c)
						ui.Text(c, status).Role(ui.RoleStatus).FontSize(13).TextColor(t.TextMuted)
					}
					if slow || failed {
						ui.Row(c).Margin(12, 0, 0, 0).Gap(10).Children(func() {
							if ui.Button(c, "继续进入").Clicked() {
								l.done = true
								c.AnimationFrame()
							}
							if ui.PrimaryButton(c, "重试").Clicked() {
								l.connected = c.Now()
								app.retryStartup()
								c.AnimationFrame()
							}
						})
					}
				})
			})
	})
}

// Copies of the same brand marks the sidebar uses. The five branches
// represent supported engines, independent of local installation or login.
var launchAgents = []struct {
	id     string
	dx, dy float32
	color  ui.Color
}{
	{"claude", -208, 68, ui.Hex("#E17B56")},
	{"codex", -114, 130, ui.Hex("#38AD94")},
	{"agy", 0, 158, ui.Hex("#4599ED")},
	{"pi", 114, 130, ui.Hex("#9582EC")},
	{"grok", 208, 68, ui.Hex("#7C94B6")},
}

// The welcome pane reuses the artwork at a smaller size, without animation.
func launchMark(c *ui.Context, scale float32, animate bool) {
	t := c.Theme()
	blue := ui.Hex("#1798DC")
	cx, cy := 250*scale, 210*scale
	ui.Box(c).Size(2*cx, cy+70*scale).Shrink(0).Children(func() {
		ui.Box(c).Fill().Draw(func(p *ui.Painter, r ui.Rect) {
			x, y := r.X+cx, r.Y+cy
			for i, agent := range launchAgents {
				dx, dy := agent.dx*scale, agent.dy*scale
				// Quadratic Bézier with the control point directly below the
				// badge. Evaluate the same curve for the moving point.
				var path ui.Path
				path.MoveTo(x+dx, y-dy).QuadTo(x+dx, y, x, y)
				p.StrokePath(&path, 1.5*scale, tint(agent.color, 0.36))
				u := float32(0.38)
				if animate {
					const period = 1900 * time.Millisecond
					u = float32((p.Now().UnixNano()+int64(i)*int64(period)/int64(len(launchAgents)))%int64(period)) / float32(period)
				}
				px, py := x+dx*(1-u*u), y-dy*(1-u)*(1-u)
				dot := func(radius float32, color ui.Color) {
					d := radius * scale
					p.Fill(ui.Rect{X: px - d, Y: py - d, W: 2 * d, H: 2 * d}, color, d)
				}
				dot(6, tint(agent.color, 0.16))
				dot(2.6, agent.color)
			}
			if animate {
				p.AnimationFrameRate(60)
			}
		})
		for _, agent := range launchAgents {
			x, y := cx+agent.dx*scale, cy-agent.dy*scale
			ui.Text(c, engineLabel(agent.id)).Absolute().Left(x - 50).Top(y - 50*scale).Width(100).
				FontSize(max(10, 12*scale)).FontWeight(500).TextAlign(ui.Center).TextColor(t.TextMuted)
			ui.Box(c).Absolute().Left(x-27*scale).Top(y-27*scale).Size(54*scale, 54*scale).
				Radius(17*scale).Background(t.Surface).Border(1, tint(agent.color, 0.22)).
				Shadow(0, 4*scale, 14*scale, 0, tint(agent.color, 0.13)).Center().Children(func() {
				engineAvatar(c, agent.id, 30*scale)
			})
		}
		ui.Column(c).Absolute().Left(cx-70*scale).Top(cy-70*scale).Size(140*scale, 140*scale).
			Radius(70 * scale).Center().Background(tint(blue, 0.06)).Children(func() {
			ui.Column(c).Size(114*scale, 114*scale).Radius(57 * scale).Center().Background(tint(blue, 0.10)).Children(func() {
				ui.Image(c, resources.AppIcon).Size(100*scale, 100*scale)
			})
		})
	})
}

// A moving segment indicates activity without pretending to know a percentage.
func launchProgress(c *ui.Context) {
	blue := ui.Hex("#1798DC")
	animate := !c.Preferences().ReduceMotion
	ui.Box(c).Size(156, 3).Margin(24, 0, 14, 0).Radius(2).Background(tint(blue, 0.14)).
		Draw(func(p *ui.Painter, r ui.Rect) {
			x := float32(54)
			if animate {
				const cycle = 1800 * time.Millisecond
				phase := float64(p.Now().UnixNano()%int64(cycle)) / float64(cycle)
				x *= 1 - float32(math.Cos(2*math.Pi*phase))
				p.AnimationFrameRate(60)
			}
			p.Fill(ui.Rect{X: r.X + x, Y: r.Y, W: 48, H: r.H}, blue, 2)
		})
}
