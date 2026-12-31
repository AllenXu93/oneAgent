//go:build darwin || linux

package gateway

import (
	"encoding/json"
	"net/http"

	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/store"
)

func sendRequestKey(r *http.Request, requestID string) string {
	return turnresult.Digest([]byte(imageOwner(r) + "\x00" + requestID))
}

func (g *Gateway) sendReceipt(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.parseControlRef(r)
	if err != nil {
		return err
	}
	if _, err = fleet.Get(r.Context(), g.store, ref); err != nil {
		return notFound(err)
	}
	return g.commandReceipt(w, r, ref)
}

// A new run has no native session ID yet. It can only be looked up by the
// original control credential, machine, engine and request ID.
func (g *Gateway) createReceipt(w http.ResponseWriter, r *http.Request) error {
	ref := store.Ref{Machine: r.PathValue("machine"), Engine: r.URL.Query().Get("engine")}
	if !g.machineAllowed(ref.Machine) {
		return forbidden("machine %s is not allowed", ref.Machine)
	}
	if ref.Engine == "" {
		return badRequest("engine is required")
	}
	return g.commandReceipt(w, r, ref)
}

func (g *Gateway) commandReceipt(w http.ResponseWriter, r *http.Request, ref store.Ref) error {
	requestID := r.PathValue("request_id")
	if !turnresult.ValidID(requestID) {
		return badRequest("invalid request_id")
	}
	receipts, ok := g.store.(store.CommandReceiptStore)
	if !ok {
		return statusError{http.StatusNotImplemented, store.ErrSendUnknown}
	}
	receipt, err := receipts.CommandReceipt(r.Context(), ref, sendRequestKey(r, requestID))
	if err != nil {
		return err
	}
	// A run may return the entire session, including its queue and settings.
	// Recovery needs only the identity of the accepted run.
	if ref.NativeID == "" && receipt.State == store.SendAccepted {
		var result gatewayapi.SessionReceipt
		if json.Unmarshal(receipt.Result, &result) != nil || result.ID == "" {
			receipt = store.SendReceipt{State: store.SendUnknown}
		} else {
			receipt.Result, err = json.Marshal(result)
			if err != nil {
				return err
			}
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, receipt)
	return nil
}

// digest covers the public request before the gateway chooses an implementation
// based on the destination's version or its current managed run.
func sendDigest(req sendRequest, ref store.Ref) (string, error) {
	req.RequestID, req.ManagedID = "", ""
	if len(req.Images) == 0 {
		req.Images = nil
	}
	if len(req.AttachmentIDs) == 0 {
		req.AttachmentIDs = nil
	}
	data, err := json.Marshal(struct {
		Ref     store.Ref
		Message sendRequest
	}{ref, req})
	if err != nil {
		return "", err
	}
	return turnresult.Digest(data), nil
}
