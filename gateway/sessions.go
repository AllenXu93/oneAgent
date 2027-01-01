//go:build darwin || linux

package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/pkg/streamproto"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

func (g *Gateway) searchSessions(w http.ResponseWriter, r *http.Request) error {
	values := r.URL.Query()
	query := strings.TrimSpace(values.Get("q"))
	if query == "" || len(query) > 512 {
		return badRequest("q must contain 1–512 bytes")
	}
	limit := min(max(intParam(values.Get("limit"), 50), 1), 100)
	q := store.SessionQuery{
		Query: query, Machine: values.Get("machine"), Engine: values.Get("engine"),
		Active: boolParam(values.Get("active")), Machines: slices.Collect(maps.Keys(g.allowed)), Limit: limit + 1,
	}
	if q.Machine != "" && !g.machineAllowed(q.Machine) {
		return forbidden("machine %s is not allowed", q.Machine)
	}
	if cursor := values.Get("after"); cursor != "" {
		var position store.SessionPosition
		decoded, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || json.Unmarshal(decoded, &position) != nil || position.Updated.IsZero() ||
			position.Ref.Machine == "" || position.Ref.Engine == "" || position.Ref.NativeID == "" {
			return badRequest("invalid session cursor")
		}
		q.After = &position
	}
	rows, total, err := g.querySessions(r.Context(), q)
	if err != nil {
		return err
	}
	var next string
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[limit-1]
		cursor, err := json.Marshal(store.SessionPosition{Ref: last.Ref, Updated: last.Updated})
		if err != nil {
			return err
		}
		next = base64.RawURLEncoding.EncodeToString(cursor)
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": rows, "total": total, "next_cursor": next})
	return nil
}

func (g *Gateway) list(w http.ResponseWriter, r *http.Request) error {
	values := r.URL.Query()
	q := store.SessionQuery{
		Machine:     values.Get("machine"),
		Engine:      values.Get("engine"),
		CWD:         values.Get("cwd"),
		Workspace:   values.Get("workspace"),
		WorkspaceID: values.Get("workspace_id"),
		Active:      boolParam(values.Get("active")),
		Managed:     boolParam(values.Get("managed")),
		Archived:    boolParam(values.Get("archived")),
		Limit:       intParam(values.Get("limit"), 100),
	}
	if q.Machine != "" && !g.machineAllowed(q.Machine) {
		return forbidden("machine %s is not allowed", q.Machine)
	}
	rows, total, err := g.querySessions(r.Context(), q)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": rows, "total": total})
	return nil
}

// querySessions reads a list and drops the machines this gateway does not
// serve. The REST list and the stream share it, so both show the same rows.
func (g *Gateway) querySessions(ctx context.Context, q store.SessionQuery) ([]store.Session, int, error) {
	if len(q.Machines) == 0 {
		q.Machines = slices.Collect(maps.Keys(g.allowed))
	}
	rows, total, err := g.store.QuerySessions(ctx, q)
	if err != nil {
		return nil, 0, err
	}
	if len(g.allowed) > 0 {
		kept := rows[:0]
		for _, row := range rows {
			if g.machineAllowed(row.Machine) {
				kept = append(kept, row)
			}
		}
		rows = kept
	}
	if err := g.decorateSessions(ctx, rows); err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}

func (g *Gateway) decorateSessions(ctx context.Context, rows []store.Session) error {
	// Read marks are shared state, not part of the row the machine uploaded.
	// A store that does not keep them leaves each device its own.
	if len(rows) > 0 {
		refs := make([]store.Ref, len(rows))
		for i := range rows {
			refs[i] = rows[i].Ref
		}
		if flags, ok := g.store.(store.SessionFlagStore); ok {
			values, err := flags.SessionFlags(ctx, refs)
			if err != nil {
				return err
			}
			for i := range rows {
				rows[i].SessionFlags = values[rows[i].Ref.String()]
			}
		}
		if marker, ok := g.store.(store.ReadMarker); ok {
			if marks, err := marker.ReadMarks(ctx, refs); err == nil {
				for i := range rows {
					if at, found := marks[rows[i].Ref.String()]; found {
						rows[i].ReadAt = at
					}
				}
			}
		}
	}
	return nil
}

func (g *Gateway) get(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.parseRef(r)
	if err != nil {
		return err
	}
	row, err := fleet.Get(r.Context(), g.store, ref)
	if err != nil {
		return notFound(err)
	}
	writeJSON(w, http.StatusOK, row)
	return nil
}

// resolveSession uses the same driver URI parser and matching rules as
// desktop. A watch names a managed session on the sending machine only.
func (g *Gateway) resolveSession(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.parseRef(r)
	if err != nil {
		return err
	}
	if _, err = fleet.Get(r.Context(), g.store, ref); err != nil {
		return notFound(err)
	}
	values := r.URL.Query()
	watch, raw := values.Get("watch"), values.Get("link")
	if (watch == "") == (raw == "") {
		return badRequest("expected one watch or session link")
	}
	link := engine.SessionLink{Machine: ref.Machine, ID: watch}
	if raw != "" {
		var ok bool
		link, ok = engine.ParseSessionLink(raw)
		if !ok {
			return badRequest("invalid session link")
		}
	}
	missing := statusError{http.StatusNotFound, errors.New("session unavailable or ambiguous")}
	if link.Machine != "" && !g.machineAllowed(link.Machine) {
		return missing
	}
	rows, _, err := g.store.QuerySessions(r.Context(), store.SessionQuery{LinkID: link.ID, Machine: link.Machine, Engine: link.Engine, Machines: slices.Collect(maps.Keys(g.allowed))})
	if err != nil {
		return err
	}
	i, ok := engine.ResolveSessionLink(engine.SessionTarget{Machine: ref.Machine}, link, rows, func(s store.Session) engine.SessionTarget {
		if !g.machineAllowed(s.Machine) || s.Parent != "" || s.Owner != "" || watch != "" && s.ManagedID != watch {
			return engine.SessionTarget{}
		}
		return engine.SessionTarget{Key: s.Ref.String(), Machine: s.Machine, Engine: s.Engine, NativeID: s.NativeID, ManagedID: s.ManagedID}
	})
	if !ok {
		return missing
	}
	writeJSON(w, http.StatusOK, rows[i])
	return nil
}

func (g *Gateway) events(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.parseRef(r)
	if err != nil {
		return err
	}
	values := r.URL.Query()
	p := fleet.ReadParams{Ref: ref}
	switch view := values.Get("view"); view {
	case "", string(session.ViewChat), string(session.ViewFull), string(session.ViewSummary), string(session.ViewTurn):
		p.View = session.View(view)
	case "raw":
		p.Raw = true
	default:
		return badRequest("view must be chat, full, raw, summary or turn")
	}
	if text := values.Get("after"); text != "" {
		if p.After, err = strconv.ParseInt(text, 10, 64); err != nil {
			return badRequest("after must be an integer")
		}
	}
	if text := values.Get("tail"); text != "" {
		if p.Tail, err = strconv.Atoi(text); err != nil || p.Tail < 0 {
			return badRequest("tail must be a non-negative integer")
		}
	}
	// A reader that appends pages to a transcript needs the stored events; it
	// canonicalizes the whole transcript itself once the pages are joined.
	p.Window = boolParam(values.Get("window"))
	if value := values.Get("before"); value != "" {
		p.Before, err = strconv.ParseInt(value, 10, 64)
		if err != nil || p.Before <= 0 || p.After != 0 {
			return badRequest("before must be a positive cursor without after")
		}
		p.Window = true
	}
	if p.View == session.ViewSummary || p.View == session.ViewTurn {
		return g.foldedHistory(w, r, p)
	}
	if p.Window {
		if p.Tail == 0 {
			p.Tail = 200
		}
		if p.Tail > streamproto.MaxWatchTail || p.After != 0 {
			return badRequest("invalid history window")
		}
	}
	p.SkipCanonical = boolParam(values.Get("skip_canonical"))
	// A client that asks for all=true wants the whole transcript; the default
	// tail keeps a phone's first load small.
	if p.After == 0 && p.Tail == 0 && !boolParam(values.Get("all")) {
		p.Tail = 200
	}
	transcript, err := fleet.Read(r.Context(), g.store, p)
	if errors.Is(err, store.ErrHistoryCursor) {
		return statusError{http.StatusConflict, err}
	}
	if err != nil {
		return err
	}
	if p.Before > 0 {
		transcript.ResultSummaries = g.historyResults(r.Context(), ref, transcript.Events)
	}
	if !p.Raw && !p.SkipCanonical && (p.View == session.ViewDefault || p.View == session.ViewChat) {
		transcript.Events = displayEvents(ref.Engine, transcript.Events)
	}
	writeJSON(w, http.StatusOK, transcript)
	return nil
}

// machines lists every machine the database has heard from, with the ones this
// token may read only.
func (g *Gateway) machines(w http.ResponseWriter, r *http.Request) error {
	lister, ok := g.store.(store.MachineLister)
	if !ok {
		return statusError{http.StatusNotImplemented, errors.New("this gateway cannot list machines")}
	}
	list, err := lister.Machines(r.Context())
	if err != nil {
		return err
	}
	kept := make([]store.MachineStatus, 0, len(list))
	for _, machine := range list {
		if g.machineAllowed(machine.Machine) {
			kept = append(kept, machine)
		}
	}
	writeJSON(w, http.StatusOK, kept)
	return nil
}

// usage reports token totals per hour across the machines this token can read.
// Each row also carries the money those tokens cost, priced here so a phone
// needs no copy of the rate table; the desktop still prices its own rows for
// the aliases and filters that live only in its preferences.
func (g *Gateway) usage(w http.ResponseWriter, r *http.Request) error {
	querier, ok := g.store.(store.UsageQuerier)
	if !ok {
		return statusError{http.StatusNotImplemented, errors.New("this gateway cannot report usage")}
	}
	values := r.URL.Query()
	opts := store.UsageOptions{Engine: values.Get("engine")}
	from, err := timeParam(values.Get("from"))
	if err != nil {
		return badRequest("from: %v", err)
	}
	to, err := timeParam(values.Get("to"))
	if err != nil {
		return badRequest("to: %v", err)
	}
	opts.From, opts.To = from, to
	rows, err := querier.Usage(r.Context(), opts)
	if err != nil {
		return err
	}
	if machine := values.Get("machine"); machine != "" {
		if !g.machineAllowed(machine) {
			return forbidden("machine %s is not allowed", machine)
		}
		kept := rows[:0]
		for _, row := range rows {
			if row.Machine == machine {
				kept = append(kept, row)
			}
		}
		rows = kept
	}
	if len(g.allowed) > 0 {
		kept := rows[:0]
		for _, row := range rows {
			if g.machineAllowed(row.Machine) {
				kept = append(kept, row)
			}
		}
		rows = kept
	}
	priced := make([]pricedUsage, len(rows))
	for i, row := range rows {
		cost, ok := priceUsage(row)
		priced[i] = pricedUsage{UsageRow: row, CostUSD: cost, Priced: ok}
	}
	writeJSON(w, http.StatusOK, priced)
	return nil
}

// timeParam reads an RFC 3339 timestamp or a YYYY-MM-DD date in local time.
func timeParam(value string) (time.Time, error) {
	if value == "" {
		return time.Time{}, nil
	}
	if at, err := time.Parse(time.RFC3339, value); err == nil {
		return at, nil
	}
	return time.ParseInLocation("2006-01-02", value, time.Local)
}

func (g *Gateway) machine(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("machine")
	if !g.machineAllowed(name) {
		return forbidden("machine %s is not allowed", name)
	}
	info, err := fleet.Machine(r.Context(), g.store, name)
	if err != nil {
		return notFound(err)
	}
	writeJSON(w, http.StatusOK, info)
	return nil
}
