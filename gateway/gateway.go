//go:build darwin || linux

// Package gateway serves oneAgent's sessions and controls over HTTP. It is a
// transport, not another implementation: listing reads the shared store, and
// sending uses the same command queue as the command line. A phone talks to it
// instead of holding database credentials.
package gateway

import (
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/fleet"
	"github.com/AllenXu93/oneAgent/handoff"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/streamproto"
)

// Mode says how the gateway is reached. The handlers are the same either way;
// the mode only decides what startup validation the caller applies.
type Mode string

const (
	// ModeTailnet is a gateway bound to a Tailscale address: the network already
	// encrypts the connection.
	ModeTailnet Mode = "tailnet"
	// ModePublic is a gateway on a public network. Its caller must terminate TLS,
	// either here or at a reverse proxy.
	ModePublic Mode = "public"
)

// Token is one device's credential. Only a token with Control can change state;
// Ingest is for a machine's daemon, which uploads sessions and claims commands
// without database access. Machine, when set, limits Ingest to that machine.
type Token struct {
	HandoffOnly bool   `toml:"handoff_only"`
	Secret      string `toml:"secret"`
	Control     bool   `toml:"control"`
	Ingest      bool   `toml:"ingest"`
	Machine     string `toml:"machine"`
}

// DispatchFunc sends a command to a machine and returns its JSON result. The
// default is fleet.Dispatch; a test substitutes it.
type DispatchFunc func(ctx context.Context, machine string, command store.Command) (string, error)

// Options configures a Gateway.
type Options struct {
	Handoffs      handoff.Documents
	SharedStreams bool
	Store         store.Store
	Mode          Mode
	Tokens        map[string]Token
	// AllowMachines limits both reads and writes. Empty means every machine in
	// the shared store.
	AllowMachines []string
	// Dispatch overrides how a command reaches its machine. Nil means
	// fleet.Dispatch over Store.
	Dispatch DispatchFunc
	// Timeout bounds one command. Zero means fleet.Timeout plus ten seconds.
	Timeout time.Duration
	// Log receives internal errors. Nil discards them.
	Log io.Writer
}

// Gateway is an http.Handler. It does not own the store; the caller closes it.
type Gateway struct {
	handoffs   handoff.Documents
	store      store.Store
	mode       Mode
	tokens     map[string]Token
	allowed    map[string]bool
	dispatch   DispatchFunc
	timeout    time.Duration
	log        io.Writer
	mux        *http.ServeMux
	hub        *streamHub
	live       *liveDrafts
	shared     store.StreamRelay
	streamNode string
	terminals  terminalJoins
}

// New validates the options and builds the route table.
func New(opts Options) (*Gateway, error) {
	if opts.Store == nil {
		return nil, errors.New("gateway: no store")
	}
	if len(opts.Tokens) == 0 {
		return nil, errors.New("gateway: at least one token is required")
	}
	for name, token := range opts.Tokens {
		if name == "" || token.Secret == "" {
			return nil, fmt.Errorf("gateway: token %q has no secret", name)
		}
	}
	if opts.Mode == "" {
		opts.Mode = ModeTailnet
	}
	if opts.Mode != ModeTailnet && opts.Mode != ModePublic {
		return nil, fmt.Errorf("gateway: mode must be %q or %q, got %q", ModeTailnet, ModePublic, opts.Mode)
	}
	if opts.Dispatch == nil {
		db := opts.Store
		opts.Dispatch = func(ctx context.Context, machine string, command store.Command) (string, error) {
			return fleet.Dispatch(ctx, db, machine, command)
		}
	}
	if opts.Timeout <= 0 {
		opts.Timeout = fleet.Timeout + 10*time.Second
	}
	if opts.Log == nil {
		opts.Log = io.Discard
	}
	g := &Gateway{
		store: opts.Store, mode: opts.Mode, tokens: opts.Tokens, dispatch: opts.Dispatch,
		timeout: opts.Timeout, log: opts.Log, mux: http.NewServeMux(),
		allowed: map[string]bool{}, hub: newStreamHub(), live: newLiveDrafts(),
	}
	if opts.SharedStreams {
		g.shared, _ = opts.Store.(store.StreamRelay)
		if g.shared != nil {
			g.streamNode = rand.Text()
		}
	}
	for _, machine := range opts.AllowMachines {
		if machine != "" {
			g.allowed[machine] = true
		}
	}
	g.handoffs = opts.Handoffs
	if g.handoffs == nil {
		g.handoffs, _ = opts.Store.(handoff.Documents)
	}
	g.routes()
	return g, nil
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Session lists are large JSON documents and the desktop refreshes them
	// often. Compress the API, not the embedded app files: those may be served
	// as ranges and are already small.
	// The stream upgrades the connection, which a gzip writer in front of the
	// handler would break: it no longer offers the underlying connection.
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") && strings.HasPrefix(r.URL.Path, "/v1/") && acceptsGzip(r.Header.Get("Accept-Encoding")) {
		gw := &gzipResponse{ResponseWriter: w}
		g.mux.ServeHTTP(gw, r)
		_ = gw.Close()
		return
	}
	g.mux.ServeHTTP(w, r)
}

func acceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		encoding := strings.TrimSpace(strings.SplitN(part, ";", 2)[0])
		if strings.EqualFold(encoding, "gzip") {
			return true
		}
	}
	return false
}

// gzipResponse delays the header until the first body write, so a handler
// that writes no body does not claim an encoding it did not produce.
type gzipResponse struct {
	http.ResponseWriter
	status  int
	started bool
	w       *gzip.Writer
}

func (g *gzipResponse) WriteHeader(code int) {
	if g.status == 0 {
		g.status = code
	}
}

func (g *gzipResponse) Write(p []byte) (int, error) {
	if !g.started {
		g.started = true
		h := g.Header()
		h.Del("Content-Length")
		h.Add("Vary", "Accept-Encoding")
		h.Set("Content-Encoding", "gzip")
		status := g.status
		if status == 0 {
			status = http.StatusOK
		}
		g.ResponseWriter.WriteHeader(status)
		g.w = gzip.NewWriter(g.ResponseWriter)
	}
	return g.w.Write(p)
}

// Flush keeps streaming handlers working; the API has no stream yet, but a
// wrapper that silently drops Flusher would break one added later.
func (g *gzipResponse) Flush() {
	if !g.started {
		_, _ = g.Write(nil)
	}
	_ = g.w.Flush()
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (g *gzipResponse) Close() error {
	if !g.started {
		status := g.status
		if status == 0 {
			status = http.StatusOK
		}
		g.ResponseWriter.WriteHeader(status)
		return nil
	}
	return g.w.Close()
}

func (g *Gateway) routes() {
	g.mux.HandleFunc("GET /healthz", g.health)
	g.mux.Handle("GET /v1/notifications/completions", g.guard(false, g.completions))
	g.mux.Handle("POST /v1/notifications/devices", g.guard(false, g.notificationDevice))
	g.mux.Handle("DELETE /v1/notifications/devices", g.guard(false, g.notificationDevice))
	g.mux.Handle("POST /v1/ingest/completion-links", g.guardIngest(g.ingestCompletionLinks))
	g.mux.Handle("POST /v1/ingest/completions", g.guardIngest(g.ingestCompletion))
	g.mux.HandleFunc("GET /v1/stream", g.stream)
	g.mux.Handle("GET /v1/sessions", g.guard(false, g.list))
	g.mux.Handle("GET /v1/sessions/{ref}", g.guard(false, g.get))
	g.mux.Handle("GET /v1/sessions/{ref}/agents", g.guard(false, g.childAgents))
	g.mux.Handle("GET /v1/sessions/{ref}/cost", g.guard(false, g.sessionCost))
	g.mux.Handle("GET /v1/sessions/{ref}/events", g.guard(false, g.events))
	g.mux.Handle("GET /v1/sessions/{ref}/queue", g.guard(true, g.queue))
	g.mux.Handle("GET /v1/machines", g.guard(false, g.machines))
	g.mux.Handle("GET /v1/machines/{machine}", g.guard(false, g.machine))
	g.mux.Handle("GET /v1/usage", g.guard(false, g.usage))
	g.mux.Handle("GET /v1/workspaces", g.guard(false, g.workspaces))
	g.mux.Handle("GET /v1/workspaces/rules", g.authenticated(g.machineWorkspaceRules))
	g.mux.Handle("GET /v1/workspaces/{id}/rules", g.guard(true, g.editWorkspaceRules))
	g.mux.Handle("POST /v1/workspaces/{id}/rules", g.guard(true, g.editWorkspaceRules))
	g.mux.Handle("PUT /v1/workspaces/{id}/rules", g.guard(true, g.editWorkspaceRules))
	g.mux.Handle("POST /v1/workspaces/merge", g.guard(true, g.mergeWorkspaces))
	g.mux.Handle("POST /v1/sessions", g.guard(true, g.create))
	g.mux.Handle("POST /v1/sessions/read", g.guard(true, g.markReads))
	g.mux.Handle("POST /v1/sessions/{ref}/turns/{turn}/actions/{action}", g.guard(true, g.replyAction))
	g.mux.Handle("GET /v1/sessions/{ref}/terminal", g.guard(true, g.openTerminal))
	g.mux.Handle("GET /v1/ingest/sessions/{ref}/terminal/{id}", g.guardIngest(g.ingestTerminal))
	g.mux.Handle("POST /v1/sessions/{ref}/messages", g.guard(true, g.send))
	g.mux.Handle("GET /v1/sessions/{ref}/messages/{request_id}", g.guard(true, g.sendReceipt))
	g.mux.Handle("POST /v1/sessions/{ref}/steer", g.guard(true, g.steer))
	g.mux.Handle("POST /v1/sessions/{ref}/remove", g.guard(true, g.removeQueued))
	g.mux.Handle("POST /v1/sessions/{ref}/cancel", g.guard(true, g.cancel))
	g.mux.Handle("POST /v1/sessions/{ref}/stop", g.guard(true, g.stop))
	g.mux.Handle("POST /v1/sessions/{ref}/archive", g.guard(true, g.archive))
	g.mux.Handle("POST /v1/sessions/{ref}/read", g.guard(true, g.markRead))
	g.mux.Handle("POST /v1/ingest/heartbeat", g.guardIngest(g.ingestHeartbeat))
	g.mux.Handle("GET /v1/ingest/stream", g.guardIngest(g.ingestLive))
	g.mux.Handle("POST /v1/ingest/sessions", g.guardIngest(g.ingestBatch))
	g.mux.Handle("POST /v1/ingest/sessions/delete", g.guardIngest(g.ingestDelete))
	g.mux.Handle("POST /v1/ingest/machine", g.guardIngest(g.ingestMachine))
	g.mux.Handle("POST /v1/ingest/commands/claim", g.guardIngest(g.ingestClaim))
	g.mux.Handle("POST /v1/ingest/commands/{id}/finish", g.guardIngest(g.ingestFinish))
	g.handoffRoutes()
	g.registerTurnResults()
	g.registerSchedules()
	g.registerShares()
	g.registerPullReview()
	g.webRoutes()
}

func (g *Gateway) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mode": string(g.mode)})
}

// handler returns an HTTP status for a failure. A handler that returns nil has
// already written its response.
type handler func(http.ResponseWriter, *http.Request) error

func (g *Gateway) guard(control bool, fn handler) http.Handler {
	return g.authenticated(func(w http.ResponseWriter, r *http.Request, token Token) error {
		if token.HandoffOnly {
			return forbidden("this token only delegates by reference")
		}
		if control && !token.Control {
			return statusError{http.StatusForbidden, errors.New("this token is read-only")}
		}
		// An ingest token is not a reader. Control tokens keep full access.
		if !control && token.Ingest && !token.Control {
			return statusError{http.StatusForbidden, errors.New("this token can only upload")}
		}
		return fn(w, r)
	})
}

func (g *Gateway) guardIngest(fn handler) http.Handler {
	return g.authenticated(func(w http.ResponseWriter, r *http.Request, token Token) error {
		if token.HandoffOnly || !token.Ingest {
			return statusError{http.StatusForbidden, errors.New("this token cannot upload")}
		}
		return fn(w, r)
	})
}

// authenticated resolves the token before the handler runs and stores it on the
// request so an ingest handler can enforce the token's machine.
func (g *Gateway) authenticated(fn func(http.ResponseWriter, *http.Request, Token) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, token, ok := g.authenticate(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "missing or invalid bearer token")
			return
		}
		ctx := context.WithValue(r.Context(), authKey{}, auth{Name: name, Token: token})
		if err := fn(w, r.WithContext(ctx), token); err != nil {
			g.fail(w, err)
		}
	})
}

type authKey struct{}

type auth struct {
	Name  string
	Token Token
}

func authOf(r *http.Request) auth {
	got, _ := r.Context().Value(authKey{}).(auth)
	return got
}

func (g *Gateway) authenticate(r *http.Request) (string, Token, bool) {
	const prefix = "Bearer "
	header := r.Header.Get("Authorization")
	if len(header) <= len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return "", Token{}, false
	}
	got := strings.TrimSpace(header[len(prefix):])
	for name, token := range g.tokens {
		if subtle.ConstantTimeCompare([]byte(got), []byte(token.Secret)) == 1 {
			return name, token, true
		}
	}
	return "", Token{}, false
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
		rows, total = kept, len(kept)
	}
	// Read marks are shared state, not part of the row the machine uploaded.
	// A store that does not keep them leaves each device its own.
	if marker, ok := g.store.(store.ReadMarker); ok && len(rows) > 0 {
		refs := make([]store.Ref, len(rows))
		for i := range rows {
			refs[i] = rows[i].Ref
		}
		if marks, err := marker.ReadMarks(ctx, refs); err == nil {
			for i := range rows {
				if at, found := marks[rows[i].Ref.String()]; found {
					rows[i].ReadAt = at
				}
			}
		}
	}
	return rows, total, nil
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

func (g *Gateway) events(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.parseRef(r)
	if err != nil {
		return err
	}
	values := r.URL.Query()
	p := fleet.ReadParams{Ref: ref}
	switch view := values.Get("view"); view {
	case "", string(session.ViewChat), string(session.ViewFull):
		p.View = session.View(view)
	case "raw":
		p.Raw = true
	default:
		return badRequest("view must be chat, full or raw")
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

type newRequest struct {
	Machine         string   `json:"machine"`
	Engine          string   `json:"engine"`
	CWD             string   `json:"cwd"`
	Workspace       string   `json:"workspace"`
	CreateWorkspace string   `json:"create_workspace"`
	Worktree        string   `json:"worktree"`
	Resume          string   `json:"resume"`
	Fork            bool     `json:"fork"`
	ForkAt          string   `json:"fork_at"`
	Force           bool     `json:"force"`
	Name            string   `json:"name"`
	Prompt          string   `json:"prompt"`
	Model           string   `json:"model"`
	Effort          string   `json:"effort"`
	Images          []string `json:"images"`
	AttachmentIDs   []string `json:"attachment_ids"`
	RequestID       string   `json:"request_id"`
}

func (g *Gateway) create(w http.ResponseWriter, r *http.Request) error {
	var req newRequest
	if err := decodeLimit(r, &req, store.CommandBodyLimit); err != nil {
		return err
	}
	if req.Machine == "" {
		return badRequest("machine is required")
	}
	if !g.machineAllowed(req.Machine) {
		return forbidden("machine %s is not allowed", req.Machine)
	}
	if req.Engine == "" {
		return badRequest("engine is required")
	}
	if err := checkControlRef(store.Ref{NativeID: req.Resume}); err != nil {
		return err
	}
	if req.CWD == "" && req.Workspace == "" {
		return badRequest("cwd or workspace is required")
	}
	if strings.TrimSpace(req.Prompt) == "" && len(req.Images) == 0 && len(req.AttachmentIDs) == 0 {
		return badRequest("prompt is required")
	}
	command := store.Command{
		Kind: "run", Engine: req.Engine, CWD: req.CWD, Workspace: req.Workspace,
		CreateWorkspace: req.CreateWorkspace, Worktree: req.Worktree,
		Resume: req.Resume, Fork: req.Fork, ForkAt: req.ForkAt, Force: req.Force,
		Name: req.Name, Prompt: req.Prompt, Model: req.Model, Effort: req.Effort,
		Images: req.Images,
	}
	if err := g.checkAttachments(r, &command, req.AttachmentIDs, req.RequestID); err != nil {
		return err
	}
	result, err := g.dispatchCommand(r, req.Machine, command)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"result": result})
	return nil
}

type sendRequest struct {
	Text          string   `json:"text"`
	Images        []string `json:"images"`
	Model         string   `json:"model"`
	Effort        string   `json:"effort"`
	Queue         bool     `json:"queue"`
	TurnID        string   `json:"turn_id"`
	ManagedID     string   `json:"managed_id"`
	AttachmentIDs []string `json:"attachment_ids"`
	RequestID     string   `json:"request_id"`
}

func (g *Gateway) send(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.parseControlRef(r)
	if err != nil {
		return err
	}
	var req sendRequest
	if err = decodeLimit(r, &req, store.CommandBodyLimit); err != nil {
		return err
	}
	if strings.TrimSpace(req.Text) == "" && len(req.Images) == 0 && len(req.AttachmentIDs) == 0 {
		return badRequest("text is required")
	}
	row, err := fleet.Get(r.Context(), g.store, ref)
	if err != nil {
		return notFound(err)
	}
	command := store.Command{
		Kind: "send", Text: req.Text, Images: req.Images, Model: req.Model,
		Effort: req.Effort, Queue: req.Queue, TurnID: req.TurnID,
	}
	id := req.ManagedID
	if req.RequestID != "" {
		// Keyed sends target the authorized session even on older daemons.
		id = row.ManagedID
	}
	nativeSend := len(req.AttachmentIDs) > 0
	if req.RequestID != "" && !nativeSend {
		info, err := g.store.ReadMachine(r.Context(), ref.Machine)
		if err == nil {
			nativeSend = info.CommandVersion >= 6
		}
	}
	if nativeSend {
		// The target machine resolves the current run from this authorized
		// native session; row changes must not alter an idempotent command.
		command.Kind, command.Engine, command.NativeID = "send_message", row.Engine, row.NativeID
		if len(req.AttachmentIDs) > 0 {
			command.Kind = "send_attachment"
		}
		command.TurnID = ""
	} else {
		if id == "" {
			id = row.ManagedID
		}
		if id != "" {
			command.ID = id
		} else {
			if row.CWD == "" {
				return badRequest("session %s has no working directory to resume in", ref)
			}
			command = store.Command{
				Kind: "run", Engine: row.Engine, CWD: row.CWD, Resume: row.NativeID, Force: row.Engine == "codex",
				Prompt: req.Text, Images: req.Images, Model: req.Model, Effort: req.Effort,
			}
		}
	}
	if req.RequestID != "" {
		// Even legacy commands carry the ref for owner-scoped receipt reads.
		command.Engine, command.NativeID = row.Engine, row.NativeID
		if command.RequestDigest, err = req.digest(ref); err != nil {
			return err
		}
	}
	if err = g.checkAttachments(r, &command, req.AttachmentIDs, req.RequestID); err != nil {
		return err
	}
	result, err := g.dispatchCommand(r, row.Machine, command)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"result": result})
	return nil
}

func (g *Gateway) steer(w http.ResponseWriter, r *http.Request) error {
	return g.managedCommand(w, r, "steer")
}

func (g *Gateway) queue(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.parseRef(r)
	if err != nil {
		return err
	}
	row, err := fleet.Get(r.Context(), g.store, ref)
	if err != nil {
		return notFound(err)
	}
	var result any = []store.QueuedMessage{}
	if row.ManagedID != "" {
		result, err = g.dispatchCommand(r, row.Machine, store.Command{Kind: "queue", ID: row.ManagedID})
		if err != nil {
			return err
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"result": result})
	return nil
}

func (g *Gateway) removeQueued(w http.ResponseWriter, r *http.Request) error {
	return g.managedCommand(w, r, "remove")
}

func (g *Gateway) cancel(w http.ResponseWriter, r *http.Request) error {
	return g.managedCommand(w, r, "cancel")
}

func (g *Gateway) stop(w http.ResponseWriter, r *http.Request) error {
	return g.managedCommand(w, r, "stop")
}

func (g *Gateway) managedCommand(w http.ResponseWriter, r *http.Request, kind string) error {
	ref, err := g.parseControlRef(r)
	if err != nil {
		return err
	}
	row, err := fleet.Get(r.Context(), g.store, ref)
	if err != nil {
		return notFound(err)
	}
	var body struct {
		TurnID    string `json:"turn_id"`
		ManagedID string `json:"managed_id"`
	}
	if r.ContentLength != 0 {
		if err = decode(r, &body); err != nil {
			return err
		}
	}
	id := body.ManagedID
	if id == "" {
		id = row.ManagedID
	}
	if id == "" {
		return badRequest("session %s is not managed by oneagent", ref)
	}
	result, err := g.dispatchCommand(r, row.Machine, store.Command{Kind: kind, ID: id, TurnID: body.TurnID})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"result": result})
	return nil
}

func (g *Gateway) archive(w http.ResponseWriter, r *http.Request) error {
	ref, err := g.parseControlRef(r)
	if err != nil {
		return err
	}
	var body struct {
		Archived  bool   `json:"archived"`
		ManagedID string `json:"managed_id"`
	}
	if r.ContentLength != 0 {
		if err = decode(r, &body); err != nil {
			return err
		}
	}
	row, err := fleet.Get(r.Context(), g.store, ref)
	if err != nil {
		return notFound(err)
	}
	id := body.ManagedID
	if id == "" {
		id = row.ManagedID
	}
	result, err := g.dispatchCommand(r, ref.Machine, store.Command{
		Kind: "archive", ID: id, Engine: ref.Engine, NativeID: ref.NativeID, Archived: body.Archived,
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"result": result})
	return nil
}

func (g *Gateway) dispatchCommand(r *http.Request, machine string, command store.Command) (any, error) {
	ctx, cancel := context.WithTimeout(r.Context(), g.timeout)
	defer cancel()
	out, err := g.dispatch(ctx, machine, command)
	if err != nil {
		if errors.Is(err, store.ErrRequestConflict) {
			return nil, statusError{http.StatusConflict, err}
		}
		if errors.Is(err, store.ErrSendUnknown) {
			return nil, statusError{http.StatusGatewayTimeout, err}
		}
		return nil, statusError{http.StatusBadGateway, err}
	}
	var result any
	if json.Unmarshal([]byte(out), &result) != nil {
		return out, nil
	}
	return result, nil
}

func (g *Gateway) parseRef(r *http.Request) (store.Ref, error) {
	ref, err := store.ParseRef(r.PathValue("ref"))
	if err != nil {
		return ref, badRequest("%v", err)
	}
	if !g.machineAllowed(ref.Machine) {
		return ref, forbidden("machine %s is not allowed", ref.Machine)
	}
	return ref, nil
}

func (g *Gateway) parseControlRef(r *http.Request) (store.Ref, error) {
	ref, err := g.parseRef(r)
	if err != nil {
		return ref, err
	}
	return ref, checkControlRef(ref)
}

func checkControlRef(ref store.Ref) error {
	if _, ok := ref.ManagedCompletionID(); ok {
		return forbidden("completion history is read-only")
	}
	return nil
}

func (g *Gateway) machineAllowed(machine string) bool {
	return len(g.allowed) == 0 || g.allowed[machine]
}

func decode(r *http.Request, target any) error {
	return decodeLimit(r, target, 1<<20)
}

func decodeLimit(r *http.Request, target any, limit int64) error {
	if err := json.NewDecoder(io.LimitReader(r.Body, limit)).Decode(target); err != nil {
		return badRequest("invalid JSON body: %v", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

type statusError struct {
	code int
	err  error
}

func (e statusError) Error() string { return e.err.Error() }
func (e statusError) Unwrap() error { return e.err }

func (g *Gateway) fail(w http.ResponseWriter, err error) {
	var status statusError
	switch {
	case errors.As(err, &status):
		writeError(w, status.code, status.err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		writeError(w, http.StatusGatewayTimeout, "the machine did not answer in time")
	default:
		fmt.Fprintf(g.log, "gateway: %v\n", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

func badRequest(format string, args ...any) error {
	return statusError{http.StatusBadRequest, fmt.Errorf(format, args...)}
}

func forbidden(format string, args ...any) error {
	return statusError{http.StatusForbidden, fmt.Errorf(format, args...)}
}

// notFound maps a store's missing-row error to 404. The stores do not share a
// sentinel error, so the message is what tells them apart.
func notFound(err error) error {
	if strings.Contains(err.Error(), "no session") || strings.Contains(err.Error(), "no information for machine") {
		return statusError{http.StatusNotFound, err}
	}
	return err
}

func boolParam(text string) bool {
	switch strings.ToLower(text) {
	case "1", "true", "yes":
		return true
	}
	return false
}

func intParam(text string, fallback int) int {
	if text == "" {
		return fallback
	}
	value, err := strconv.Atoi(text)
	if err != nil || value < 0 {
		return fallback
	}
	return value
}
