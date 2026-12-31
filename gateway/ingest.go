//go:build darwin || linux

package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/store"
)

// ingestBodyLimit bounds an upload. The daemon sends at most 200 events per
// batch, but a tool's or an assistant's text can make one legitimately large.
const ingestBodyLimit = 8 << 20

type machineRequest struct {
	Machine string `json:"machine"`
}

func (g *Gateway) ingestHeartbeat(w http.ResponseWriter, r *http.Request) error {
	var req machineRequest
	if err := decodeLimit(r, &req, 1<<20); err != nil {
		return err
	}
	if err := g.checkIngestMachine(r, req.Machine); err != nil {
		return err
	}
	if err := g.store.Heartbeat(r.Context(), req.Machine); err != nil {
		return err
	}
	w.Header().Set("X-OneAgent-Image-Repair", "1")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}

type batchRequest struct {
	Session store.Session `json:"session"`
	Events  []store.Event `json:"events"`
}

func (g *Gateway) ingestBatch(w http.ResponseWriter, r *http.Request) error {
	var req batchRequest
	if err := decodeLimit(r, &req, ingestBodyLimit); err != nil {
		return err
	}
	if req.Session.Machine == "" || req.Session.Engine == "" || req.Session.NativeID == "" {
		return badRequest("session needs machine, engine and native_id")
	}
	if req.Session.SourceGeneration < 0 {
		return badRequest("session source_generation must be non-negative")
	}
	if err := g.checkIngestMachine(r, req.Session.Machine); err != nil {
		return err
	}
	if len(req.Events) > 2000 {
		return badRequest("a batch holds at most 2000 events")
	}
	revised := false
	if br, ok := g.store.(store.BatchRevisionSink); ok {
		var err error
		revised, err = br.WriteBatchWithRevision(r.Context(), req.Session, req.Events)
		if err != nil {
			if writeStaleGeneration(w, err) {
				return nil
			}
			return err
		}
	} else if err := g.store.WriteBatch(r.Context(), req.Session, req.Events); err != nil {
		if writeStaleGeneration(w, err) {
			return nil
		}
		return err
	}
	change := streamTranscript | streamListChanged
	if revised {
		change |= streamRevised
	} else {
		for _, e := range req.Events {
			if len(e.Event.Parts) > 0 {
				change |= streamRevised
				break
			}
		}
	}
	g.publishLocalStoreChange(req.Session.Ref, change)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}

type deleteRequest struct {
	store.Ref
	BeforeGeneration int64  `json:"before_generation,omitempty"`
	Owner            string `json:"owner,omitempty"`
}

func (g *Gateway) ingestDelete(w http.ResponseWriter, r *http.Request) error {
	var req deleteRequest
	if err := decodeLimit(r, &req, 1<<20); err != nil {
		return err
	}
	if req.Engine == "" || req.NativeID == "" {
		return badRequest("ref needs machine, engine and native_id")
	}
	if req.BeforeGeneration < 0 {
		return badRequest("before_generation must be non-negative")
	}
	if err := g.checkIngestMachine(r, req.Machine); err != nil {
		return err
	}
	// Compatibility with Round-37 daemons that sent owner takeovers on /delete:
	// never degrade an owner-tagged request into a physical DeleteSession.
	if req.Owner != "" {
		ts, ok := g.store.(store.OwnerTakeoverSink)
		if !ok {
			return statusError{http.StatusNotImplemented, errors.New("non-destructive owner takeover unavailable")}
		}
		if err := ts.TakeoverSessionBefore(r.Context(), req.Ref, req.BeforeGeneration, req.Owner); err != nil {
			if writeStaleGeneration(w, err) {
				return nil
			}
			return err
		}
		g.publishLocalStoreChange(req.Ref, streamTranscript|streamListChanged|streamRevised)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}
	var err error
	if fs, ok := g.store.(store.FencedDeleteSink); ok {
		err = fs.DeleteSessionBefore(r.Context(), req.Ref, req.BeforeGeneration)
	} else {
		err = g.store.DeleteSession(r.Context(), req.Ref)
	}
	if err != nil {
		if writeStaleGeneration(w, err) {
			return nil
		}
		return err
	}
	g.publishLocalStoreChange(req.Ref, streamTranscript|streamListChanged)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}

type takeoverRequest struct {
	store.Ref
	BeforeGeneration int64  `json:"before_generation,omitempty"`
	Owner            string `json:"owner"`
}

func (g *Gateway) ingestTakeover(w http.ResponseWriter, r *http.Request) error {
	var req takeoverRequest
	if err := decodeLimit(r, &req, 1<<20); err != nil {
		return err
	}
	if req.Engine == "" || req.NativeID == "" || req.Owner == "" {
		return badRequest("takeover needs machine, engine, native_id and owner")
	}
	if req.BeforeGeneration < 0 {
		return badRequest("before_generation must be non-negative")
	}
	if err := g.checkIngestMachine(r, req.Machine); err != nil {
		return err
	}
	ts, ok := g.store.(store.OwnerTakeoverSink)
	if !ok {
		return statusError{http.StatusNotImplemented, errors.New("non-destructive owner takeover unavailable")}
	}
	if err := ts.TakeoverSessionBefore(r.Context(), req.Ref, req.BeforeGeneration, req.Owner); err != nil {
		if writeStaleGeneration(w, err) {
			return nil
		}
		return err
	}
	g.publishLocalStoreChange(req.Ref, streamTranscript|streamListChanged|streamRevised)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}

func writeStaleGeneration(w http.ResponseWriter, err error) bool {
	var stale *store.StaleGenerationError
	if !errors.As(err, &stale) {
		return false
	}
	payload := map[string]any{
		"error":              stale.Error(),
		"current_generation": stale.CurrentGeneration,
	}
	if stale.OwnerKnown {
		payload["owner_known"] = true
		payload["owner"] = stale.Owner
	} else if stale.Owner != "" {
		payload["owner"] = stale.Owner
	}
	writeJSON(w, http.StatusConflict, payload)
	return true
}

func writeStaleSummaryRevision(w http.ResponseWriter, err error) bool {
	var stale *store.StaleSummaryRevisionError
	if !errors.As(err, &stale) {
		return false
	}
	writeJSON(w, http.StatusConflict, map[string]any{
		"error":            stale.Error(),
		"current_revision": stale.CurrentRevision,
	})
	return true
}

type machineInfoRequest struct {
	Machine string            `json:"machine"`
	Info    store.MachineInfo `json:"info"`
}

func (g *Gateway) ingestMachine(w http.ResponseWriter, r *http.Request) error {
	var req machineInfoRequest
	// Four agents can each report 2 MiB of skills. JSON escaping can expand
	// their bodies sixfold, in addition to the model and workspace catalogs.
	if err := decodeLimit(r, &req, 64<<20); err != nil {
		return err
	}
	if err := g.checkIngestMachine(r, req.Machine); err != nil {
		return err
	}
	if err := g.store.WriteMachine(r.Context(), req.Machine, req.Info); err != nil {
		return err
	}
	g.hub.publish(store.Ref{}, streamWorkspacesChanged)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}

func (g *Gateway) ingestClaim(w http.ResponseWriter, r *http.Request) error {
	var req machineRequest
	if err := decodeLimit(r, &req, 1<<20); err != nil {
		return err
	}
	if err := g.checkIngestMachine(r, req.Machine); err != nil {
		return err
	}
	id, payload, err := g.store.Claim(r.Context(), req.Machine)
	if err != nil {
		return err
	}
	out := map[string]any{"id": id}
	if len(payload) > 0 {
		out["payload"] = json.RawMessage(payload)
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (g *Gateway) ingestFinish(w http.ResponseWriter, r *http.Request) error {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return badRequest("command id must be a positive integer")
	}
	var req struct {
		Machine string `json:"machine"`
		Output  string `json:"output"`
		Failure string `json:"failure"`
	}
	if err = decodeLimit(r, &req, 12<<20); err != nil {
		return err
	}
	if err = g.checkIngestMachine(r, req.Machine); err != nil {
		return err
	}
	finisher, ok := g.store.(store.MachineCommandFinisher)
	if !ok {
		return statusError{http.StatusNotImplemented, errors.New("machine-scoped command results unavailable")}
	}
	if err = finisher.FinishForMachine(r.Context(), req.Machine, id, req.Output, req.Failure); errors.Is(err, turnresult.ErrNotFound) {
		return statusError{http.StatusNotFound, err}
	} else if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}

// checkIngestMachine enforces the token's machine binding, so a token copied
// from one machine cannot write another machine's sessions.
func (g *Gateway) checkIngestMachine(r *http.Request, machine string) error {
	if machine == "" {
		return badRequest("machine is required")
	}
	if bound := authOf(r).Token.Machine; bound != "" && bound != machine {
		return forbidden("this token can only upload machine %s", bound)
	}
	if !g.machineAllowed(machine) {
		return forbidden("machine %s is not allowed", machine)
	}
	return nil
}
