//go:build darwin || linux

package gateway

import (
	"encoding/json"
	"net/http"

	"github.com/AllenXu93/oneAgent/fleet"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/turnresult"
)

func sendRequestKey(r *http.Request, requestID string) string {
	return turnresult.Digest([]byte(imageOwner(r) + "\x00" + requestID))
}

func (g *Gateway) sendReceipt(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.parseControlRef(r)
	if err != nil {
		return err
	}
	requestID := r.PathValue("request_id")
	if !turnresult.ValidID(requestID) {
		return badRequest("invalid request_id")
	}
	if _, err = fleet.Get(r.Context(), g.store, ref); err != nil {
		return notFound(err)
	}
	receipts, ok := g.store.(store.CommandReceiptStore)
	if !ok {
		return statusError{http.StatusNotImplemented, store.ErrSendUnknown}
	}
	receipt, err := receipts.CommandReceipt(r.Context(), ref, sendRequestKey(r, requestID))
	if err != nil {
		return err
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
