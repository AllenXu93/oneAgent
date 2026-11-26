package gateway

import (
	"errors"
	"net/http"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

// markRead records that this reader had the session on screen up to at, so the
// gateway's other devices stop showing it unread. at is a transcript time, not
// the time of this call; omitting it marks the session read now.
func (g *Gateway) markRead(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.parseControlRef(r)
	if err != nil {
		return err
	}
	marker, err := g.readMarker()
	if err != nil {
		return err
	}
	var body struct {
		At time.Time `json:"at"`
	}
	if r.ContentLength != 0 {
		if err = decode(r, &body); err != nil {
			return err
		}
	}
	at := clampReadAt(body.At, time.Now())
	if err = marker.MarkRead(r.Context(), ref, at); err != nil {
		return err
	}
	// A store with a relay has already told every gateway; one without has
	// only this process to tell.
	g.publishLocalStoreChange(ref, streamListChanged)
	writeJSON(w, http.StatusOK, map[string]any{"read_at": at})
	return nil
}

// markReads records several read marks at once, keyed by store.Ref.String(). A
// desktop that read a whole list sends them together rather than one request
// per session. Refs this gateway does not serve are skipped, as is the
// read-only completion history.
func (g *Gateway) markReads(w http.ResponseWriter, r *http.Request) error {
	marker, err := g.readMarker()
	if err != nil {
		return err
	}
	var body struct {
		Marks map[string]time.Time `json:"marks"`
	}
	if err = decode(r, &body); err != nil {
		return err
	}
	now := time.Now()
	for text, at := range body.Marks {
		ref, parseErr := store.ParseRef(text)
		if parseErr != nil || !g.machineAllowed(ref.Machine) || checkControlRef(ref) != nil {
			continue
		}
		if err = marker.MarkRead(r.Context(), ref, clampReadAt(at, now)); err != nil {
			return err
		}
	}
	g.publishLocalStoreChange(store.Ref{}, streamListChanged)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	return nil
}

func (g *Gateway) readMarker() (store.ReadMarker, error) {
	marker, ok := g.store.(store.ReadMarker)
	if !ok {
		return nil, statusError{http.StatusNotImplemented, errors.New("this store keeps read state per device")}
	}
	return marker, nil
}

// clampReadAt keeps a device with a fast clock from marking content it has not
// read. A zero time means "now".
func clampReadAt(at, now time.Time) time.Time {
	if at.IsZero() || at.After(now) {
		return now
	}
	return at
}
