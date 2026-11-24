//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"syscall"
	"unicode/utf8"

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
