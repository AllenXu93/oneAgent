//go:build darwin || linux

package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
	"github.com/AllenXu93/oneAgent/store"
)

type newRequest = gatewayapi.RunRequest

func (g *Gateway) create(w http.ResponseWriter, r *http.Request) error {
	var req gatewayapi.ForkRequest
	if err := decodeLimit(r, &req, store.CommandBodyLimit); err != nil {
		return err
	}
	if req.Machine == "" {
		return badRequest("machine is required")
	}
	if !g.machineAllowed(req.Machine) {
		return forbidden("machine %s is not allowed", req.Machine)
	}
	if req.Engine == "" {
		return badRequest("engine is required")
	}
	if err := checkControlRef(store.Ref{NativeID: req.Resume}); err != nil {
		return err
	}
	if req.CWD == "" && req.Workspace == "" {
		return badRequest("cwd or workspace is required")
	}
	if strings.TrimSpace(req.Prompt) == "" && len(req.Images) == 0 && len(req.AttachmentIDs) == 0 {
		return badRequest("prompt is required")
	}
	command := store.Command{
		Kind: "run", Engine: req.Engine, CWD: req.CWD, Workspace: req.Workspace, Interactive: r.URL.Path == "/v1/sessions/interactive",
		CreateWorkspace: req.CreateWorkspace, Worktree: req.Worktree,
		Resume: req.Resume, Fork: req.Fork, ForkAt: req.ForkAt, Force: req.Force,
		Name: req.Name, Prompt: req.Prompt, Model: req.Model, Effort: req.Effort, ServiceTier: req.ServiceTier,
		Images: req.Images,
	}
	if r.URL.Path == "/v1/sessions/fork" {
		if req.Resume == "" || !req.Target.Valid() || req.Fork || req.ForkAt != "" {
			return badRequest("invalid fork source or target")
		}
		command.Kind, command.ForkTarget = "fork", &req.Target
	}
	if r.URL.Path != "/v1/sessions/fork" && (req.Target.Kind != "" || req.Target.ID != "") {
		return badRequest("a fork target requires the fork endpoint")
	}
	if (r.URL.Path == "/v1/sessions/copy-history" || r.URL.Path == "/v1/sessions/copy") && (!command.IsAgyCopy() || command.Resume == "") {
		return badRequest("copy requires an Agy source session and message checkpoint")
	}
	if err := g.checkAttachments(r, &command, req.AttachmentIDs, req.RequestID); err != nil {
		return err
	}
	if command.Kind == "run" && req.Resume != "" && !req.Fork {
		command.TaskContext = g.taskContextFor(r.Context(), store.Ref{Machine: req.Machine, Engine: req.Engine, NativeID: req.Resume}, "", req.CWD, nil)
	}
	result, err := g.dispatchCommand(r, req.Machine, command)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusAccepted, gatewayapi.CommandReply[any]{Result: result})
	return nil
}

type sendRequest = gatewayapi.SendRequest

func (g *Gateway) send(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.parseControlRef(r)
	if err != nil {
		return err
	}
	var req sendRequest
	if err = decodeLimit(r, &req, store.CommandBodyLimit); err != nil {
		return err
	}
	if strings.TrimSpace(req.Text) == "" && len(req.Images) == 0 && len(req.AttachmentIDs) == 0 {
		return badRequest("text is required")
	}
	row, err := fleet.Get(r.Context(), g.store, ref)
	if err != nil {
		return notFound(err)
	}
	command := store.Command{
		Kind: "send", Text: req.Text, Images: req.Images, Model: req.Model,
		Effort: req.Effort, ServiceTier: req.ServiceTier, Queue: req.Queue, TurnID: req.TurnID,
	}
	id := req.ManagedID
	if req.RequestID != "" {
		// Keyed sends target the authorized session even on older daemons.
		id = row.ManagedID
	}
	nativeSend := len(req.AttachmentIDs) > 0
	if req.RequestID != "" && !nativeSend {
		info, err := g.store.ReadMachine(r.Context(), ref.Machine)
		if err == nil {
			nativeSend = info.CommandVersion >= 6
		}
	}
	if nativeSend {
		// The target machine resolves the current run from this authorized
		// native session; row changes must not alter an idempotent command.
		command.Kind, command.Engine, command.NativeID = "send_message", row.Engine, row.NativeID
		if len(req.AttachmentIDs) > 0 {
			command.Kind = "send_attachment"
		}
		command.TurnID = ""
	} else {
		if id == "" {
			id = row.ManagedID
		}
		if id != "" {
			command.ID = id
		} else {
			if row.CWD == "" {
				return badRequest("session %s has no working directory to resume in", ref)
			}
			command = store.Command{
				Kind: "run", Engine: row.Engine, CWD: row.CWD, Resume: row.NativeID, Force: row.Engine == "codex",
				Prompt: req.Text, Images: req.Images, Model: req.Model, Effort: req.Effort, ServiceTier: req.ServiceTier,
			}
		}
	}
	if req.RequestID != "" {
		// Even legacy commands carry the ref for owner-scoped receipt reads.
		command.Engine, command.NativeID = row.Engine, row.NativeID
		if command.RequestDigest, err = sendDigest(req, ref); err != nil {
			return err
		}
	}
	if err = g.checkAttachments(r, &command, req.AttachmentIDs, req.RequestID); err != nil {
		return err
	}
	command.TaskContext = g.taskContextFor(r.Context(), row.Ref, row.ManagedID, row.CWD, nil)
	result, err := g.dispatchCommand(r, row.Machine, command)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusAccepted, gatewayapi.CommandReply[any]{Result: result})
	return nil
}

func (g *Gateway) steer(w http.ResponseWriter, r *http.Request) error {
	return g.managedCommand(w, r, "steer")
}

func (g *Gateway) queue(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.parseRef(r)
	if err != nil {
		return err
	}
	row, err := fleet.Get(r.Context(), g.store, ref)
	if err != nil {
		return notFound(err)
	}
	var result any = []store.QueuedMessage{}
	if row.ManagedID != "" {
		result, err = g.dispatchCommand(r, row.Machine, store.Command{Kind: "queue", ID: row.ManagedID, WithControls: r.URL.Query().Get("controls") == "1"})
		if err != nil {
			return err
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, gatewayapi.CommandReply[any]{Result: result})
	return nil
}

func (g *Gateway) removeQueued(w http.ResponseWriter, r *http.Request) error {
	return g.managedCommand(w, r, "remove")
}

func (g *Gateway) cancel(w http.ResponseWriter, r *http.Request) error {
	return g.managedCommand(w, r, "cancel")
}

func (g *Gateway) stop(w http.ResponseWriter, r *http.Request) error {
	return g.managedCommand(w, r, "stop")
}

func (g *Gateway) managedCommand(w http.ResponseWriter, r *http.Request, kind string) error {
	ref, err := g.parseControlRef(r)
	if err != nil {
		return err
	}
	row, err := fleet.Get(r.Context(), g.store, ref)
	if err != nil {
		return notFound(err)
	}
	var body struct {
		TurnID    string `json:"turn_id"`
		ManagedID string `json:"managed_id"`
	}
	if r.ContentLength != 0 {
		if err = decode(r, &body); err != nil {
			return err
		}
	}
	id := body.ManagedID
	if id == "" {
		id = row.ManagedID
	}
	if id == "" {
		return badRequest("session %s is not managed by oneagent", ref)
	}
	result, err := g.dispatchCommand(r, row.Machine, store.Command{Kind: kind, ID: id, TurnID: body.TurnID})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusAccepted, gatewayapi.CommandReply[any]{Result: result})
	return nil
}

func (g *Gateway) rename(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.parseControlRef(r)
	if err != nil {
		return err
	}
	var body struct {
		Title *string `json:"title"`
	}
	if err := decode(r, &body); err != nil {
		return err
	}
	if body.Title == nil {
		return badRequest("title is required")
	}
	if _, err := fleet.Get(r.Context(), g.store, ref); err != nil {
		return notFound(err)
	}
	result, err := g.dispatchCommand(r, ref.Machine, store.Command{
		Kind: "rename", Engine: ref.Engine, NativeID: ref.NativeID, Name: strings.TrimSpace(*body.Title),
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusAccepted, gatewayapi.CommandReply[any]{Result: result})
	return nil
}

func (g *Gateway) archive(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.parseControlRef(r)
	if err != nil {
		return err
	}
	var body struct {
		Archived  bool   `json:"archived"`
		ManagedID string `json:"managed_id"`
	}
	if r.ContentLength != 0 {
		if err = decode(r, &body); err != nil {
			return err
		}
	}
	row, err := fleet.Get(r.Context(), g.store, ref)
	if err != nil {
		return notFound(err)
	}
	id := body.ManagedID
	if id == "" {
		id = row.ManagedID
	}
	result, err := g.dispatchCommand(r, ref.Machine, store.Command{
		Kind: "archive", ID: id, Engine: ref.Engine, NativeID: ref.NativeID, Archived: body.Archived,
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusAccepted, gatewayapi.CommandReply[any]{Result: result})
	return nil
}

func (g *Gateway) dispatchCommand(r *http.Request, machine string, command store.Command) (any, error) {
	ctx, cancel := context.WithTimeout(r.Context(), g.timeout)
	defer cancel()
	out, err := g.dispatch(ctx, machine, command)
	if err != nil {
		if errors.Is(err, store.ErrRequestConflict) {
			return nil, statusError{http.StatusConflict, err}
		}
		if errors.Is(err, store.ErrSendUnknown) {
			return nil, statusError{http.StatusGatewayTimeout, err}
		}
		return nil, statusError{http.StatusBadGateway, err}
	}
	var result any
	if json.Unmarshal([]byte(out), &result) != nil {
		return out, nil
	}
	return result, nil
}

func (g *Gateway) parseRef(r *http.Request) (store.Ref, error) {
	ref, err := store.ParseRef(r.PathValue("ref"))
	if err != nil {
		return ref, badRequest("%v", err)
	}
	if !g.machineAllowed(ref.Machine) {
		return ref, forbidden("machine %s is not allowed", ref.Machine)
	}
	return ref, nil
}

func (g *Gateway) parseControlRef(r *http.Request) (store.Ref, error) {
	ref, err := g.parseRef(r)
	if err != nil {
		return ref, err
	}
	return ref, checkControlRef(ref)
}

func checkControlRef(ref store.Ref) error {
	if _, ok := ref.ManagedCompletionID(); ok {
		return forbidden("completion history is read-only")
	}
	return nil
}

func (g *Gateway) machineAllowed(machine string) bool {
	return len(g.allowed) == 0 || g.allowed[machine]
}

func (g *Gateway) setApproval(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.parseControlRef(r)
	if err != nil {
		return err
	}
	if bound := authOf(r).Token.Machine; bound != "" && bound != ref.Machine {
		return forbidden("this token can only control machine %s", bound)
	}
	var change store.ApprovalChange
	if err := decode(r, &change); err != nil {
		return err
	}
	if !change.RemoteAllowed() {
		return forbidden("请在执行机上修改此权限")
	}
	row, err := fleet.Get(r.Context(), g.store, ref)
	if err != nil {
		return notFound(err)
	}
	if change.ManagedID != row.ManagedID {
		return badRequest("会话已变更，请刷新后重试")
	}
	result, err := g.dispatchCommand(r, ref.Machine, store.Command{Kind: "set_approval", Engine: ref.Engine, NativeID: ref.NativeID, ApprovalChange: &change})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, gatewayapi.CommandReply[any]{Result: result})
	return nil
}
