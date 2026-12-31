//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/AllenXu93/oneAgent/pkg/workspace"
)

func readWorkspaceAgents(state, id string) (string, error) {
	registry, err := workspace.Open(state)
	if err != nil {
		return "", err
	}
	for _, entry := range registry.List() {
		if entry.ID != id {
			continue
		}
		root, err := os.OpenRoot(entry.Path)
		if err != nil {
			return "", err
		}
		defer root.Close()
		file, err := root.OpenFile("AGENTS.md", os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		defer file.Close()
		stat, err := file.Stat()
		if err != nil || !stat.Mode().IsRegular() {
			return "", errors.New("AGENTS.md must be a regular file")
		}
		data, err := io.ReadAll(io.LimitReader(file, handoff.MaxWorkspaceRules+1))
		if err != nil {
			return "", err
		}
		if !utf8.Valid(data) {
			return "", errors.New("AGENTS.md must be valid UTF-8")
		}
		rules := handoff.WorkspaceRules{Shared: string(data)}
		return rules.Shared, rules.Validate()
	}
	return "", errors.New("workspace is not registered on this machine")
}

func (f *Fleet) WorkspaceRules(ctx context.Context, action WorkspaceRulesAction) (handoff.WorkspaceRulesVersion, error) {
	client, ok := f.remoteClient().(*gatewayclient.Client)
	if !ok {
		return handoff.WorkspaceRulesVersion{}, f.remoteUnavailable("读取工作区规则")
	}
	if action.PreviewID != "" {
		return client.ReadWorkspaceRules(ctx, action.PreviewID)
	}
	if action.Save != nil {
		return client.SaveWorkspaceRules(ctx, action.ID, *action.Save)
	}
	return client.OpenWorkspaceRules(ctx, action.ID, f.cfg.Machine)
}

const workspaceRulesCacheFile = "workspace-rules-cache.json"

type workspaceRulesCache struct {
	mu      sync.Mutex
	entries map[string]string
	loaded  bool
}

func (c *workspaceRulesCache) path(stateDir string) string {
	return filepath.Join(stateDir, workspaceRulesCacheFile)
}

func (c *workspaceRulesCache) loadLocked(stateDir string) {
	if c.loaded || stateDir == "" {
		return
	}
	c.loaded = true
	c.entries = map[string]string{}
	data, err := os.ReadFile(c.path(stateDir))
	if err != nil {
		return
	}
	_ = json.Unmarshal(data, &c.entries)
}

func (c *workspaceRulesCache) get(stateDir, key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadLocked(stateDir)
	val, ok := c.entries[key]
	return val, ok
}

func (c *workspaceRulesCache) put(stateDir, key, val string) {
	if stateDir == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadLocked(stateDir)
	if prev, ok := c.entries[key]; ok && prev == val {
		return
	}
	c.entries[key] = val
	data, err := json.MarshalIndent(c.entries, "", "  ")
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(stateDir, ".workspace-rules-cache-*")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, err = tmp.Write(append(data, '\n')); err == nil {
		err = tmp.Close()
	} else {
		_ = tmp.Close()
	}
	if err != nil {
		_ = os.Remove(tmpName)
		return
	}
	if err = os.Rename(tmpName, c.path(stateDir)); err != nil {
		_ = os.Remove(tmpName)
	}
}

// workspaceRulesLookup caches gateway rules for offline use.
func workspaceRulesLookup(stateRoot *string, upstream func(context.Context, string, string) (string, error)) func(context.Context, string, string) (string, error) {
	if upstream == nil {
		return nil
	}
	cache := &workspaceRulesCache{}
	return func(ctx context.Context, workspaceID, engineName string) (string, error) {
		root := ""
		if stateRoot != nil {
			root = *stateRoot
		}
		key := workspaceID + "\x00" + engineName
		rules, err := upstream(ctx, workspaceID, engineName)
		if err == nil {
			cache.put(root, key, rules)
			return rules, nil
		}
		if cached, ok := cache.get(root, key); ok {
			return cached, nil
		}
		return "", err
	}
}
