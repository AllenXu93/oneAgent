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
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/gatewayclient"
	"github.com/AllenXu93/oneAgent/handoff"
	"github.com/AllenXu93/oneAgent/workspace"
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

type WorkspaceRulesAction struct {
	ID   string                         `json:"id"`
	Save *handoff.WorkspaceRulesVersion `json:"save,omitempty"`
}

func (f *Fleet) WorkspaceRules(ctx context.Context, action WorkspaceRulesAction) (handoff.WorkspaceRulesVersion, error) {
	client, ok := f.remoteClient().(*gatewayclient.Client)
	if !ok {
		return handoff.WorkspaceRulesVersion{}, f.remoteUnavailable("读取工作区规则")
	}
	if action.Save != nil {
		return client.SaveWorkspaceRules(ctx, action.ID, *action.Save)
	}
	return client.OpenWorkspaceRules(ctx, action.ID, f.cfg.Machine)
}

func (c *ConversationClient) WorkspaceRules(ctx context.Context, action WorkspaceRulesAction) (handoff.WorkspaceRulesVersion, error) {
	var rules handoff.WorkspaceRulesVersion
	err := c.post(ctx, "/fleet/workspace-rules", action, &rules)
	return rules, err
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

// engineLoadsNativeAgents reports whether the CLI already reads the repository's
// root AGENTS.md on its own, so injecting an identical shared copy would duplicate it.
func engineLoadsNativeAgents(engineName string) bool {
	return engineName == "codex" || engineName == "agy"
}

// dedupLocalWorkspaceRules drops the injected rules when they are byte-equivalent
// (ignoring outer whitespace) to the workspace's local AGENTS.md and the target
// CLI natively loads AGENTS.md. Edited or supplemented gateway rules are kept
// intact so user overrides are never truncated.
func dedupLocalWorkspaceRules(stateDir, workspaceID, engineName, rules string) string {
	trimmed := strings.TrimSpace(rules)
	if trimmed == "" || stateDir == "" || workspaceID == "" || !engineLoadsNativeAgents(engineName) {
		return rules
	}
	localAgents, err := readWorkspaceAgents(stateDir, workspaceID)
	if err != nil {
		return rules
	}
	localTrimmed := strings.TrimSpace(localAgents)
	if localTrimmed == "" {
		return rules
	}
	if trimmed == localTrimmed {
		return ""
	}
	return rules
}

// workspaceRulesLookup wraps a gateway lookup with local caching (for offline
// fallback) and same-machine AGENTS.md deduplication.
func workspaceRulesLookup(stateRoot *string, _ config.Config, upstream func(context.Context, string, string) (string, error)) func(context.Context, string, string) (string, error) {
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
			return dedupLocalWorkspaceRules(root, workspaceID, engineName, rules), nil
		}
		if cached, ok := cache.get(root, key); ok {
			return dedupLocalWorkspaceRules(root, workspaceID, engineName, cached), nil
		}
		return "", err
	}
}
