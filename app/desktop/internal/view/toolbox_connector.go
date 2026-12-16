package view

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

type catalogEntry struct {
	name  string
	count int
}

// Only enrich namespaces already present in this conversation. A cached
// catalog may be newer than the transcript and is not connection status.
func readAppCatalog(home string) map[string]catalogEntry {
	if !filepath.IsAbs(home) {
		return nil
	}
	root, err := os.OpenRoot(filepath.Join(home, "cache", "codex_apps_tools"))
	if err != nil {
		return nil
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		return nil
	}
	defer dir.Close()
	entries, _ := dir.ReadDir(256)
	var newest time.Time
	var path string
	const limit = 16 << 20
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		info, err := entry.Info()
		if err == nil && info.Size() < limit && info.ModTime().After(newest) {
			path, newest = entry.Name(), info.ModTime()
		}
	}
	if path == "" {
		return nil
	}
	f, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	var data struct {
		Tools []struct {
			Server    string `json:"server_name"`
			Namespace string `json:"tool_namespace"`
			Name      string `json:"connector_name"`
			Tool      string `json:"tool_name"`
		}
	}
	if json.NewDecoder(io.LimitReader(f, limit)).Decode(&data) != nil {
		return nil
	}
	out := map[string]catalogEntry{}
	seen := map[[2]string]bool{}
	for _, t := range data.Tools {
		id := [2]string{t.Namespace, t.Tool}
		if t.Server != "codex_apps" || t.Namespace == "" || t.Tool == "" || seen[id] {
			continue
		}
		seen[id] = true
		out[t.Namespace] = catalogEntry{t.Name, out[t.Namespace].count + 1}
	}
	return out
}

type connectorRow struct {
	id, name, status string
	tools, calls     map[string]bool
	cached           int
}

func (b *sessionToolbox) connectorRows(servers []engine.ContextServer) []connectorRow {
	inv := b.inventory()
	byID := map[string]*connectorRow{}
	get := func(id string) *connectorRow {
		id = strings.TrimPrefix(id, "mcp__")
		if row := byID[id]; row != nil {
			return row
		}
		row := &connectorRow{id: id, name: strings.TrimPrefix(id, "codex_apps__"), tools: map[string]bool{}, calls: map[string]bool{}}
		if b.local != nil {
			entry := b.local.catalog[id]
			row.cached = entry.count
			if entry.name != "" {
				row.name = entry.name
			}
		}
		byID[id] = row
		return row
	}
	for _, s := range servers {
		if s.Name != "" {
			get(s.Name).status = s.Status
		}
	}
	// Codex world_state contains service namespaces, including multi-part
	// names. Claude's tool inventory contains individual qualified tools.
	if b.engine == "codex" {
		for _, ns := range inv.MCP {
			get(ns)
		}
	}
	add := func(raw string, call bool) {
		id, tool := raw, ""
		for _, sep := range []string{"__", ".", ":"} {
			if rest, ok := strings.CutPrefix(raw, "mcp"+sep); ok {
				id, tool, _ = strings.Cut(rest, sep)
				if sep == "__" && id == "codex_apps" {
					if app, fn, ok := strings.Cut(tool, sep); ok && byID[id+sep+app] != nil {
						id, tool = id+sep+app, fn
					}
				}
				break
			}
		}
		if id == "" {
			return
		}
		row := get(id)
		if tool == "" {
			return
		}
		if call {
			row.calls[tool] = true
		} else {
			row.tools[tool] = true
		}
	}
	if b.engine != "codex" {
		for _, name := range inv.MCP {
			add(name, false)
		}
	}
	for _, name := range inv.MCPTools {
		add(name, false)
	}
	for _, calls := range [][]string{inv.MCPCalls, b.tools} {
		for _, name := range calls {
			add(name, true)
		}
	}
	rows := make([]connectorRow, 0, len(byID))
	for _, row := range byID {
		rows = append(rows, *row)
	}
	slices.SortFunc(rows, func(a, b connectorRow) int {
		if n := cmp.Compare(strings.ToLower(a.name), strings.ToLower(b.name)); n != 0 {
			return n
		}
		return cmp.Compare(a.id, b.id)
	})
	return rows
}

func (b *sessionToolbox) connectors(c *ui.Context, servers []engine.ContextServer) {
	rows := b.connectorRows(servers)
	summary := fmt.Sprintf("%d 个服务", len(rows))
	if len(rows) == 0 {
		summary = "暂无上报"
	}
	b.disclosure(c, globeMark, "Connector", summary, func() {
		t := c.Theme()
		if len(rows) == 0 {
			boxNote(c, "会话没有上报 MCP 服务")
		}
		for _, r := range rows {
			badge, tip := "数量未知", r.id
			switch {
			case r.cached > 0:
				badge = fmt.Sprintf("%d 个工具", r.cached)
				tip += " · 本机最近缓存的工具目录"
			case len(r.tools) > 0:
				badge = fmt.Sprintf("%d 个工具", len(r.tools))
				tip += " · 会话上报的工具"
			case len(r.calls) > 0:
				badge = fmt.Sprintf("已用 %d 个工具", len(r.calls))
			}
			color := t.Accent
			if r.status != "" {
				tip += " · " + r.status
				if r.status == "connected" {
					color = t.Success
				} else {
					color = t.Warning
				}
			}
			ui.Row(c).FillWidth().Padding(6, 7).AlignItems(ui.Center).Gap(9).Tooltip(tip).Children(func() {
				ui.Box(c).Size(25, 25).Center().Radius(7).Background(tint(color, .10)).Children(func() {
					ui.Icon(c, globeMark).Size(14, 14).TextColor(color)
				})
				ui.Text(c, r.name).FontSize(13).FontWeight(550).SingleLine().TruncateMiddle().Grow(1).MinWidth(0)
				ui.Text(c, badge).FontSize(11.5).TextColor(t.TextMuted).SingleLine().Shrink(0)
			})
		}
	})
}
