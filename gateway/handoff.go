//go:build darwin || linux

package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"slices"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

func (g *Gateway) handoffRoutes() {
	g.mux.Handle("GET /v1/sessions/{ref}/handoff", g.reviewGuard(g.scanReview))
	g.mux.Handle("POST /v1/sessions/{ref}/handoff", g.reviewGuard(g.publishReview))
	g.mux.Handle("GET /v1/handoffs", g.guard(false, g.listReviews))
	g.mux.Handle("POST /v1/handoffs/{id}/start", g.reviewGuard(g.startReview))
}
func (g *Gateway) reviewGuard(fn handler) http.Handler {
	return g.authenticated(func(w http.ResponseWriter, r *http.Request, t Token) error {
		if !t.Control && !t.HandoffOnly {
			return forbidden("handoff permission required")
		}
		return fn(w, r)
	})
}

func (g *Gateway) reviewSource(r *http.Request, useWorkspace bool) (store.Session, store.WorkspaceGroup, error) {
	var group store.WorkspaceGroup
	if g.handoffs == nil {
		return store.Session{}, group, statusError{http.StatusNotImplemented, errors.New("workspace sharing is not configured")}
	}
	ref, e := g.parseRef(r)
	if e != nil {
		return store.Session{}, group, e
	}
	row, e := fleet.Get(r.Context(), g.store, ref)
	if e != nil {
		return row, group, notFound(e)
	}
	if row.WorkspaceID != "" {
		groups, e := g.store.WorkspaceGroups(r.Context())
		if e != nil {
			return row, group, e
		}
		for _, gr := range groups {
			for _, m := range gr.Members {
				if m.Machine == ref.Machine && m.Key == row.WorkspaceID {
					return row, gr, nil
				}
			}
		}
	}
	// A sidebar assignment does not register a checkout. Only the source
	// machine can use the session's own directory without a workspace key.
	if useWorkspace && authOf(r).Token.Control && row.CWD != "" {
		row.WorkspaceID = ""
		group.Members = []store.WorkspaceRef{{Machine: ref.Machine, Path: row.CWD}}
		return row, group, nil
	}
	if row.WorkspaceID == "" {
		return row, group, badRequest("handoff requires a session in a registered workspace")
	}
	return row, group, badRequest("workspace registration has not reached the gateway")
}
func (g *Gateway) handoffCommand(ctx context.Context, machine string, c store.Command, out any) error {
	ctx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	raw, e := g.dispatch(ctx, machine, c)
	if e != nil {
		return statusError{http.StatusBadGateway, e}
	}
	if e = json.Unmarshal([]byte(raw), out); e != nil {
		return fmt.Errorf("invalid handoff response: %w", e)
	}
	return nil
}
func snapshotWorkspaceCompatible(source store.Session, group store.WorkspaceGroup, target store.WorkspaceRef) bool {
	if source.WorkspaceID == target.Key {
		return true
	}
	sourceRepo, targetRepo := store.WorkspaceRepo(source.WorkspaceID), store.WorkspaceRepo(target.Key)
	if sourceRepo != "" || targetRepo != "" {
		return sourceRepo == targetRepo
	}
	// Legacy groups can contain custom keys for the same repository; the
	// daemon still checks the underlying checkout and snapshot baseline.
	return !target.Mapped && !slices.ContainsFunc(group.Members, func(member store.WorkspaceRef) bool {
		return member.Machine == source.Machine && member.Key == source.WorkspaceID && member.Mapped
	})
}

func (g *Gateway) scan(r *http.Request, row store.Session, group store.WorkspaceGroup, useWorkspace bool) (handoff.ReviewScope, error) {
	out := handoff.ReviewScope{Group: group.ID}
	for _, m := range group.Members {
		if g.machineAllowed(m.Machine) && (useWorkspace || snapshotWorkspaceCompatible(row, group, m)) {
			out.Targets = append(out.Targets, m)
		}
	}
	var payload json.RawMessage
	if useWorkspace {
		payload, _ = json.Marshal(handoff.Request{UseWorkspace: true})
	}
	e := g.handoffCommand(r.Context(), row.Machine, store.Command{Kind: "handoff-scan", ID: row.ManagedID, Engine: row.Engine, NativeID: row.NativeID, CWD: row.CWD, Workspace: row.WorkspaceID, Handoff: payload}, &out.Scope)
	return out, e
}
func (g *Gateway) scanReview(w http.ResponseWriter, r *http.Request) error {
	useWorkspace := r.URL.Query().Get("use_workspace") == "1"
	row, group, e := g.reviewSource(r, useWorkspace)
	if e != nil {
		return e
	}
	out, e := g.scan(r, row, group, useWorkspace)
	if e == nil {
		writeJSON(w, 200, out)
	}
	return e
}
func (g *Gateway) publishReview(w http.ResponseWriter, r *http.Request) error {
	var req handoff.Request
	if e := decode(r, &req); e != nil {
		return e
	}
	row, group, e := g.reviewSource(r, req.UseWorkspace)
	if e != nil {
		return e
	}
	if authOf(r).Token.HandoffOnly && (req.Instruction != "" || !handoff.ValidID(req.MessageRef)) {
		return forbidden("delegate with a source user message reference")
	}
	if req.MessageRef != "" && (!handoff.ValidID(req.MessageRef) || req.Instruction != "") {
		return badRequest("choose a source user message reference or enter a review request")
	}
	if req.Engine == "" || (req.MessageRef == "" && session.CheckText(req.Instruction) != nil) {
		return badRequest("choose an engine and enter your review request")
	}
	if req.UseWorkspace && (req.Base != "" || len(req.Paths) != 0) {
		return badRequest("workspace handoff does not accept a snapshot base or paths")
	}
	if !g.machineAllowed(req.Machine) {
		return forbidden("target machine is not allowed")
	}
	var target store.WorkspaceRef
	for _, m := range group.Members {
		if !req.UseWorkspace && !snapshotWorkspaceCompatible(row, group, m) {
			continue
		}
		if m.Machine == req.Machine && (target.Key == "" || m.Key == row.WorkspaceID) {
			target = m
		}
	}
	if target.Machine == "" {
		if !req.UseWorkspace {
			return badRequest("snapshot handoff requires a target checkout of the same repository")
		}
		return badRequest("target machine has no checkout registered in this workspace")
	}
	if target.Key == "" && req.Worktree != "" {
		return badRequest("a separate worktree requires a registered workspace")
	}
	slices.Sort(req.Paths)
	req.Paths = slices.Compact(req.Paths)
	payload, _ := json.Marshal(req)
	var capture handoff.CaptureResult
	e = g.handoffCommand(r.Context(), row.Machine, store.Command{Kind: "handoff-capture", ID: row.ManagedID, Engine: row.Engine, NativeID: row.NativeID, CWD: row.CWD, Workspace: row.WorkspaceID, Handoff: payload}, &capture)
	if e != nil {
		return e
	}
	if capture.Snapshot.Base != req.Base || !slices.Equal(capture.Snapshot.Paths, req.Paths) {
		return errors.New("captured files or base differ from requested scope")
	}
	if req.SourceRevision != nil && (capture.SourceRevision == nil || *capture.SourceRevision != *req.SourceRevision) {
		return badRequest("source branch or commit could not be verified; reopen the handoff")
	}
	req.SourceRevision = capture.SourceRevision
	if req.MessageRef != "" {
		if handoff.Digest([]byte(capture.Message)) != req.MessageRef || session.CheckText(capture.Message) != nil {
			return badRequest("invalid source user message")
		}
		req.Instruction = capture.Message
	}
	if req.UseWorkspace || req.OmitRequirement {
		capture.Requirement = ""
	}
	if req.UseWorkspace && req.Machine != row.Machine && !snapshotWorkspaceCompatible(row, group, target) {
		capture.Snapshot.Subdir = ""
	}
	rec := handoff.Record{
		Workspace: group.ID, Source: row.Ref, SourceDir: row.CWD, Request: req, Requirement: capture.Requirement,
		SourceDirIndex: capture.SourceDirIndex, SourceRemote: capture.SourceRemote, TargetWorkspace: target.Key,
	}
	rec, e = handoff.Publish(r.Context(), g.handoffs, rec, capture.Snapshot)
	if e != nil {
		return e
	}
	g.hub.publish(store.Ref{}, streamReviewChanged)
	writeJSON(w, http.StatusCreated, rec)
	return nil
}
func (g *Gateway) startReview(w http.ResponseWriter, r *http.Request) error {
	if g.handoffs == nil {
		return badRequest("workspace sharing is not configured")
	}
	ctx := r.Context()
	rec, e := handoff.Load(ctx, g.handoffs, r.PathValue("id"))
	if e != nil {
		return notFound(e)
	}
	if authOf(r).Token.HandoffOnly && rec.MessageRef == "" {
		return forbidden("this handoff was not created by reference")
	}
	if !g.machineAllowed(rec.Machine) || !g.machineAllowed(rec.Source.Machine) {
		return forbidden("machine is not allowed")
	}
	// Never dispatch again once there is a durable receipt. A daemon can
	// recover a lost reply by looking up the session's handoff label.
	b, e := g.handoffs.GetHandoff(ctx, "child", rec.ID)
	if e == nil {
		writeJSON(w, 200, json.RawMessage(b))
		return nil
	}
	if !errors.Is(e, fs.ErrNotExist) {
		return e
	}
	var patch []byte
	if !rec.UseWorkspace {
		patch, e = g.handoffs.GetHandoff(ctx, "patch", rec.ID)
		if e != nil {
			return e
		}
	}
	rules, e := g.rulesForMember(ctx, rec.Machine, rec.TargetWorkspace, rec.Engine)
	if e != nil {
		return e
	}
	targetCWD := ""
	if rec.Machine == rec.Source.Machine {
		targetCWD = rec.SourceDir
	}
	taskCtx := g.taskContextFor(ctx, store.Ref{Machine: rec.Machine, Engine: rec.Engine}, "", targetCWD, &rec)
	payload, e := json.Marshal(handoff.Delivery{
		Record:         rec,
		Snapshot:       handoff.Snapshot{Subdir: rec.Subdir, Base: rec.Base, Tree: rec.Tree, Patch: patch, Paths: rec.Paths},
		WorkspaceRules: rules,
		TaskContext:    taskCtx,
	})
	if e != nil {
		return e
	}
	var child handoff.Child
	cmd := store.Command{Kind: "handoff-start", Handoff: payload}
	if rules != "" {
		cmd.Version = 7
	}
	if e = g.handoffCommand(ctx, rec.Machine, cmd, &child); e != nil {
		return e
	}
	if child.ID == "" {
		return errors.New("daemon did not return a session ID")
	}
	// Dynamic status and native ID come from the session list, so simultaneous
	// receipts for the same managed child agree even if its first turn finished.
	child.Status = ""
	child.NativeID = ""
	b, _ = json.Marshal(child)
	if e = g.handoffs.PutHandoff(ctx, "child", rec.ID, b); e != nil {
		return e
	}
	g.hub.publish(store.Ref{}, streamReviewChanged)
	writeJSON(w, 200, child)
	return nil
}

func (g *Gateway) reviewTasks(ctx context.Context, group string) ([]handoff.Task, error) {
	tasks := []handoff.Task{}
	if g.handoffs == nil {
		return tasks, nil
	}
	ids, e := g.handoffs.ListHandoffs(ctx, "record")
	if e != nil {
		return nil, e
	}
	if len(ids) == 0 {
		return tasks, nil
	}
	groups, e := g.store.WorkspaceGroups(ctx)
	if e != nil {
		return nil, e
	}
	type memberKey struct{ machine, key string }
	groupsByKey := map[memberKey]store.WorkspaceGroup{}
	for _, gr := range groups {
		for _, m := range gr.Members {
			groupsByKey[memberKey{m.Machine, m.Key}] = gr
		}
	}
	byMachine := map[string]map[string]store.Session{}
	for _, id := range ids {
		r, e := handoff.Load(ctx, g.handoffs, id)
		if e != nil {
			return nil, e
		}
		current := groupsByKey[memberKey{r.Machine, r.TargetWorkspace}]
		if current.ID == "" {
			current.ID = r.Workspace
		}
		if group != "" && group != current.ID || !g.machineAllowed(r.Machine) || !g.machineAllowed(r.Source.Machine) {
			continue
		}
		task := handoff.Task{Record: r, CurrentWorkspace: current.ID, WorkspaceName: current.Name}
		raw, e := g.handoffs.GetHandoff(ctx, "child", id)
		if e == nil {
			var child handoff.Child
			if e = json.Unmarshal(raw, &child); e != nil {
				return nil, e
			}
			if byMachine[r.Machine] == nil {
				rows, err := g.store.ListSessions(ctx, r.Machine, 0)
				if err != nil {
					return nil, err
				}
				byMachine[r.Machine] = map[string]store.Session{}
				for _, s := range rows {
					if s.ManagedID != "" {
						byMachine[r.Machine][s.ManagedID] = s
					}
				}
			}
			if s, ok := byMachine[r.Machine][child.ID]; ok {
				child.NativeID = s.NativeID
				child.Status = s.Status
			}
			task.Child = &child
		} else if !errors.Is(e, fs.ErrNotExist) {
			return nil, e
		}
		tasks = append(tasks, task)
	}
	return tasks, nil
}

// taskContextFor builds authoritative task-group context on the gateway,
// including cross-machine peer metadata and a bounded excerpt of the source
// session's latest exchange. Pushing it on handoff-start and remote sends avoids
// ingest-only worker machines failing with 403 when reading back /v1/handoffs.
func (g *Gateway) taskContextFor(ctx context.Context, self store.Ref, managedID, cwd string, pending *handoff.Record) string {
	if g.handoffs == nil {
		return ""
	}
	tasks, err := g.reviewTasks(ctx, "")
	if err != nil {
		return ""
	}
	if pending != nil {
		managedID = handoff.PendingChildID
		tasks = append(tasks, handoff.Task{
			Record: *pending,
			Child:  &handoff.Child{ID: handoff.PendingChildID},
		})
	}
	if len(tasks) == 0 {
		return ""
	}
	sessions, _ := g.store.ListSessions(ctx, "", 0)
	return handoff.BuildTaskContext(handoff.TaskContextInput{
		Tasks:     tasks,
		Sessions:  sessions,
		Self:      self,
		ManagedID: managedID,
		CWD:       cwd,
		SourceSummary: func(source store.Ref) string {
			events, _, err := g.store.ReadEvents(ctx, source, 0, 80)
			if err != nil {
				return ""
			}
			return handoff.SummarizeTranscript(events, 0)
		},
		ReadCommand: func(source store.Ref) string {
			return handoff.SourceReadCommand(source, self.Machine)
		},
	})
}

func (g *Gateway) listReviews(w http.ResponseWriter, r *http.Request) error {
	// Subscribe before reading. A wake during the read is retained; a stale
	// revision on reconnect always returns the complete current task tree.
	changed := g.hub.changes()
	after := r.URL.Query().Get("after")
	deadline := time.NewTimer(22 * time.Second)
	defer deadline.Stop()
	for {
		list, e := g.reviewTasks(r.Context(), r.URL.Query().Get("workspace"))
		if e != nil {
			return e
		}
		data, _ := json.Marshal(list)
		revision := handoff.Digest(data)
		if revision != after {
			writeJSON(w, 200, map[string]any{"revision": revision, "tasks": list})
			return nil
		}
		select {
		case <-r.Context().Done():
			return r.Context().Err()
		case <-deadline.C:
			writeJSON(w, 200, map[string]any{"revision": revision})
			return nil
		case <-changed:
			changed = g.hub.changes()
		}
	}
}
