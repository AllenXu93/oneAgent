//go:build darwin || linux

package gateway

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

// Keep search terms out of access logs and URLs.
func (g *Gateway) searchMessages(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Cache-Control", "no-store")
	var req struct{ Q, Machine, Engine, After string }
	if err := decodeLimit(r, &req, 8<<10); err != nil {
		return err
	}
	const limit = 30
	q := store.MessageQuery{
		Text: strings.TrimSpace(req.Q), Machine: req.Machine, Engine: req.Engine,
		Machines: slices.Collect(maps.Keys(g.allowed)), Limit: limit + 1,
	}
	if q.Text == "" || len(q.Text) > 512 || strings.ContainsRune(q.Text, 0) {
		return badRequest("q must contain 1–512 bytes without NUL")
	}
	if q.Machine != "" && !g.machineAllowed(q.Machine) {
		return forbidden("machine %s is not allowed", q.Machine)
	}
	if req.After != "" {
		cursor, err := strconv.ParseInt(req.After, 10, 64)
		if err != nil || cursor <= 0 {
			return badRequest("invalid message cursor")
		}
		q.Before = cursor
	}
	searcher, ok := g.store.(store.MessageSearcher)
	if !ok {
		return statusError{http.StatusNotImplemented, errors.New("message search unavailable")}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	// A database candidate can match only injected task context. Only
	// visible matches should count toward the page or its public cursor.
	hits := make([]store.MessageMatch, 0, limit+1)
	for {
		page, err := searcher.SearchMessages(ctx, q)
		if err != nil {
			return err
		}
		for _, hit := range page.Hits {
			row := hit.Session
			if !g.machineAllowed(row.Machine) || row.Owner != "" || row.Archived || row.Parent != "" ||
				q.Machine != "" && row.Machine != q.Machine || q.Engine != "" && row.Engine != q.Engine {
				continue
			}
			hits = append(hits, hit)
		}
		if len(hits) > limit || page.Next <= 0 || page.Next >= q.UpperBound() {
			break
		}
		q.Before = page.Next
	}
	var next string
	if len(hits) > limit {
		hits = hits[:limit]
		next = strconv.FormatInt(hits[limit-1].ID, 10)
	}
	rows := make([]store.Session, len(hits))
	for i := range hits {
		rows[i] = hits[i].Session
	}
	if err := g.decorateSessions(ctx, rows); err != nil {
		return err
	}
	for i := range hits {
		hits[i].Session = rows[i]
	}
	writeJSON(w, http.StatusOK, map[string]any{"hits": hits, "next_cursor": next})
	return nil
}
