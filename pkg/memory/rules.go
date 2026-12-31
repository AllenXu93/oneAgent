//go:build darwin || linux

package memory

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"time"
)

// Only global.json owns the selection and policy. The allowlist survives
// switching to all workspaces. Notes never move between books.
type Selection struct {
	Keys      []string  `json:"keys"`
	Since     time.Time `json:"since"`
	IdleSince time.Time `json:"idle_since"`
}

func (s Store) rules(ctx context.Context, enabled bool, keys []string, p Policy) error {
	if s.project != GlobalScope {
		return errors.New("请在记忆设置中保存统一规则")
	}
	keys = slices.Clone(keys)
	slices.Sort(keys)
	keys = slices.Compact(keys)
	for _, key := range keys {
		target, err := scopeStore(s.root(), key)
		if err != nil || key == GlobalScope || target.project != key {
			return errors.New("工作空间已变更，请刷新后重选")
		}
	}
	return s.savePolicy(ctx, enabled, p, &Selection{Keys: keys})
}

func (b *Book) applyRules(g Book) {
	sel := g.Selection
	b.Enabled = g.Enabled || slices.Contains(sel.Keys, b.Project)
	b.Follow = true
	p := g.Settings()
	b.Policy = &p
	if !b.Enabled || !p.background() {
		b.AutoSince = time.Time{}
	} else if b.AutoSince.Before(sel.Since) {
		b.AutoSince = sel.Since
	}
	if !b.Enabled || p.IdleMinutes == 0 || b.ForkSince.Before(sel.IdleSince) {
		b.PendingForks = nil
		b.ForkSince = sel.IdleSince
	}
}

// Until the first unified save, preserve existing settings on disk and show
// the enabled workspace's policy when the installation has exactly one.
func (out *Snapshot) loadRules(root string, g Book) {
	if g.Selection != nil {
		out.Selected = slices.Clone(g.Selection.Keys)
		return
	}
	for _, w := range out.Spaces {
		if w.Enabled && !w.Follow {
			out.Selected = append(out.Selected, w.Key)
		}
	}
	for _, path := range out.Projects {
		if !filepath.IsAbs(path) {
			continue
		}
		if b, e := projectStore(root, path).Read(); e == nil && b.Enabled && !b.Follow {
			out.Selected = append(out.Selected, path)
		}
	}
	if !g.Enabled && len(out.Selected) == 1 {
		if s, e := scopeStore(root, out.Selected[0]); e == nil {
			if b, e := s.Read(); e == nil {
				out.Defaults = b.Settings()
			}
		}
	}
	slices.Sort(out.Selected)
}
