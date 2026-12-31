//go:build darwin || linux

package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/AllenXu93/oneAgent/store"
)

func (g *Gateway) workspaceRulesGroup(ctx context.Context, id, machine, key string) (store.WorkspaceGroup, error) {
	groups, err := g.store.WorkspaceGroups(ctx)
	if err != nil {
		return store.WorkspaceGroup{}, err
	}
	for _, group := range groups {
		for _, member := range group.Members {
			if g.machineAllowed(member.Machine) && (id != "" && group.ID == id || machine != "" && member.Machine == machine && member.Key == key) {
				return group, nil
			}
		}
	}
	return store.WorkspaceGroup{}, nil
}

func (g *Gateway) editWorkspaceRules(w http.ResponseWriter, r *http.Request) error {
	docs, ok := g.handoffs.(handoff.WorkspaceRulesStore)
	if !ok {
		return statusError{http.StatusNotImplemented, errors.New("workspace rules storage is not configured")}
	}
	group, err := g.workspaceRulesGroup(r.Context(), r.PathValue("id"), "", "")
	if err != nil {
		return err
	}
	if group.ID == "" {
		return notFound(errors.New("workspace is not registered"))
	}
	current, raw, err := handoff.ReadWorkspaceRules(r.Context(), docs, group.ID)
	if err != nil {
		return err
	}
	rules := current.WorkspaceRules
	switch r.Method {
	case http.MethodPost:
		var req struct {
			Machine string `json:"machine"`
		}
		if err = decodeLimit(r, &req, 4096); err != nil {
			return err
		}
		if current.Revision != "" || req.Machine == "" {
			writeJSON(w, 200, current)
			return nil
		}
		for _, member := range group.Members {
			if member.Machine != req.Machine || !g.machineAllowed(member.Machine) {
				continue
			}
			if err = g.handoffCommand(r.Context(), member.Machine, store.Command{Kind: "handoff-rules-import", Workspace: member.Key}, &rules.Shared); err != nil {
				return err
			}
			break
		}
		if strings.TrimSpace(rules.Shared) == "" {
			writeJSON(w, 200, current)
			return nil
		}
	case http.MethodPut:
		var req handoff.WorkspaceRulesVersion
		if err = decodeLimit(r, &req, 8*handoff.MaxWorkspaceRules); err != nil {
			return err
		}
		if req.Revision != current.Revision {
			return statusError{http.StatusConflict, errors.New("工作区规则已更新，请重新打开后保存")}
		}
		rules = req.WorkspaceRules
	default:
		writeJSON(w, 200, current)
		return nil
	}
	if err = rules.Validate(); err != nil {
		return badRequest("%v", err)
	}
	for cli := range rules.CLI {
		if _, err = engine.Lookup(cli); err != nil {
			return badRequest("unknown CLI %q", cli)
		}
	}
	next, err := json.Marshal(rules)
	if err != nil {
		return err
	}
	saved, err := docs.CompareWorkspaceRules(r.Context(), handoff.Digest([]byte(group.ID)), raw, next)
	if err != nil {
		return err
	}
	if !saved {
		if r.Method == http.MethodPut {
			return statusError{http.StatusConflict, errors.New("工作区规则已更新，请重新打开后保存")}
		}
		current, _, err = handoff.ReadWorkspaceRules(r.Context(), docs, group.ID)
		if err != nil {
			return err
		}
	} else {
		current = handoff.WorkspaceRulesVersion{WorkspaceRules: rules, Revision: handoff.Digest(next)}
	}
	writeJSON(w, 200, current)
	return nil
}

func (g *Gateway) machineWorkspaceRules(w http.ResponseWriter, r *http.Request, token Token) error {
	machine, key := r.URL.Query().Get("machine"), r.URL.Query().Get("key")
	if !g.machineAllowed(machine) || token.HandoffOnly || !token.Control && (!token.Ingest || token.Machine != machine || machine == "") {
		return forbidden("workspace rules require access to the registered machine")
	}
	rules, err := g.rulesForMember(r.Context(), machine, key, r.URL.Query().Get("engine"))
	if err != nil {
		return err
	}
	writeJSON(w, 200, rules)
	return nil
}

func (g *Gateway) rulesForMember(ctx context.Context, machine, key, cli string) (string, error) {
	docs, ok := g.handoffs.(handoff.WorkspaceRulesStore)
	if !ok || machine == "" || key == "" {
		return "", nil
	}
	group, err := g.workspaceRulesGroup(ctx, "", machine, key)
	if err != nil || group.ID == "" {
		return "", err
	}
	rules, _, err := handoff.ReadWorkspaceRules(ctx, docs, group.ID)
	return rules.ForCLI(cli), err
}
