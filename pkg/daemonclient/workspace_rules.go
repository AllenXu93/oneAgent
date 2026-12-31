//go:build darwin || linux

package daemonclient

import (
	"context"

	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
)

// WorkspaceRules reads or saves a workspace's shared AGENTS.md rules.
func (c *ConversationClient) WorkspaceRules(ctx context.Context, action daemonapi.WorkspaceRulesAction) (handoff.WorkspaceRulesVersion, error) {
	var rules handoff.WorkspaceRulesVersion
	err := c.post(ctx, "/fleet/workspace-rules", action, &rules)
	return rules, err
}
