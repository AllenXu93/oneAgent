//go:build darwin || linux

package memory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/workspace"
)

// The global book holds shared notes and defaults. An enabled workspace always
// writes to its own book, even when it inherits the global settings.
const GlobalScope = "@global"
const workspacePrefix = "@workspace:"

type Space struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	Path    string `json:"path"`
	Enabled bool   `json:"enabled"`
	Follow  bool   `json:"follow"`
}

func (s Store) root() string { return filepath.Dir(filepath.Dir(s.path)) }
func (s Store) Key() string  { return s.project }

func Open(root, cwd string) (Store, error) { return OpenSession(root, cwd, "") }

// Resolve the physical checkout first. A named workspace can span unrelated
// repositories. A linked checkout must also pass ProjectRoot's backlink check.
func OpenSession(root, cwd, name string) (Store, error) {
	cwd, err := filepath.Abs(cwd)
	if err != nil {
		return Store{}, err
	}
	project, err := workspace.ProjectRoot(cwd)
	if err != nil {
		return Store{}, err
	}
	registry, err := workspace.Open(root)
	if err != nil {
		return Store{}, err
	}
	wsName := registry.Resolve(cwd)
	if name != "" && name != wsName {
		// A renamed workspace can still own this directory. Never follow a name
		// now belonging to a different directory.
		if _, err := registry.Get(name); err == nil || wsName == "" {
			return Store{}, errors.New("workspace 与当前会话目录不匹配")
		}
	}
	if wsName == "" {
		return projectStore(root, project), nil
	}
	w, err := registry.Get(wsName)
	if err != nil {
		return Store{}, err
	}
	physical, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return Store{}, err
	}
	for _, dir := range w.Directories() {
		rel, e := filepath.Rel(dir.Path, physical)
		if (e == nil && filepath.IsLocal(rel)) || project == dir.Path || project == dir.Repo {
			return workspaceStore(root, w)
		}
	}
	return Store{}, errors.New("无法验证工作空间目录")
}

func workspaceStore(root string, w workspace.Workspace) (Store, error) {
	if w.ID == "" {
		return Store{}, errors.New("工作空间缺少 ID")
	}
	s := projectStore(root, workspacePrefix+w.ID)
	if _, err := os.Stat(s.path); !errors.Is(err, os.ErrNotExist) {
		return s, err
	}
	// One-time copy from the former primary checkout. Keep the original for
	// rollback. A legacy queue is never replayed into another scope.
	dir := w.Path
	if w.Repo != "" {
		dir = w.Repo
	}
	old := projectStore(root, dir)
	if _, err := os.Stat(old.path); errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	prev, err := old.readRaw()
	if err != nil {
		return Store{}, err
	}
	_, err = s.update(context.Background(), func(b *Book) error {
		if _, err := os.Stat(s.path); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		*b = prev
		b.Project = s.project
		return nil
	})
	return s, err
}

func scopeStore(root, key string) (Store, error) {
	if key == GlobalScope {
		return globalStore(root), nil
	}
	if filepath.IsAbs(key) {
		return Open(root, key)
	}
	if strings.HasPrefix(key, workspacePrefix) {
		reg, err := workspace.Open(root)
		if err != nil {
			return Store{}, err
		}
		for _, w := range reg.List() {
			if key == workspacePrefix+w.ID {
				return workspaceStore(root, w)
			}
		}
	}
	return Store{}, fmt.Errorf("请重新选择本机工作空间")
}

func (s Store) Read() (Book, error) {
	b, err := s.readRaw()
	if err != nil || s.project == GlobalScope {
		return b, err
	}
	defaults, err := globalStore(s.root()).readRaw()
	if err != nil {
		return Book{}, err
	}
	if defaults.Selection != nil {
		b.applyRules(defaults)
		return b, nil
	}
	if !b.Follow {
		return b, nil
	}
	b.Enabled = defaults.Enabled
	if defaults.Policy != nil {
		p := defaults.Settings()
		p.Mode = "manual"
		p.Engine, p.Model = "", ""
		b.Policy = &p
	}
	return b, nil
}

func (s Store) follow(ctx context.Context) error {
	if s.project == GlobalScope {
		return errors.New("全局设置不能继承自身")
	}
	_, err := s.update(ctx, func(b *Book) error {
		b.Follow = true
		b.AutoSince, b.RetryAt = time.Time{}, time.Time{}
		b.Failure = ""
		return nil
	})
	return err
}
