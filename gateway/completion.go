//go:build darwin || linux

package gateway

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/AllenXu93/oneAgent/store"
)

func (g *Gateway) notifications() (store.NotificationStore, error) {
	s, ok := g.store.(store.NotificationStore)
	if !ok {
		return nil, statusError{http.StatusNotImplemented, store.ErrNotificationsUnavailable}
	}
	return s, nil
}

func notificationOwner(name string, t Token) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(name+"\x00"+t.Secret)))
}

func (g *Gateway) completions(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	var after int64
	var limit int
	var err error
	if v := q.Get("after"); v != "" {
		after, err = strconv.ParseInt(v, 10, 64)
		if err != nil {
			return badRequest("invalid after")
		}
	}
	if v := q.Get("limit"); v != "" {
		limit, err = strconv.Atoi(v)
		if err != nil {
			return badRequest("invalid limit")
		}
	}
	limit, err = store.CompletionLimit(after, limit)
	if err != nil {
		return badRequest("%v", err)
	}
	s, err := g.notifications()
	if err != nil {
		return err
	}
	page, err := s.TurnCompletions(r.Context(), after, limit, slices.Collect(maps.Keys(g.allowed)))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, page)
	return nil
}

func (g *Gateway) ingestCompletion(w http.ResponseWriter, r *http.Request) error {
	var e store.TurnCompletion
	if err := decodeLimit(r, &e, 32<<10); err != nil {
		return err
	}
	ref, err := store.ParseRef(e.Session)
	if err != nil || ref.Machine != e.Machine || !e.Valid() {
		return badRequest("invalid terminal turn or session")
	}
	if err = g.checkIngestMachine(r, e.Machine); err != nil {
		return err
	}
	s, err := g.notifications()
	if err != nil {
		return err
	}
	if err = s.WriteCompletion(r.Context(), e); err != nil {
		return err
	}
	if _, ok := ref.ManagedCompletionID(); ok {
		g.publishLocalStoreChange(ref, streamListChanged)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}

func (g *Gateway) notificationDevice(w http.ResponseWriter, r *http.Request) error {
	var d store.NotificationDevice
	if err := decodeLimit(r, &d, 8192); err != nil {
		return err
	}
	remove := r.Method == http.MethodDelete
	if strings.TrimSpace(d.DeviceID) == "" || len(d.DeviceID) > 512 || (!remove && (strings.TrimSpace(d.PushToken) == "" || len(d.PushToken) > 1024)) {
		return badRequest("invalid device registration")
	}
	s, err := g.notifications()
	if err != nil {
		return err
	}
	a := authOf(r)
	if err = s.SetNotificationDevice(r.Context(), notificationOwner(a.Name, a.Token), d, remove); err != nil {
		if errors.Is(err, store.ErrPushTokenInUse) {
			return statusError{http.StatusConflict, err}
		}
		return errors.New("notification device storage failed")
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}

func (g *Gateway) ingestCompletionLinks(w http.ResponseWriter, r *http.Request) error {
	var b store.CompletionLinks
	if err := decodeLimit(r, &b, 1<<20); err != nil {
		return err
	}
	if err := g.checkIngestMachine(r, b.Ref.Machine); err != nil {
		return err
	}
	if b.Ref.Engine == "" || b.Ref.NativeID == "" || len(b.Items) > 200 {
		return badRequest("invalid completion links")
	}
	for _, e := range b.Items {
		if e.Offset < 0 || e.Index < 0 || e.TurnID == "" {
			return badRequest("invalid event position or turn")
		}
	}
	s, ok := g.store.(store.CompletionLinkSink)
	if !ok {
		return statusError{http.StatusNotImplemented, store.ErrNotificationsUnavailable}
	}
	if err := s.LinkCompletionEvents(r.Context(), b); err != nil {
		return err
	}
	g.publishLocalStoreChange(b.Ref, streamTranscript|streamRevised)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}
