package view

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
	"github.com/egoist/mygo/ui"
)

func (st *assistantState) selectHost(id string) {
	if st.hostID == id {
		return
	}
	if st.hostDrafts == nil {
		st.hostDrafts = make(map[string]map[string]*string)
	}
	st.hostDrafts[st.hostID] = st.drafts
	st.hostID = id
	st.drafts = st.hostDrafts[id]
	if st.drafts == nil {
		st.drafts = map[string]*string{}
		st.hostDrafts[id] = st.drafts
	}
	st.cwd = ""
	st.allSessions = false
	st.directory = nil
	st.profile = nil
	st.edit = nil
	st.models = nil
	st.retry = gatewayapi.AssistantRequest{}
	st.data = gatewayapi.AssistantSnapshot{}
	st.list = ui.ListState{}
	st.traceID = ""
	st.peerKey = ""
	st.overviewTab = ""
	st.originalID = ""
}

func assistantLocation(h *gatewayapi.AssistantHost, th gatewayapi.AssistantThread) string {
	path := th.CWD
	if path == "" {
		path = "助理专用目录"
	}
	return h.Machine + " · " + path
}

func shortAssistantLocation(h *gatewayapi.AssistantHost, th gatewayapi.AssistantThread) string {
	name, _, _ := strings.Cut(h.Machine, ".")
	if h.Local {
		name = "本机"
	}
	if th.CWD == "" {
		return name
	}
	return name + " · " + filepath.Base(th.CWD)
}

func (a *App) assistantHosts(c *ui.Context, st *assistantState, creating bool) {
	if len(st.hosts) == 0 {
		return
	}
	label := "原共享助理"
	if st.hostID != "" {
		label = "机器离线"
	}
	for _, h := range st.hosts {
		if h.ID == st.hostID {
			label = h.Machine
			if h.Local {
				label += " · 本机"
			}
		}
	}
	if creating {
		ui.Text(c, "运行机器").FontSize(13).FontWeight(600)
	}
	ui.Button(c, label+"  ▾").Height(27).FontSize(12).Padding(3, 9).Disabled(st.busy).PopoverMenuButton(func(m *ui.Menu) {
		pick := func(name, id string) {
			if m.Item(name).ID("host-"+id).Chosen() && id != st.hostID {
				st.selectHost(id)
				a.askAssistant(gatewayapi.AssistantRequest{Op: "list"})
			}
		}
		for _, h := range st.hosts {
			name := h.Machine
			if h.Local {
				name += " · 本机"
			}
			for _, other := range st.hosts {
				if other.Machine == h.Machine && other.ID != h.ID {
					name += " · " + h.ID[:min(6, len(h.ID))]
					break
				}
			}
			pick(name, h.ID)
		}
		if st.legacy {
			pick("原共享助理", "")
		}
	})
}

func (a *App) assistantWorkspace(c *ui.Context, st *assistantState) {
	t := c.Theme()
	if h := st.data.Host; h != nil {
		label := "机器默认模型 · " + h.Model
		if !h.Ready {
			label += "（尚未配置或启用）"
		}
		ui.Text(c, label).FontSize(12).TextColor(t.TextMuted)
	}
	browse := func(dir, cursor string) {
		a.askAssistant(gatewayapi.AssistantRequest{Op: "directories", CWD: dir, Cursor: cursor})
	}
	path := st.cwd
	if path == "" {
		path = "助理专用目录"
	}
	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, path).FontSize(13).Grow(1).MinWidth(0).SingleLine().Tooltip(path)
		if ui.Button(c, "浏览目录").Height(26).FontSize(12).Disabled(st.busy).Clicked() {
			browse("", "")
		}
		if st.cwd != "" && ui.Button(c, "专用目录").Height(26).FontSize(12).Disabled(st.busy).Clicked() {
			st.cwd = ""
			st.directory = nil
		}
	})
	if page := st.directory; page != nil {
		ui.Row(c).Gap(6).Children(func() {
			if page.Path != "" {
				if ui.Button(c, "上一级").Disabled(st.busy).Clicked() {
					browse(page.Parent, "")
				}
				if ui.Button(c, "使用此目录").Disabled(st.busy).Clicked() {
					st.cwd = page.Path
					st.directory = nil
				}
			}
			if ui.Button(c, "收起").Disabled(st.busy).Clicked() {
				st.directory = nil
			}
		})
		ui.Text(c, page.Path).FontSize(12).TextColor(t.TextMuted)
		ui.Scroll(c).FillWidth().Height(150).Children(func() {
			ui.Column(c).FillWidth().Gap(3).Children(func() {
				if len(page.Entries) == 0 {
					ui.Text(c, "没有可浏览的子目录").TextColor(t.TextMuted)
				}
				for _, name := range page.Entries {
					if ui.Button(c, name+"  ›").FontSize(12).Height(25).Disabled(st.busy).Clicked() {
						browse(filepath.Join(page.Path, name), "")
					}
				}
				if page.Next != "" && ui.Button(c, "下一页").Disabled(st.busy).Clicked() {
					browse(page.Path, page.Next)
				}
			})
		})
	}
	if st.data.Local {
		ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Switch(c, &st.allSessions).Disabled(st.busy)
			ui.Text(c, "允许只读查询所有已连接机器的会话").FontSize(12)
		})
	}
	if !st.allSessions {
		label := "仅查询此目录和子目录的本机会话"
		if st.cwd == "" {
			label = "专用目录不读取项目会话。如需跟进项目，请选择工作目录。"
		}
		ui.Text(c, label).FontSize(12).TextColor(t.TextMuted)
	}
}

type assistantInstaller interface {
	AssistantLoginAvailable() bool
	InstallAssistantLogin(context.Context) error
}

func (a *App) assistantLogin(c *ui.Context, st *assistantState) {
	source, ok := a.src.(assistantInstaller)
	if !ok {
		return
	}
	ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
		hint := "随登录启动后，关闭窗口也能持续跟进。启用时会重启本机服务。"
		if !st.data.Local {
			hint = "使用随包 daemon 托管本机助理。启用后将更新登录项并重启本机服务。"
		}
		ui.Text(c, hint).FontSize(12).Grow(1).TextColor(c.Theme().TextMuted)
		if ui.Button(c, "启用常驻").Height(26).Disabled(st.busy).Clicked() {
			st.busy = true
			st.generation++
			a.background(func() {
				ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
				defer stop()
				err := source.InstallAssistantLogin(ctx)
				a.onMain(func() {
					if a.assistant != st {
						return
					}
					st.busy = false
					if err != nil {
						st.err = err.Error()
						return
					}
					st.discovered = false
					st.selectHost("")
					a.askAssistant(gatewayapi.AssistantRequest{Op: "list"})
				})
			})
		}
	})
}
