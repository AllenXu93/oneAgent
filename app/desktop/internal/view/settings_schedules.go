package view

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

type schedulePage struct {
	rules                          []store.Schedule
	history                        []store.ScheduleRun
	selected, confirm, filter, err string
	draft                          *store.Schedule
	start, zone                    string
	locations                      map[string]*time.Location
	busy, loaded                   bool
}

type scheduleSource interface {
	Schedules(context.Context, store.ScheduleRequest) (store.ScheduleReply, error)
}

func (a *App) scheduleAction(action, id string, rule *store.Schedule) {
	s := a.settings
	p := &s.schedules
	if p.busy {
		return
	}
	src, ok := a.src.(scheduleSource)
	if !ok {
		p.err = "定时任务需要网关连接"
		return
	}
	p.busy, p.err, p.confirm = true, "", ""
	req := store.ScheduleRequest{Action: action, ID: id, Rule: rule}
	a.background(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		out, err := src.Schedules(ctx, req)
		var zone string
		locations := map[string]*time.Location{}
		if action == "list" {
			zone = scheduleZone()
			locations[zone], _ = time.LoadLocation(zone)
		}
		if out.Rule.Zone != "" {
			locations[out.Rule.Zone], _ = time.LoadLocation(out.Rule.Zone)
		}
		for _, r := range out.Rules {
			if r.Zone != "" && locations[r.Zone] == nil {
				locations[r.Zone], _ = time.LoadLocation(r.Zone)
			}
		}
		a.onMain(func() {
			if a.settings != s {
				return
			}
			p.busy = false
			if err != nil {
				p.err = err.Error()
				if action == "create" {
					p.err += "。若连接中断，请刷新确认后再试"
				}
				if a.win != nil {
					a.win.Invalidate()
				}
				return
			}
			if action == "list" || p.locations == nil {
				p.locations = locations
			} else {
				for name, loc := range locations {
					p.locations[name] = loc
				}
			}
			switch action {
			case "list":
				p.zone = zone
				p.rules, p.loaded, p.selected = out.Rules, true, ""
			case "runs":
				p.selected, p.history = id, out.Runs
			case "create":
				p.rules = append([]store.Schedule{out.Rule}, p.rules...)
				p.draft = nil
				p.filter = ""
			default:
				for i, r := range p.rules {
					if r.ID != id {
						continue
					}
					if action == "delete" {
						p.rules = append(p.rules[:i], p.rules[i+1:]...)
						if p.selected == id {
							p.selected = ""
						}
					} else {
						p.rules[i] = out.Rule
					}
					break
				}
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	})
}

func scheduleZone() string {
	name := os.Getenv("TZ")
	if name == "" {
		target, _ := filepath.EvalSymlinks("/etc/localtime")
		_, name, _ = strings.Cut(target, "/zoneinfo/")
	}
	if _, err := time.LoadLocation(name); err != nil || name == "" || name == "Local" {
		return "UTC"
	}
	return name
}

const scheduleLayout = "2006-01-02 15:04"

func scheduleStatus(r store.Schedule) string {
	if r.Paused {
		return "已暂停"
	}
	if r.NextAt == nil {
		return "已结束"
	}
	return "待运行"
}

func (p *schedulePage) scheduleTime(at time.Time, zone string) string {
	loc := p.locations[zone]
	if loc == nil {
		loc = time.UTC
	}
	return at.In(loc).Format(scheduleLayout)
}

func (a *App) settingsSchedules(c *ui.Context) {
	p, t := &a.settings.schedules, c.Theme()
	ink := a.colors(c).action
	repeats := map[string]string{"once": "一次", "daily": "每天", "weekly": "每周"}
	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
		if ui.Button(c, "新建任务").Disabled(p.busy || p.draft != nil || !p.loaded).Clicked() {
			r := &store.Schedule{Zone: p.zone, Repeat: "once"}
			if row, ok := a.session(a.selected); ok && row.NativeID != "" && row.Machine != "" {
				r.Machine = row.Machine
				r.Session = store.Ref{Machine: row.Machine, Engine: row.Engine, NativeID: row.NativeID}.String()
			}
			p.draft = r
			p.start = p.scheduleTime(time.Now().Add(time.Hour), r.Zone)
		}
		if ui.Button(c, "刷新").Disabled(p.busy).Clicked() {
			a.scheduleAction("list", "", nil)
		}
		if p.busy {
			ui.Spinner(c).Size(14, 14).Label("正在同步任务")
		}
	})
	if p.err != "" {
		ui.Text(c, p.err).TextColor(t.Danger).FontSize(12)
	}
	if p.draft != nil {
		a.scheduleForm(c, p, repeats)
	}
	if !p.loaded {
		return
	}
	counts := map[string]int{"": len(p.rules)}
	for _, r := range p.rules {
		counts[scheduleStatus(r)]++
	}
	ui.Row(c).Gap(6).Children(func() {
		for _, filter := range []string{"", "待运行", "已暂停", "已结束"} {
			label := filter
			if label == "" {
				label = "全部"
			}
			b := ui.Button(c, fmt.Sprintf("%s  %d", label, counts[filter]))
			if filter == p.filter {
				b.Background(tint(ink, .12)).TextColor(ink)
			}
			if b.Clicked() {
				p.filter = filter
				p.confirm = ""
			}
		}
	})
	if counts[p.filter] == 0 {
		ui.Text(c, "暂无任务").TextColor(t.TextMuted)
	}
	titles := map[string]string{}
	for _, row := range a.sessions {
		if row.Title != "" {
			titles[row.Machine+":"+row.Engine+":"+row.NativeID] = row.Machine + " · " + row.Engine + " · " + row.Title
		}
	}
	for _, r := range p.rules {
		state := scheduleStatus(r)
		if p.filter != "" && p.filter != state {
			continue
		}
		c.Key(r.ID)
		ui.Column(c).FillWidth().Border(1, t.Border).Radius(12).Padding(16).Gap(10).Children(func() {
			ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Center).Children(func() {
				ui.Text(c, r.Name).Grow(1).MinWidth(0).SingleLine().FontSize(15).FontWeight(650).Tooltip(r.Name)
				color := t.TextMuted
				if state == "待运行" {
					color = ink
				}
				ui.Text(c, state).TextColor(color).FontSize(12)
			})
			when := p.scheduleTime(r.StartsAt, r.Zone)
			if r.NextAt != nil && !r.Paused {
				when = "下次 " + p.scheduleTime(*r.NextAt, r.Zone)
			}
			ui.Text(c, repeats[r.Repeat]+" · "+when+" · "+r.Zone).FontSize(12).TextColor(t.TextMuted)
			target := r.Machine + " · " + r.Workspace + " · " + r.Engine
			if r.Session != "" {
				target = r.Session
				if title := titles[r.Session]; title != "" {
					target = title
				}
			}
			ui.Text(c, target).SingleLine().Tooltip(target).FontSize(12).TextColor(t.TextMuted)
			if p.selected == r.ID {
				ui.Text(c, r.Prompt).FontSize(13)
			} else {
				ui.Text(c, r.Prompt).SingleLine().Tooltip(r.Prompt).FontSize(13)
			}
			ui.Row(c).Gap(8).Children(func() {
				if p.confirm == r.ID {
					if ui.Button(c, "取消").Clicked() {
						p.confirm = ""
					}
					if ui.Button(c, "确认删除").Disabled(p.busy).TextColor(t.Danger).Clicked() {
						a.scheduleAction("delete", r.ID, nil)
					}
					return
				}
				if state != "已结束" {
					label, action := "暂停", "pause"
					if r.Paused {
						label, action = "恢复", "resume"
					}
					if ui.Button(c, label).Disabled(p.busy).Clicked() {
						a.scheduleAction(action, r.ID, nil)
					}
				}
				if p.selected == r.ID {
					if ui.Button(c, "收起").Clicked() {
						p.selected = ""
					}
				} else if ui.Button(c, "运行记录").Disabled(p.busy).Clicked() {
					a.scheduleAction("runs", r.ID, nil)
				}
				if ui.Button(c, "删除").Disabled(p.busy).TextColor(t.Danger).Clicked() {
					p.confirm = r.ID
				}
			})
			if p.selected != r.ID {
				return
			}
			if len(p.history) == 0 {
				ui.Text(c, "暂无运行记录").TextColor(t.TextMuted)
			}
			for _, run := range p.history {
				label := map[string]string{"queued": "已入队", "claiming": "接收中", "dispatched": "已交给 Agent", "skipped": "已跳过", "failed": "派发失败", "expired": "已过期", "unknown": "结果未确认"}[run.State]
				if label == "" {
					label = run.State
				}
				ui.Text(c, p.scheduleTime(run.ScheduledAt, r.Zone)+" · "+label+"  "+run.Detail).FontSize(12).TextColor(t.TextMuted)
			}
		})
	}
}

func (a *App) scheduleForm(c *ui.Context, p *schedulePage, repeats map[string]string) {
	r, t := p.draft, c.Theme()
	ui.Column(c).FillWidth().Border(1, t.Border).Radius(12).Gap(12).Padding(16).Children(func() {
		ui.TextInput(c, &r.Name).Label("任务名").Placeholder("任务名").FillWidth().Disabled(p.busy)
		var options []pickOption
		label := "在工作空间新建会话"
		options = append(options, pickOption{label: label, checked: r.Session == ""})
		if r.Session != "" {
			label = r.Session
		}
		for _, row := range a.sessions {
			if row.NativeID == "" || row.Machine == "" {
				continue
			}
			ref := store.Ref{Machine: row.Machine, Engine: row.Engine, NativeID: row.NativeID}.String()
			title := row.Title
			if title == "" {
				title = row.NativeID
			}
			if r.Session == ref {
				label = title + " · " + row.Machine
			}
			options = append(options, pickOption{label: title, note: row.Machine + " · " + row.Engine, value: ref, checked: ref == r.Session})
		}
		a.pickChip(c, "schedule-target", label, "执行位置", pickSpec{large: true, search: true, placeholder: "搜索会话", min: 260, max: 480, triggerMax: 440, sections: []pickSection{{options: options}}}, func(v string) {
			r.Session = v
			if ref, err := store.ParseRef(v); err == nil {
				r.Machine = ref.Machine
				r.Workspace = ""
				r.Engine = ""
			}
		})
		if r.Session == "" {
			ui.Row(c).Gap(8).FillWidth().Children(func() {
				for _, field := range []struct {
					label string
					value *string
				}{{"机器", &r.Machine}, {"工作空间", &r.Workspace}, {"Agent CLI", &r.Engine}} {
					ui.TextInput(c, field.value).Placeholder(field.label).Label(field.label).Grow(1).MinWidth(0).Disabled(p.busy)
				}
			})
		}
		ui.TextArea(c, &r.Prompt).Lines(3, 7).Placeholder("发送给 Agent 的指令").FillWidth().Disabled(p.busy)
		ui.Row(c).FillWidth().Gap(8).Children(func() {
			ui.TextInput(c, &p.start).Grow(1).MinWidth(0).Label("首次运行").Placeholder("YYYY-MM-DD HH:mm").Disabled(p.busy)
			ui.TextInput(c, &r.Zone).Grow(1).MinWidth(0).Label("时区").Placeholder("Asia/Shanghai").Disabled(p.busy)
		})
		ui.Row(c).Gap(8).Children(func() {
			for _, v := range []string{"once", "daily", "weekly"} {
				b := ui.Button(c, repeats[v]).Disabled(p.busy)
				if r.Repeat == v {
					b.TextColor(a.colors(c).action).Background(tint(a.colors(c).action, .1))
				}
				if b.Clicked() {
					r.Repeat = v
				}
			}
		})
		ui.Row(c).Gap(8).Children(func() {
			if ui.Button(c, "保存任务").Disabled(p.busy || strings.TrimSpace(r.Name) == "" || strings.TrimSpace(r.Prompt) == "").Clicked() {
				loc, err := time.LoadLocation(r.Zone)
				if err != nil || r.Zone == "" || r.Zone == "Local" {
					p.err = "请填写有效时区"
					return
				}
				start, err := time.ParseInLocation(scheduleLayout, p.start, loc)
				if err != nil || !start.After(time.Now()) || start.Format(scheduleLayout) != p.start {
					p.err = "请填写未来时间，格式为 YYYY-MM-DD HH:mm"
					return
				}
				if r.Session == "" && (r.Workspace == "" || r.Machine == "" || r.Engine == "") {
					p.err = "请填写机器、工作空间和 Agent CLI"
					return
				}
				copy := *r
				copy.StartsAt = start
				a.scheduleAction("create", "", &copy)
			}
			if ui.Button(c, "取消").Disabled(p.busy).Clicked() {
				p.draft = nil
				p.err = ""
			}
		})
	})
}
