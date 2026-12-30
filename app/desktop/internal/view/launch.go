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
		if a := app; a != nil {
			if l.connected.IsZero() {
				l.connected = c.Now()
			}
			theme = a.theme
			// Let the user start a chat or open settings while a slow first
			// read continues. Explicit destinations take priority immediately.
			left := 1200*time.Millisecond - c.Now().Sub(l.connected)
			switch {
			case left <= 0 || a.assistant != nil || a.settings != nil || a.completions.target.Session != "":
				status = ""
			case a.loadingList:
				status = "正在加载会话…"
			case a.detailLoading:
				status = "正在打开最近的对话…"
			default:
				status = ""
			}
			if status == "" {
				l.done = true
				a.View(c)
				return
			}
			c.After(left)
		}
		t := themeFor(theme, c.Theme())
		c.SetTheme(t)
		ui.Column(c).Key("launch").Fill().Background(t.Background).ZIndex(1).
			Transition(ui.ElementTransition{Exit: &ui.Motion{}, Duration: 200 * time.Millisecond}).
			Children(func() {
				dragBand(c)
				ui.Column(c).Fill().Center().Padding(0, 36, 54, 36).Children(func() {
					if failure == nil {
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
					launchProgress(c)
					ui.Text(c, status).Role(ui.RoleStatus).FontSize(13).TextColor(t.TextMuted)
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
			name := engineLabel(agent.id)
			if agent.id == "agy" {
				name = "Antigravity"
			}
			ui.Text(c, name).Absolute().Left(x - 50).Top(y - 50*scale).Width(100).
				FontSize(max(10, 12*scale)).FontWeight(500).TextAlign(ui.Center).TextColor(t.TextMuted)
			icon := resources.EngineIcon(agent.id)
			size := 50 * scale
			tile := ui.Box(c).Absolute().Left(x-size/2).Top(y-size/2).Size(size, size).
				Radius(13*scale).Background(t.Surface).Shadow(0, 4*scale, 14*scale, 0, tint(agent.color, 0.2))
			if agent.id == "grok" {
				icon = resources.GrokMark
				tile.Background(ui.Hex("#20242A"))
				size *= 0.62
			}
			tile.Center().Children(func() {
				ui.Image(c, icon).Size(size, size).Radius(12 * scale)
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
