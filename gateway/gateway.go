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

	"github.com/AllenXu93/oneAgent/internal/gatewaytoken"
	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/pkg/gatewayhttp"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/AllenXu93/oneAgent/store"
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
	AssistantOwner string `toml:"assistant_owner"`
	HandoffOnly    bool   `toml:"handoff_only"`
	Secret         string `toml:"secret"`
	Control        bool   `toml:"control"`
	Ingest         bool   `toml:"ingest"`
	Machine        string `toml:"machine"`
}

// DispatchFunc sends a command to a machine and returns its JSON result. The
// default is fleet.Dispatch; a test substitutes it.
type DispatchFunc func(ctx context.Context, machine string, command store.Command) (string, error)

// Options configures a Gateway.
type Options struct {
	AssistantSocket string
	Handoffs        handoff.Documents
	SharedStreams   bool
	Store           store.Store
	Mode            Mode
	Tokens          map[string]Token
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
	assistants      assistantHub
	assistantSocket string
	handoffs        handoff.Documents
	store           store.Store
	mode            Mode
	tokens          map[string]Token
	allowed         map[string]bool
	dispatch        DispatchFunc
	timeout         time.Duration
	log             io.Writer
	mux             *http.ServeMux
	hub             *streamHub
	live            *liveDrafts
	shared          store.StreamRelay
	streamNode      string
	terminals       terminalJoins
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
		if name == "" || !gatewaytoken.Valid(token.Secret) {
			return nil, fmt.Errorf("gateway: token %q needs a valid per-device secret", name)
		}
	}
	if opts.Mode == "" {
		opts.Mode = ModeTailnet
	}
	if opts.Mode != ModeTailnet && opts.Mode != ModePublic {
		return nil, fmt.Errorf("gateway: mode must be %q or %q, got %q", ModeTailnet, ModePublic, opts.Mode)
	}
	live := newLiveDrafts()
	if opts.Dispatch == nil {
		db := opts.Store
		opts.Dispatch = func(ctx context.Context, machine string, command store.Command) (string, error) {
			return fleet.DispatchWithNotify(ctx, db, machine, command, live.wakeCommands)
		}
	}
	if opts.Timeout <= 0 {
		opts.Timeout = fleet.Timeout + 10*time.Second
	}
	if opts.Log == nil {
		opts.Log = io.Discard
	}
	g := &Gateway{assistantSocket: opts.AssistantSocket,
		store: opts.Store, mode: opts.Mode, tokens: opts.Tokens, dispatch: opts.Dispatch,
		timeout: opts.Timeout, log: opts.Log, mux: http.NewServeMux(),
		allowed: map[string]bool{}, hub: newStreamHub(), live: live,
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
	g.mux.Handle("POST /v1/assistant/hosts", g.guard(false, g.routeAssistant))
	g.mux.Handle("GET /v1/assistant/connect", g.guard(false, g.connectAssistant))
	g.mux.Handle("POST /v1/assistant", g.guard(false, assistantHandler(opts.AssistantSocket)))
	return g, nil
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Session lists are large JSON documents and the desktop refreshes them
	// often. Compress the API, not the embedded app files: those may be served
	// as ranges and are already small.
	// The stream upgrades the connection, which a gzip writer in front of the
	// handler would break: it no longer offers the underlying connection.
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") && strings.HasPrefix(r.URL.Path, "/v1/") {
		w.Header().Add("Vary", "Accept-Encoding")
		// Fetch controls Accept-Encoding itself. A session reader can
		// request the dictionary representation as a media type instead.
		w.Header().Add("Vary", "Accept")
		switch enc := gatewayhttp.PreferredEncoding(r.Header.Get("Accept-Encoding")); {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/sessions") && strings.TrimSpace(strings.SplitN(r.Header.Get("Accept"), ",", 2)[0]) == sessionMediaType:
			w = sessionResponse{w, true}
		case enc == gatewayhttp.SessionEncoding:
			w = sessionResponse{w, false}
		case enc == "gzip":
			gw := &gzipResponse{ResponseWriter: w}
			defer gw.Close()
			w = gw
		}
	}
	g.mux.ServeHTTP(w, r)
}

// sessionResponse marks single JSON replies for dictionary compression.
// Upgrades, no-content replies and raw downloads bypass it.
type sessionResponse struct {
	http.ResponseWriter
	media bool
}

const sessionMediaType = "application/vnd.oneagent.session.zstd.v1"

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
	g.mux.HandleFunc("GET /v1/stream/browser", g.browserStream)
	g.mux.Handle("GET /v1/sessions", g.guard(false, g.list))
	g.mux.Handle("GET /v1/sessions/search", g.guard(false, g.searchSessions))
	g.mux.Handle("POST /v1/messages/search", g.guard(false, g.searchMessages))
	g.mux.Handle("GET /v1/sessions/{ref}", g.guard(false, g.get))
	g.mux.Handle("GET /v1/sessions/{ref}/resolve", g.guard(false, g.resolveSession))
	g.mux.Handle("GET /v1/sessions/{ref}/agents", g.guard(false, g.childAgents))
	g.mux.Handle("GET /v1/sessions/{ref}/cost", g.guard(false, g.sessionCost))
	g.mux.Handle("GET /v1/sessions/{ref}/events", g.guard(false, g.events))
	g.mux.Handle("GET /v1/sessions/{ref}/file", g.guard(false, g.sessionFile))
	g.mux.Handle("GET /v1/sessions/{ref}/queue", g.guard(true, g.queue))
	g.mux.Handle("GET /v1/machines", g.guard(false, g.machines))
	g.mux.Handle("POST /v1/machines/{machine}/directories", g.guard(true, g.browseDirectories))
	g.mux.Handle("GET /v1/machines/{machine}", g.guard(false, g.machine))
	g.mux.Handle("GET /v1/machines/{machine}/runs/{request_id}", g.guard(true, g.createReceipt))
	g.mux.Handle("GET /v1/usage", g.guard(false, g.usage))
	g.mux.Handle("GET /v1/workspaces", g.guard(false, g.workspaces))
	g.mux.Handle("GET /v1/workspaces/rules", g.authenticated(g.machineWorkspaceRules))
	g.mux.Handle("GET /v1/workspaces/{id}/rules", g.guard(true, g.editWorkspaceRules))
	g.mux.Handle("POST /v1/workspaces/{id}/rules", g.guard(true, g.editWorkspaceRules))
	g.mux.Handle("PUT /v1/workspaces/{id}/rules", g.guard(true, g.editWorkspaceRules))
	g.mux.Handle("POST /v1/workspaces/merge", g.guard(true, g.mergeWorkspaces))
	g.mux.Handle("PUT /v1/workspaces/mapping", g.guard(true, g.setWorkspaceMapping))
	g.mux.Handle("POST /v1/workspaces/directories", g.guard(true, g.workspaceDirectories))
	g.mux.Handle("POST /v1/workspaces/create", g.guard(true, g.createWorkspace))
	g.mux.Handle("POST /v1/sessions", g.guard(true, g.create))
	g.mux.Handle("POST /v1/sessions/interactive", g.guard(true, g.create))
	g.mux.Handle("POST /v1/sessions/copy", g.guard(true, g.create))
	g.mux.Handle("POST /v1/sessions/fork", g.guard(true, g.create))
	g.mux.Handle("POST /v1/sessions/copy-history", g.guard(true, g.create))
	g.mux.Handle("POST /v1/sessions/flags", g.guard(true, g.setSessionFlags))
	g.mux.Handle("POST /v1/sessions/read", g.guard(true, g.markReads))
	g.mux.Handle("POST /v1/sessions/{ref}/approval", g.guard(true, g.setApproval))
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
	g.mux.Handle("POST /v1/sessions/{ref}/rename", g.guard(true, g.rename))
	g.mux.Handle("POST /v1/sessions/{ref}/read", g.guard(true, g.markRead))
	g.mux.Handle("POST /v1/ingest/heartbeat", g.guardIngest(g.ingestHeartbeat))
	g.mux.Handle("GET /v1/ingest/stream", g.guardIngest(g.ingestLive))
	g.mux.Handle("POST /v1/ingest/sessions", g.guardIngest(g.ingestBatch))
	g.mux.Handle("POST /v1/ingest/sessions/delete", g.guardIngest(g.ingestDelete))
	g.mux.Handle("POST /v1/ingest/sessions/takeover", g.guardIngest(g.ingestTakeover))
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
		// Advertise request compression support on normal API responses, including
		// the heartbeat sent before each daemon upload pass.
		if _, ok := w.(sessionResponse); ok {
			w.Header().Set("Accept-Encoding", gatewayhttp.SupportedEncodings)
		} else {
			w.Header().Set("Accept-Encoding", "gzip")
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
	return g.lookupToken(strings.TrimSpace(header[len(prefix):]))
}

func (g *Gateway) lookupToken(got string) (string, Token, bool) {
	for name, token := range g.tokens {
		if subtle.ConstantTimeCompare([]byte(got), []byte(token.Secret)) == 1 {
			return name, token, true
		}
	}
	return "", Token{}, false
}

func decode(r *http.Request, target any) error {
	return decodeLimit(r, target, 1<<20)
}

func decodeLimit(r *http.Request, target any, limit int64) error {
	// Bound both the wire bytes and the expanded JSON. Always read to EOF
	// before applying a write: gzip verifies its checksum at the end.
	encoding := strings.ToLower(strings.TrimSpace(strings.Join(r.Header.Values("Content-Encoding"), ",")))
	switch encoding {
	case "", "identity", "gzip", gatewayhttp.SessionEncoding:
	default:
		return statusError{http.StatusUnsupportedMediaType, errors.New("unsupported content encoding")}
	}
	data, err := gatewayhttp.ReadBody(r.Body, encoding, limit)
	if err == nil {
		err = json.Unmarshal(data, target)
	}
	if err == nil {
		return nil
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return statusError{http.StatusRequestEntityTooLarge, tooLarge}
	}
	return badRequest("invalid JSON body: %v", err)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	if reply, ok := w.(sessionResponse); ok {
		data, err := json.Marshal(value)
		if err != nil {
			http.Error(w, "invalid gateway response", http.StatusInternalServerError)
			return
		}
		data, compressed := gatewayhttp.EncodeSession(data)
		if compressed && reply.media {
			w.Header().Set("Content-Type", sessionMediaType)
		} else if compressed {
			w.Header().Set("Content-Encoding", gatewayhttp.SessionEncoding)
		}
		w.WriteHeader(status)
		_, _ = w.Write(data)
		return
	}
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
