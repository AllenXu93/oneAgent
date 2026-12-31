//go:build darwin || linux

package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/store"
)

func (g *Gateway) registerSchedules() {
	g.mux.Handle("GET /v1/schedules", g.guard(true, g.listSchedules))
	g.mux.Handle("POST /v1/schedules", g.guard(true, g.createSchedule))
	g.mux.Handle("PATCH /v1/schedules/{id}", g.guard(true, g.changeSchedule))
	g.mux.Handle("DELETE /v1/schedules/{id}", g.guard(true, g.changeSchedule))
	g.mux.Handle("GET /v1/schedules/{id}/runs", g.guard(true, g.scheduleRuns))
}

func (g *Gateway) schedules() (store.ScheduleStore, error) {
	db, ok := g.store.(store.ScheduleStore)
	if !ok {
		return nil, statusError{http.StatusNotImplemented, errors.New("schedules are unavailable")}
	}
	return db, nil
}

func (g *Gateway) scheduleMachines() []string {
	machines := make([]string, 0, len(g.allowed))
	for machine := range g.allowed {
		machines = append(machines, machine)
	}
	slices.Sort(machines)
	return machines
}

func (g *Gateway) listSchedules(w http.ResponseWriter, r *http.Request) error {
	db, err := g.schedules()
	if err != nil {
		return err
	}
	rules, err := db.ListSchedules(r.Context(), imageOwner(r))
	if err != nil {
		return err
	}
	rules = slices.DeleteFunc(rules, func(rule store.Schedule) bool { return !g.machineAllowed(rule.Machine) })
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, rules)
	return nil
}

func (g *Gateway) createSchedule(w http.ResponseWriter, r *http.Request) error {
	db, err := g.schedules()
	if err != nil {
		return err
	}
	var rule store.Schedule
	if err = decodeLimit(r, &rule, 64<<10); err != nil {
		return err
	}
	if err = rule.Prepare(time.Now()); err != nil {
		return badRequest("%v", err)
	}
	if err = g.validateScheduleTarget(r.Context(), &rule); err != nil {
		return err
	}
	var id [16]byte
	if _, err = rand.Read(id[:]); err != nil {
		return err
	}
	rule.ID, rule.Owner, rule.Paused = "schedule_"+hex.EncodeToString(id[:]), imageOwner(r), false
	if err = db.CreateSchedule(r.Context(), rule); err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, rule)
	return nil
}

func (g *Gateway) validateScheduleTarget(ctx context.Context, rule *store.Schedule) error {
	if rule.Session != "" {
		ref, err := store.ParseRef(rule.Session)
		if err != nil {
			return badRequest("%v", err)
		}
		if rule.Workspace != "" || rule.Engine != "" || (rule.Machine != "" && rule.Machine != ref.Machine) {
			return badRequest("choose a session or a machine, workspace and engine")
		}
		if !g.machineAllowed(ref.Machine) {
			return forbidden("machine is not allowed")
		}
		if err = checkControlRef(ref); err != nil {
			return err
		}
		row, err := fleet.Get(ctx, g.store, ref)
		if err != nil {
			return notFound(err)
		}
		if row.Archived {
			return badRequest("session is archived")
		}
		rule.Machine = ref.Machine
		return nil
	}
	if rule.Machine == "" || rule.Workspace == "" || rule.Engine == "" {
		return badRequest("choose a session or a machine, workspace and engine")
	}
	if !g.machineAllowed(rule.Machine) {
		return forbidden("machine is not allowed")
	}
	info, err := g.store.ReadMachine(ctx, rule.Machine)
	if err != nil {
		return notFound(err)
	}
	if !slices.ContainsFunc(info.Workspaces, func(ws store.WorkspaceRef) bool { return ws.Name == rule.Workspace }) {
		return badRequest("target machine has no workspace named %q", rule.Workspace)
	}
	if !slices.ContainsFunc(info.CLIs, func(cli store.CLI) bool { return cli.CLI == rule.Engine && cli.Installed }) {
		return badRequest("target machine has no engine named %q", rule.Engine)
	}
	return nil
}

func (g *Gateway) changeSchedule(w http.ResponseWriter, r *http.Request) error {
	db, err := g.schedules()
	if err != nil {
		return err
	}
	action := "delete"
	if r.Method == http.MethodPatch {
		var req struct {
			Action string `json:"action"`
		}
		if err = decode(r, &req); err != nil {
			return err
		}
		action = strings.TrimSpace(req.Action)
		if action != "pause" && action != "resume" {
			return badRequest("action must be pause or resume")
		}
	}
	rule, err := db.ChangeSchedule(r.Context(), imageOwner(r), r.PathValue("id"), action, g.scheduleMachines(), time.Now())
	if errors.Is(err, store.ErrScheduleNotFound) {
		return notFound(err)
	}
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusNoContent)
	} else {
		writeJSON(w, http.StatusOK, rule)
	}
	return nil
}

func (g *Gateway) scheduleRuns(w http.ResponseWriter, r *http.Request) error {
	db, err := g.schedules()
	if err != nil {
		return err
	}
	runs, err := db.ScheduleRuns(r.Context(), imageOwner(r), r.PathValue("id"), g.scheduleMachines(), time.Now())
	if errors.Is(err, store.ErrScheduleNotFound) {
		return notFound(err)
	}
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, runs)
	return nil
}

func (g *Gateway) RunSchedules(ctx context.Context) {
	db, ok := g.store.(store.ScheduleStore)
	if !ok {
		return
	}
	allowed := g.scheduleMachines()
	owners := make([]string, 0, len(g.tokens))
	for name, token := range g.tokens {
		if token.Control {
			owners = append(owners, turnresult.Digest([]byte(name+"\x00"+token.Secret)))
		}
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := db.DispatchSchedules(ctx, allowed, owners, time.Now().UTC()); err != nil && ctx.Err() == nil {
			_, _ = fmt.Fprintf(g.log, "schedule dispatch: %v\n", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
