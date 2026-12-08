//go:build darwin || linux

package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/turnresult"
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
	if err := g.checkIngestMachine(r, req.Session.Machine); err != nil {
		return err
	}
	if len(req.Events) > 2000 {
		return badRequest("a batch holds at most 2000 events")
	}
	if err := g.store.WriteBatch(r.Context(), req.Session, req.Events); err != nil {
		return err
	}
	change := streamTranscript | streamListChanged
	for _, e := range req.Events {
		if len(e.Event.Parts) > 0 {
			change |= streamRevised
			break
		}
	}
	g.publishLocalStoreChange(req.Session.Ref, change)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}

func (g *Gateway) ingestDelete(w http.ResponseWriter, r *http.Request) error {
	var ref store.Ref
	if err := decodeLimit(r, &ref, 1<<20); err != nil {
		return err
	}
	if ref.Engine == "" || ref.NativeID == "" {
		return badRequest("ref needs machine, engine and native_id")
	}
	if err := g.checkIngestMachine(r, ref.Machine); err != nil {
		return err
	}
	if err := g.store.DeleteSession(r.Context(), ref); err != nil {
		return err
	}
	g.publishLocalStoreChange(ref, streamTranscript|streamListChanged)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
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
