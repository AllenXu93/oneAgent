//go:build darwin || linux

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

const DaemonArg = "__oneagent_daemon"

func (d *daemon) serveConversations(ctx context.Context, service *Conversations, fleetService *Fleet, firstCollect <-chan struct{}) (func(), error) {
	path, err := d.sessions.DaemonSocket()
	if err != nil {
		return nil, err
	}
	// start holds daemon.lock, so any existing socket is from a dead daemon.
	if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	fleetService.serveTurnResults(mux)
	mux.HandleFunc("GET /fleet/terminal", fleetService.serveTerminal)
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /session/listen", func(w http.ResponseWriter, r *http.Request) {
		var p SessionListen
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := d.listenSession(r.Context(), p)
		writeFleet(w, out, err)
	})
	mux.HandleFunc("POST /conversation/read", func(w http.ResponseWriter, r *http.Request) {
		var p ConversationRead
		if !decodeRequest(w, r, &p) {
			return
		}
		t, err := service.Read(r.Context(), p)
		if err != nil && store.IsLocalRef(p.ID) {
			select {
			case <-firstCollect:
				t, err = service.Read(r.Context(), p)
			case <-r.Context().Done():
				return
			}
		}
		update := ConversationUpdate{Transcript: t}
		if err != nil {
			update.Error = err.Error()
		}
		_ = json.NewEncoder(w).Encode(update)
	})
	mux.HandleFunc("POST /conversation/follow", func(w http.ResponseWriter, r *http.Request) {
		var p ConversationFollow
		if !decodeRequest(w, r, &p) {
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		send := func(u ConversationUpdate) error {
			if err := json.NewEncoder(w).Encode(u); err != nil {
				return err
			}
			return http.NewResponseController(w).Flush()
		}
		if store.IsLocalRef(p.ID) {
			select {
			case <-firstCollect:
			case <-r.Context().Done():
				return
			}
		}
		// Fleet decides whether the key is local or remote; a remote one is
		// pushed by the gateway connection rather than read here.
		if err := fleetService.Follow(r.Context(), p, send); err != nil && r.Context().Err() == nil {
			_ = send(ConversationUpdate{Error: err.Error()})
		}
	})
	serveFleet := func(pattern string, handler func(context.Context, *http.Request, http.ResponseWriter)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			handler(r.Context(), r, w)
		})
	}
	serveFleet("POST /fleet/turn-completions", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p completionRequest
		if !decodeRequest(w, r, &p) {
			return
		}
		page, err := fleetService.turnCompletions(ctx, p)
		writeFleet(w, page, err)
	})
	serveFleet("POST /fleet/list", func(ctx context.Context, _ *http.Request, w http.ResponseWriter) {
		list, err := fleetService.List(ctx)
		writeFleet(w, list, err)
	})
	serveFleet("POST /fleet/follow", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Source string `json:"source"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		send := func(m FleetFeedMessage) error {
			if err := json.NewEncoder(w).Encode(m); err != nil {
				return err
			}
			return http.NewResponseController(w).Flush()
		}
		if err := fleetService.FollowList(ctx, p.Source, send); err != nil && r.Context().Err() == nil {
			_ = send(FleetFeedMessage{Source: p.Source, Error: err.Error()})
		}
	})
	serveFleet("POST /fleet/read", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key    string `json:"key"`
			Tail   int    `json:"tail"`
			Before int64  `json:"before"`
			Cached bool   `json:"cached"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		if p.Before != 0 {
			t, err := fleetService.ReadEarlier(ctx, p.Key, p.Before, p.Tail)
			writeFleet(w, t, err)
			return
		}
		t, err := fleetService.ReadWindow(ctx, p.Key, p.Tail, p.Cached)
		writeFleet(w, t, err)
	})
	serveFleet("POST /fleet/last-events", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Keys []FleetEventKey `json:"keys"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.LastEvents(ctx, p.Keys)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/engines", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Machine string `json:"machine"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.EnginesFor(ctx, p.Machine)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/agents", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Machine string `json:"machine"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.Agents(ctx, p.Machine)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/machines", func(ctx context.Context, _ *http.Request, w http.ResponseWriter) {
		out, err := fleetService.Machines(ctx)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/usage", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			From   time.Time `json:"from,omitempty"`
			To     time.Time `json:"to,omitempty"`
			Engine string    `json:"engine,omitempty"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.Usage(ctx, store.UsageOptions{From: p.From, To: p.To, Engine: p.Engine})
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/new", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p FleetNewSession
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.NewSession(ctx, p)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/send-receipt", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p FleetSendReceipt
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.SendReceipt(ctx, p)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/send", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p FleetSend
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.Send(ctx, p)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/queue", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key string `json:"key"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.Queued(ctx, p.Key)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/steer", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key    string `json:"key"`
			TurnID string `json:"turn_id"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.Steer(ctx, p.Key, p.TurnID)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/remove", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key    string `json:"key"`
			TurnID string `json:"turn_id"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.RemoveQueued(ctx, p.Key, p.TurnID))
	})
	serveFleet("POST /fleet/action", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p FleetActionReply
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.ReplyAction(ctx, p))
	})
	serveFleet("POST /fleet/cancel", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key    string `json:"key"`
			TurnID string `json:"turn_id"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.CancelTurn(ctx, p.Key, p.TurnID))
	})
	serveFleet("POST /fleet/fork", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key    string `json:"key"`
			At     string `json:"at,omitempty"`
			Prompt string `json:"prompt"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.Fork(ctx, p.Key, p.At, p.Prompt)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/compact", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key    string `json:"key"`
			Prompt string `json:"prompt"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.Compact(ctx, p.Key, p.Prompt)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/quota", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Engine  string `json:"engine"`
			Machine string `json:"machine"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.Quota(ctx, p.Engine, p.Machine)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/archive", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key      string `json:"key"`
			Archived bool   `json:"archived"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.Archive(ctx, p.Key, p.Archived))
	})
	serveFleet("POST /fleet/rename", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key  string `json:"key"`
			Name string `json:"name"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.Rename(ctx, p.Key, p.Name))
	})
	serveFleet("POST /fleet/mark-read", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Marks map[string]time.Time `json:"marks"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.MarkRead(ctx, p.Marks))
	})
	serveFleet("POST /fleet/attach", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key string `json:"key"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.AttachInfo(ctx, p.Key)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/workspaces", func(ctx context.Context, _ *http.Request, w http.ResponseWriter) {
		out, err := fleetService.Workspaces(ctx)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/workspace/create", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Name string `json:"name"`
			Path string `json:"path"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.CreateWorkspace(ctx, p.Name, p.Path))
	})
	serveFleet("POST /fleet/workspace/rename", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Old string `json:"old"`
			New string `json:"new"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.RenameWorkspace(ctx, p.Old, p.New))
	})
	serveFleet("POST /fleet/workspace/directories", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p FleetWorkspaceDirectories
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.SaveWorkspaceDirectories(ctx, p))
	})
	serveFleet("POST /fleet/workspace/remove", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Name string `json:"name"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.RemoveWorkspace(ctx, p.Name))
	})
	serveFleet("POST /fleet/workspace/pin", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Name   string `json:"name"`
			Pinned bool   `json:"pinned"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.SetWorkspacePinned(ctx, p.Name, p.Pinned))
	})
	serveFleet("POST /fleet/workspace/move", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Name  string `json:"name"`
			Delta int    `json:"delta"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.MoveWorkspace(ctx, p.Name, p.Delta))
	})
	serveFleet("POST /fleet/workspace/from-project", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Engine       string `json:"engine"`
			ProjectID    string `json:"project_id"`
			Name         string `json:"name"`
			FallbackPath string `json:"fallback_path"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.ConvertProjectToWorkspace(ctx, p.Engine, p.ProjectID, p.Name, p.FallbackPath)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/session/workspace-override", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key         string `json:"key"`
			WorkspaceID string `json:"workspace_id"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.SetSessionWorkspaceOverride(ctx, p.Key, p.WorkspaceID))
	})
	serveFleet("POST /fleet/review", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p ReviewAction
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.Review(ctx, p)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/workspace-rules", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var action WorkspaceRulesAction
		if !decodeRequest(w, r, &action) {
			return
		}
		out, err := fleetService.WorkspaceRules(ctx, action)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/workspace-groups", func(ctx context.Context, _ *http.Request, w http.ResponseWriter) {
		out, err := fleetService.WorkspaceGroups(ctx)
		writeFleet(w, out, err)
	})
	serveFleet("POST /fleet/workspace-groups/merge", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			IDs  []string `json:"ids"`
			Name string   `json:"name"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.MergeWorkspaces(ctx, p.IDs, p.Name)
		writeFleet(w, out, err)
	})
	// The settings page reads and writes the daemon's gateway client here. The
	// token never leaves the daemon; a save that leaves it empty keeps the
	// stored one.
	serveFleet("POST /settings/remote", func(_ context.Context, _ *http.Request, w http.ResponseWriter) {
		writeFleet(w, fleetService.RemoteSettings(), nil)
	})
	serveFleet("POST /settings/remote/save", func(_ context.Context, r *http.Request, w http.ResponseWriter) {
		var p RemoteSettingsChange
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.SetRemote(p)
		writeFleet(w, out, err)
	})
	server := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(d.log, "conversation socket:", err)
		}
	}()
	return func() {
		_ = server.Close()
		<-done
	}, nil
}

func decodeRequest(w http.ResponseWriter, r *http.Request, target any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(target); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

func writeFleet(w http.ResponseWriter, value any, err error) {
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, store.ErrSendUnknown) {
			status = http.StatusGatewayTimeout
		} else if errors.Is(err, store.ErrHistoryCursor) {
			status = http.StatusConflict
		}
		http.Error(w, err.Error(), status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

// ConversationClient calls the local daemon. Embedded callers can use
// Conversations directly with the same request and response types.
type ConversationClient struct {
	http *http.Client
}

func ConnectConversations(ctx context.Context, opts Options, configPath string) (*ConversationClient, error) {
	m, err := session.NewManager(session.Options{StateDir: opts.StateDir, Config: opts.Config})
	if err != nil {
		return nil, err
	}
	path, err := m.DaemonSocket()
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{Timeout: time.Second}
	client := &ConversationClient{http: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", path)
		},
	}}}
	if client.ready(ctx) {
		return client, nil
	}
	// Only a daemon that owns the state directory starts one. When another one holds
	// the lock it is starting or restarting, and its socket comes up shortly; a
	// second daemon could only lose the lock.
	spawn := false
	if lock, lerr := lockState(m.Root()); lerr == nil {
		_ = lock.Close()
		spawn = true
	} else if !errors.Is(lerr, errStateLocked) {
		return nil, lerr
	}
	logPath := filepath.Join(m.Root(), "daemon.log")
	if spawn {
		if err = spawnDaemon(m.Root(), configPath, logPath); err != nil {
			return nil, err
		}
	}
	startup, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		if client.ready(startup) {
			return client, nil
		}
		select {
		case <-startup.Done():
			return nil, fmt.Errorf("local oneagent daemon is not ready; see %s: %w", logPath, startup.Err())
		case <-tick.C:
		}
	}
}

// spawnDaemon starts this program again as a daemon for the state directory. It is
// detached, since the window that asked for it may close before the daemon does.
func spawnDaemon(root, configPath, logPath string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer log.Close()
	if configPath != "" {
		if configPath, err = filepath.Abs(configPath); err != nil {
			return err
		}
	}
	cmd := exec.Command(exe, DaemonArg, "--state-dir", root, "--config", configPath)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err = cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func (c *ConversationClient) ready(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://oneagent/health", nil)
	resp, err := c.http.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusNoContent
}

func (c *ConversationClient) Close() { c.http.CloseIdleConnections() }

// daemonStarting reports a connection that never reached the daemon because
// its socket was gone or not yet listening: a daemon that is restarting takes
// its socket away for a moment. A reset or EOF after the connection is made
// is not retried, since a request such as send may already have run.
func daemonStarting(err error) bool {
	return errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED)
}

// daemonDialRetries is about a second of patience for a restarting daemon.
const daemonDialRetries = 5

func (c *ConversationClient) request(ctx context.Context, path string, p any) (io.ReadCloser, error) {
	data, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	var resp *http.Response
	for attempt := 0; ; attempt++ {
		req, rerr := http.NewRequestWithContext(ctx, http.MethodPost, "http://oneagent"+path, bytes.NewReader(data))
		if rerr != nil {
			return nil, rerr
		}
		resp, err = c.http.Do(req)
		if err == nil || !daemonStarting(err) || attempt == daemonDialRetries {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(50*(attempt+1)) * time.Millisecond):
		}
	}
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode == http.StatusGatewayTimeout {
			return nil, fmt.Errorf("%w: %s", store.ErrSendUnknown, msg)
		}
		if resp.StatusCode == http.StatusConflict && path == "/fleet/read" {
			return nil, store.ErrHistoryCursor
		}
		return nil, fmt.Errorf("local daemon: %s: %s", resp.Status, msg)
	}
	return resp.Body, nil
}

func (c *ConversationClient) Read(ctx context.Context, p ConversationRead) (store.Transcript, error) {
	body, err := c.request(ctx, "/conversation/read", p)
	if err != nil {
		return store.Transcript{}, err
	}
	defer body.Close()
	var u ConversationUpdate
	if err = json.NewDecoder(body).Decode(&u); err != nil {
		return u.Transcript, err
	}
	if u.Error != "" {
		return u.Transcript, errors.New(u.Error)
	}
	return u.Transcript, nil
}

func (c *ConversationClient) Follow(ctx context.Context, p ConversationFollow, send func(ConversationUpdate) error) error {
	body, err := c.request(ctx, "/conversation/follow", p)
	if err != nil {
		return err
	}
	defer body.Close()
	dec := json.NewDecoder(body)
	for {
		var u ConversationUpdate
		if err = dec.Decode(&u); err != nil {
			if errors.Is(err, io.EOF) {
				return io.ErrUnexpectedEOF
			}
			return err
		}
		if u.Error != "" {
			return errors.New(u.Error)
		}
		if err = send(u); err != nil || u.Done {
			return err
		}
	}
}

func (c *ConversationClient) post(ctx context.Context, path string, in, out any) error {
	body, err := c.request(ctx, path, in)
	if err != nil {
		return err
	}
	defer body.Close()
	return json.NewDecoder(body).Decode(out)
}

// List asks the daemon for the merged local and remote session list.
func (c *ConversationClient) List(ctx context.Context) (FleetList, error) {
	var out FleetList
	err := c.post(ctx, "/fleet/list", struct{}{}, &out)
	return out, err
}

// FollowList streams one feed until ctx ends. The first message is a full
// snapshot; the rest name only what changed.
func (c *ConversationClient) FollowList(ctx context.Context, source string, send func(FleetFeedMessage) error) error {
	body, err := c.request(ctx, "/fleet/follow", struct {
		Source string `json:"source"`
	}{Source: source})
	if err != nil {
		return err
	}
	defer body.Close()
	dec := json.NewDecoder(body)
	for {
		var msg FleetFeedMessage
		if err = dec.Decode(&msg); err != nil {
			if errors.Is(err, io.EOF) {
				return io.ErrUnexpectedEOF
			}
			return err
		}
		if err = send(msg); err != nil {
			return err
		}
	}
}

// ReadSession reads a local or remote conversation by its client key.
func (c *ConversationClient) ReadSession(ctx context.Context, key string) (store.Transcript, error) {
	return c.ReadWindow(ctx, key, 0, false)
}

func (c *ConversationClient) ReadWindow(ctx context.Context, key string, tail int, cached bool) (store.Transcript, error) {
	var out store.Transcript
	err := c.post(ctx, "/fleet/read", struct {
		Key    string `json:"key"`
		Tail   int    `json:"tail,omitempty"`
		Cached bool   `json:"cached,omitempty"`
	}{Key: key, Tail: tail, Cached: cached}, &out)
	return out, err
}

func (c *ConversationClient) ReadEarlier(ctx context.Context, key string, before int64, tail int) (store.Transcript, error) {
	var out store.Transcript
	err := c.post(ctx, "/fleet/read", struct {
		Key    string `json:"key"`
		Before int64  `json:"before"`
		Tail   int    `json:"tail"`
	}{Key: key, Before: before, Tail: tail}, &out)
	return out, err
}

// LastEvents asks when given collected conversations last spoke.
func (c *ConversationClient) LastEvents(ctx context.Context, keys []FleetEventKey) ([]FleetEventTime, error) {
	var out []FleetEventTime
	err := c.post(ctx, "/fleet/last-events", struct {
		Keys []FleetEventKey `json:"keys"`
	}{Keys: keys}, &out)
	return out, err
}

// EnginesFor lists a machine's agent CLI catalog.
func (c *ConversationClient) EnginesFor(ctx context.Context, machine string) ([]FleetEngine, error) {
	var out []FleetEngine
	err := c.post(ctx, "/fleet/engines", struct {
		Machine string `json:"machine"`
	}{Machine: machine}, &out)
	return out, err
}

// Agents lists every agent CLI a machine knows about, installed or not.
func (c *ConversationClient) Agents(ctx context.Context, machine string) ([]FleetEngine, error) {
	var out []FleetEngine
	err := c.post(ctx, "/fleet/agents", struct {
		Machine string `json:"machine"`
	}{Machine: machine}, &out)
	return out, err
}

// Machines lists this machine and the others the gateway reports.
func (c *ConversationClient) Machines(ctx context.Context) ([]FleetMachine, error) {
	var out []FleetMachine
	err := c.post(ctx, "/fleet/machines", struct{}{}, &out)
	return out, err
}

// Usage returns token totals over the requested window, from every machine the
// daemon can reach.
func (c *ConversationClient) Usage(ctx context.Context, opts store.UsageOptions) ([]store.UsageRow, error) {
	var out []store.UsageRow
	err := c.post(ctx, "/fleet/usage", struct {
		From   time.Time `json:"from,omitempty"`
		To     time.Time `json:"to,omitempty"`
		Engine string    `json:"engine,omitempty"`
	}{opts.From, opts.To, opts.Engine}, &out)
	return out, err
}

// NewSession starts a conversation on this machine or another one.
func (c *ConversationClient) NewSession(ctx context.Context, p FleetNewSession) (FleetSendResult, error) {
	var out FleetSendResult
	err := c.post(ctx, "/fleet/new", p, &out)
	return out, err
}

// Send adds a message to a conversation.
func (c *ConversationClient) SendReceipt(ctx context.Context, p FleetSendReceipt) (store.SendReceipt, error) {
	var out store.SendReceipt
	err := c.post(ctx, "/fleet/send-receipt", p, &out)
	return out, err
}

func (c *ConversationClient) Send(ctx context.Context, p FleetSend) (FleetSendResult, error) {
	var out FleetSendResult
	err := c.post(ctx, "/fleet/send", p, &out)
	return out, err
}

func (c *ConversationClient) Queued(ctx context.Context, key string) ([]store.QueuedMessage, error) {
	var out []store.QueuedMessage
	err := c.post(ctx, "/fleet/queue", struct {
		Key string `json:"key"`
	}{key}, &out)
	return out, err
}

// Steer moves a queued message into the running turn.
func (c *ConversationClient) Steer(ctx context.Context, key, turnID string) (FleetSendResult, error) {
	var out FleetSendResult
	err := c.post(ctx, "/fleet/steer", struct {
		Key    string `json:"key"`
		TurnID string `json:"turn_id"`
	}{key, turnID}, &out)
	return out, err
}

// RemoveQueued removes a message waiting behind the running turn.
func (c *ConversationClient) RemoveQueued(ctx context.Context, key, turnID string) error {
	return c.post(ctx, "/fleet/remove", struct {
		Key    string `json:"key"`
		TurnID string `json:"turn_id"`
	}{key, turnID}, &struct{}{})
}

// CancelTurn stops the running turn on a session.
func (c *ConversationClient) CancelTurn(ctx context.Context, key, turnID string) error {
	return c.post(ctx, "/fleet/cancel", struct {
		Key    string `json:"key"`
		TurnID string `json:"turn_id"`
	}{key, turnID}, &struct{}{})
}

// Fork branches a conversation. at is the native message to keep up to, empty
// for the end of the conversation.
func (c *ConversationClient) Fork(ctx context.Context, key, at, prompt string) (FleetSendResult, error) {
	var out FleetSendResult
	err := c.post(ctx, "/fleet/fork", struct {
		Key    string `json:"key"`
		At     string `json:"at,omitempty"`
		Prompt string `json:"prompt"`
	}{key, at, prompt}, &out)
	return out, err
}

// Compact asks the conversation's CLI to summarize its context. The turn it
// queues is the one whose events report the compaction.
func (c *ConversationClient) Compact(ctx context.Context, key, prompt string) (FleetSendResult, error) {
	var out FleetSendResult
	err := c.post(ctx, "/fleet/compact", struct {
		Key    string `json:"key"`
		Prompt string `json:"prompt"`
	}{key, prompt}, &out)
	return out, err
}

// Quota asks an agent's CLI for the account's subscription usage. machine is
// the machine the agent runs on, empty for this one.
func (c *ConversationClient) Quota(ctx context.Context, engineID, machine string) (FleetQuota, error) {
	var out FleetQuota
	err := c.post(ctx, "/fleet/quota", struct {
		Engine  string `json:"engine"`
		Machine string `json:"machine"`
	}{engineID, machine}, &out)
	return out, err
}

// Archive hides or shows a conversation.
func (c *ConversationClient) Archive(ctx context.Context, key string, archived bool) error {
	return c.post(ctx, "/fleet/archive", struct {
		Key      string `json:"key"`
		Archived bool   `json:"archived"`
	}{key, archived}, &struct{}{})
}

// Rename changes a managed conversation's name.
func (c *ConversationClient) Rename(ctx context.Context, key, name string) error {
	return c.post(ctx, "/fleet/rename", struct {
		Key  string `json:"key"`
		Name string `json:"name"`
	}{key, name}, &struct{}{})
}

// MarkRead shares read marks for the given window keys through the gateway, so
// this account's other devices show the same read state.
func (c *ConversationClient) MarkRead(ctx context.Context, marks map[string]time.Time) error {
	return c.post(ctx, "/fleet/mark-read", struct {
		Marks map[string]time.Time `json:"marks"`
	}{marks}, &struct{}{})
}

func (c *ConversationClient) ReplyAction(ctx context.Context, p FleetActionReply) error {
	return c.post(ctx, "/fleet/action", p, &struct{}{})
}

// AttachInfo returns the native session a terminal should attach to.
func (c *ConversationClient) AttachInfo(ctx context.Context, key string) (FleetAttach, error) {
	var out FleetAttach
	err := c.post(ctx, "/fleet/attach", struct {
		Key string `json:"key"`
	}{key}, &out)
	return out, err
}

// Workspaces lists this machine's registered workspaces.
func (c *ConversationClient) Workspaces(ctx context.Context) ([]FleetWorkspace, error) {
	var out []FleetWorkspace
	err := c.post(ctx, "/fleet/workspaces", struct{}{}, &out)
	return out, err
}

func (c *ConversationClient) WorkspaceGroups(ctx context.Context) ([]store.WorkspaceGroup, error) {
	var out []store.WorkspaceGroup
	err := c.post(ctx, "/fleet/workspace-groups", struct{}{}, &out)
	return out, err
}

// RemoteSettings reads the daemon's gateway configuration. The token is
// reported as set or not, never as a value.
func (c *ConversationClient) RemoteSettings(ctx context.Context) (RemoteSettings, error) {
	var out RemoteSettings
	err := c.post(ctx, "/settings/remote", struct{}{}, &out)
	return out, err
}

// SetRemoteSettings saves the gateway configuration and applies it without a
// restart. An empty Token keeps the stored one.
func (c *ConversationClient) SetRemoteSettings(ctx context.Context, p RemoteSettingsChange) (RemoteSettings, error) {
	var out RemoteSettings
	err := c.post(ctx, "/settings/remote/save", p, &out)
	return out, err
}

func (c *ConversationClient) MergeWorkspaces(ctx context.Context, ids []string, name string) (store.WorkspaceGroup, error) {
	var out store.WorkspaceGroup
	err := c.post(ctx, "/fleet/workspace-groups/merge", struct {
		IDs  []string `json:"ids"`
		Name string   `json:"name,omitempty"`
	}{ids, name}, &out)
	return out, err
}

func (c *ConversationClient) CreateWorkspace(ctx context.Context, name, path string) error {
	return c.post(ctx, "/fleet/workspace/create", struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}{name, path}, &struct{}{})
}

func (c *ConversationClient) SaveWorkspaceDirectories(ctx context.Context, req FleetWorkspaceDirectories) error {
	return c.post(ctx, "/fleet/workspace/directories", req, &struct{}{})
}

func (c *ConversationClient) RenameWorkspace(ctx context.Context, oldName, newName string) error {
	return c.post(ctx, "/fleet/workspace/rename", struct {
		Old string `json:"old"`
		New string `json:"new"`
	}{oldName, newName}, &struct{}{})
}

func (c *ConversationClient) RemoveWorkspace(ctx context.Context, name string) error {
	return c.post(ctx, "/fleet/workspace/remove", struct {
		Name string `json:"name"`
	}{name}, &struct{}{})
}

func (c *ConversationClient) SetWorkspacePinned(ctx context.Context, name string, pinned bool) error {
	return c.post(ctx, "/fleet/workspace/pin", struct {
		Name   string `json:"name"`
		Pinned bool   `json:"pinned"`
	}{name, pinned}, &struct{}{})
}

func (c *ConversationClient) MoveWorkspace(ctx context.Context, name string, delta int) error {
	return c.post(ctx, "/fleet/workspace/move", struct {
		Name  string `json:"name"`
		Delta int    `json:"delta"`
	}{name, delta}, &struct{}{})
}

func (c *ConversationClient) ConvertProjectToWorkspace(ctx context.Context, engineName, projectID, name, fallbackPath string) (FleetWorkspace, error) {
	var out FleetWorkspace
	err := c.post(ctx, "/fleet/workspace/from-project", struct {
		Engine       string `json:"engine"`
		ProjectID    string `json:"project_id"`
		Name         string `json:"name"`
		FallbackPath string `json:"fallback_path"`
	}{engineName, projectID, name, fallbackPath}, &out)
	return out, err
}

func (c *ConversationClient) SetSessionWorkspaceOverride(ctx context.Context, key, workspaceID string) error {
	return c.post(ctx, "/fleet/session/workspace-override", struct {
		Key         string `json:"key"`
		WorkspaceID string `json:"workspace_id"`
	}{key, workspaceID}, &struct{}{})
}

// RunChild runs an automatically started daemon until its context ends or its
// state directory is removed.
func RunChild(ctx context.Context, opts Options) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if _, err := os.Stat(opts.StateDir); errors.Is(err, os.ErrNotExist) {
					cancel()
					return
				}
			}
		}
	}()
	return Run(ctx, opts)
}

// ListenSession registers an asynchronous, one-shot completion notification.
func (c *ConversationClient) ListenSession(ctx context.Context, p SessionListen) (SessionWatch, error) {
	var out SessionWatch
	err := c.post(ctx, "/session/listen", p, &out)
	return out, err
}
