//go:build darwin || linux

package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/workspace"
)

// Policy belongs to one local project. Empty CLI names never authorize a
// transfer to an external provider.
type Policy struct {
	Mode        string `json:"mode"` // Background extraction only: manual (off), local or cli.
	ReviewDaily bool   `json:"review_daily,omitempty"`
	InjectSkill bool   `json:"inject_skill"`
	Recall      bool   `json:"recall"`
	Global      bool   `json:"global"`
	Engine      string `json:"engine,omitempty"`
	Model       string `json:"model,omitempty"`
	Daily       bool   `json:"daily"`
	At          string `json:"at"`
	TidyEngine  string `json:"tidy_engine,omitempty"`
	TidyModel   string `json:"tidy_model,omitempty"`
}

// Older versions represented Skill injection as an extraction choice.
// Translate these values before a book is used or edited, preserving pending work.
func (p Policy) normalized() Policy {
	switch p.Mode {
	case "skill":
		p.Mode, p.InjectSkill = "manual", true
	case "hybrid":
		p.Mode, p.InjectSkill = "cli", true
	case "":
		p.Mode = "manual"
	}
	return p
}

func (p Policy) background() bool { return p.Mode == "local" || p.Mode == "cli" }

func (b Book) Settings() Policy {
	if b.Policy != nil {
		return *b.Policy
	}
	mode := "manual"
	if !b.AutoSince.IsZero() {
		mode = "local"
	}
	return Policy{Mode: mode, InjectSkill: !b.Enabled, Global: !b.Enabled, Recall: true, Daily: true, At: "03:00"}
}

type Action struct {
	Kind    string `json:"kind"`
	Project string `json:"project,omitempty"`
	Enabled bool   `json:"enabled,omitempty"`
	Policy  Policy `json:"policy,omitempty"`
	Global  bool   `json:"global,omitempty"`
	Note    Note   `json:"note,omitempty"`
}
type Snapshot struct {
	Spaces         []Space  `json:"spaces"`
	DefaultEnabled bool     `json:"default_enabled"`
	Defaults       Policy   `json:"defaults"`
	Index          string   `json:"index"`
	Book           Book     `json:"book"`
	Settings       Policy   `json:"settings"`
	Global         []Note   `json:"global"`
	Projects       []string `json:"projects"`
	Pending        int      `json:"pending"`
	LocalModel     bool     `json:"local_model"`
}

func globalStore(root string) Store {
	return Store{GlobalScope, filepath.Join(root, "memory", "global.json")}
}

func stores(root string) []Store {
	dir := filepath.Join(root, "memory")
	entries, _ := os.ReadDir(dir)
	var result []Store
	g := globalStore(root)
	if _, err := os.Stat(g.path); err == nil {
		result = append(result, g)
	}
	reg, err := workspace.Open(root)
	if err != nil {
		return result
	}
	ids := map[string]bool{}
	for _, w := range reg.List() {
		ids[workspacePrefix+w.ID] = true
	}
	for _, entry := range entries {
		if len(entry.Name()) != 69 || !strings.HasSuffix(entry.Name(), ".json") || !entry.Type().IsRegular() {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		data, err := os.ReadFile(path)
		var head struct{ Project string }
		if err != nil || len(data) > maxFile || json.Unmarshal(data, &head) != nil {
			continue
		}
		if !ids[head.Project] && (!filepath.IsAbs(head.Project) || reg.Resolve(head.Project) != "") {
			continue
		}
		if projectStore(root, head.Project).path == path {
			result = append(result, Store{head.Project, path})
		}
	}
	return result
}
func localRuntime() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	path := filepath.Join(home, ".local/share/oneagent/memory-mlx/offline")
	for _, file := range []string{"venv/bin/python", "model/model.safetensors"} {
		if _, err = os.Stat(filepath.Join(path, file)); err != nil {
			return ""
		}
	}
	return path
}
func (s Store) configure(ctx context.Context, enabled bool, p Policy) error {
	p = p.normalized()
	if !slices.Contains([]string{"manual", "cli", "local"}, p.Mode) {
		return errors.New("未知的轮后提取方式")
	}
	if _, err := time.Parse("15:04", p.At); err != nil || len(p.At) != 5 {
		return errors.New("请按 HH:MM 填写整理时间")
	}
	if p.ReviewDaily && (!p.background() || !p.Daily) {
		return errors.New("每日复盘需要开启定时整理并选择提取模型")
	}
	if enabled && p.Mode == "cli" {
		if err := checkEngine(p.Engine); err != nil {
			return err
		}
	}
	if enabled && p.Daily && p.TidyEngine != "" {
		if err := checkEngine(p.TidyEngine); err != nil {
			return err
		}
	}
	if enabled && p.Mode == "local" && localRuntime() == "" {
		return errors.New("本机未安装 MLX 记忆模型")
	}
	_, err := s.update(ctx, func(b *Book) error {
		prev := b.Settings()
		if !enabled || !p.background() {
			b.AutoSince = time.Time{}
		} else if b.AutoSince.IsZero() || prev.ReviewDaily != p.ReviewDaily || prev.Mode != p.Mode || prev.Engine != p.Engine || prev.Model != p.Model {
			// Never send queued local data to a newly selected provider.
			b.AutoSince = time.Now().UTC()
		}
		b.Follow = false
		b.Enabled, b.Policy = enabled, &p
		b.Failure = ""
		b.RetryAt = time.Time{}
		return nil
	})
	return err
}

func (s Store) edit(ctx context.Context, a Action) error {
	_, err := s.update(ctx, func(b *Book) error {
		n := a.Note
		i := slices.IndexFunc(b.Notes, func(old Note) bool { return old.Key == n.Key })
		if i < 0 && !n.Updated.IsZero() || i >= 0 && !b.Notes[i].Updated.Equal(n.Updated) {
			return errors.New("记忆已有变化，请刷新后重试")
		}
		switch a.Kind {
		case "save":
			b.put(n.Key, n.Text, n.Pinned)
		case "forget":
			if i < 0 {
				return errors.New("记忆不存在")
			}
			b.forget(i)
		case "pin":
			if i < 0 {
				return errors.New("记忆不存在")
			}
			old := b.Notes[i]
			old.Pinned = !old.Pinned
			old.Dormant = false
			old.Updated = time.Now().UTC()
			b.Notes = append([]Note{old}, slices.Delete(b.Notes, i, i+1)...)
		default:
			return errors.New("未知的记忆操作")
		}
		return nil
	})
	return err
}

func Manage(ctx context.Context, root string, a Action) (Snapshot, error) {
	out := Snapshot{LocalModel: localRuntime() != ""}
	if a.Project == "" && a.Kind == "read" {
		a.Project = GlobalScope
	}
	s, err := scopeStore(root, a.Project)
	if err != nil {
		return out, err
	}
	g := globalStore(root)
	switch a.Kind {
	case "read":
	case "follow":
		err = s.follow(ctx)
	case "configure":
		if a.Project == GlobalScope && a.Policy.normalized().background() {
			return out, errors.New("全局默认设置不支持轮后提取")
		}
		err = s.configure(ctx, a.Enabled, a.Policy)
	case "tidy":
		err = s.consolidate(ctx, false)
	default:
		target := s
		if a.Global {
			target = g
		}
		err = target.edit(ctx, a)
	}
	if err != nil {
		return out, err
	}
	if out.Book, err = s.Read(); err != nil {
		return out, err
	}
	global, err := g.Read()
	if err != nil {
		return out, fmt.Errorf("读取全局记忆: %w", err)
	}
	out.Global = global.Notes
	out.DefaultEnabled, out.Defaults = global.Enabled, global.Settings()
	out.Index = s.IndexPath()
	reg, err := workspace.Open(root)
	if err != nil {
		return out, err
	}
	for _, w := range reg.List() {
		ws, err := workspaceStore(root, w)
		if err != nil {
			return out, err
		}
		b, err := ws.Read()
		if err != nil {
			return out, err
		}
		out.Spaces = append(out.Spaces, Space{ws.project, w.Name, w.Path, b.Enabled, b.Follow})
	}
	for _, existing := range stores(root) {
		if filepath.IsAbs(existing.project) {
			out.Projects = append(out.Projects, existing.project)
		}
	}
	out.Settings = out.Book.Settings()
	files, _ := os.ReadDir(s.QueueDir())
	out.Pending = len(files)
	return out, nil
}
