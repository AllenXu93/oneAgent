package gatewayclient

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
)

// ReadWorkspaceRules retrieves existing rules without importing a local file.
func (c *Client) ReadWorkspaceRules(ctx context.Context, group string) (handoff.WorkspaceRulesVersion, error) {
	var rules handoff.WorkspaceRulesVersion
	err := c.do(ctx, http.MethodGet, "/v1/workspaces/"+url.PathEscape(group)+"/rules", nil, &rules)
	return rules, err
}

func (c *Client) OpenWorkspaceRules(ctx context.Context, group, machine string) (handoff.WorkspaceRulesVersion, error) {
	var rules handoff.WorkspaceRulesVersion
	err := c.do(ctx, http.MethodPost, "/v1/workspaces/"+url.PathEscape(group)+"/rules", map[string]string{"machine": machine}, &rules)
	return rules, err
}

func (c *Client) SaveWorkspaceRules(ctx context.Context, group string, rules handoff.WorkspaceRulesVersion) (handoff.WorkspaceRulesVersion, error) {
	var latest handoff.WorkspaceRulesVersion
	err := c.do(ctx, http.MethodPut, "/v1/workspaces/"+url.PathEscape(group)+"/rules", rules, &latest)
	return latest, err
}

func (c *Client) RulesForWorkspace(ctx context.Context, machine, key, engine string) (string, error) {
	var rules string
	q := url.Values{"machine": {machine}, "key": {key}, "engine": {engine}}
	err := c.do(ctx, http.MethodGet, "/v1/workspaces/rules?"+q.Encode(), nil, &rules)
	if IsStatus(err, http.StatusNotFound) {
		return "", nil
	}
	return rules, err
}

func WorkspaceRulesLookup(cfg config.Config) func(context.Context, string, string) (string, error) {
	opts := GatewayOptions(cfg.Upload)
	if cfg.RemoteEnabled() && cfg.Remote.Token != "" {
		opts = GatewayOptions(cfg.Remote.GatewayRoute)
	}
	if opts.URL == "" || opts.Token == "" {
		return nil
	}
	return func(ctx context.Context, workspace, engine string) (string, error) {
		client, err := Open(opts)
		if err != nil {
			return "", err
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return client.RulesForWorkspace(ctx, cfg.Machine, workspace, engine)
	}
}
