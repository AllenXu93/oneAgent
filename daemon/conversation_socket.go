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
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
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
		if err := service.Follow(r.Context(), p, send); err != nil && r.Context().Err() == nil {
			_ = send(ConversationUpdate{Error: err.Error()})
		}
	})
	serveFleet := func(pattern string, handler func(context.Context, *http.Request, http.ResponseWriter)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			handler(r.Context(), r, w)
		})
	}
	serveFleet("POST /fleet/list", func(ctx context.Context, _ *http.Request, w http.ResponseWriter) {
		list, err := fleetService.List(ctx)
		writeFleet(w, list, err)
	})
	serveFleet("POST /fleet/read", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Key string `json:"key"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		t, err := fleetService.Read(ctx, p.Key)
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
	serveFleet("POST /fleet/new", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p FleetNewSession
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.NewSession(ctx, p)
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
			Prompt string `json:"prompt"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		out, err := fleetService.Fork(ctx, p.Key, p.Prompt)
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
	serveFleet("POST /fleet/workspace/remove", func(ctx context.Context, r *http.Request, w http.ResponseWriter) {
		var p struct {
			Name string `json:"name"`
		}
		if !decodeRequest(w, r, &p) {
			return
		}
		writeFleet(w, struct{}{}, fleetService.RemoveWorkspace(ctx, p.Name))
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
		http.Error(w, err.Error(), http.StatusBadRequest)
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
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	log, err := os.OpenFile(filepath.Join(m.Root(), "daemon.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	defer log.Close()
	if configPath != "" {
		configPath, err = filepath.Abs(configPath)
		if err != nil {
			return nil, err
		}
	}
	cmd := exec.Command(exe, DaemonArg, "--state-dir", m.Root(), "--config", configPath)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	go func() { _ = cmd.Wait() }()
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
			return nil, fmt.Errorf("local oneagent daemon did not start; see %s: %w", log.Name(), startup.Err())
		case <-tick.C:
		}
	}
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

func (c *ConversationClient) request(ctx context.Context, path string, p any) (io.ReadCloser, error) {
	data, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://oneagent"+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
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

// ReadSession reads a local or remote conversation by its client key.
func (c *ConversationClient) ReadSession(ctx context.Context, key string) (store.Transcript, error) {
	var out store.Transcript
	err := c.post(ctx, "/fleet/read", struct {
		Key string `json:"key"`
	}{Key: key}, &out)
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

// NewSession starts a conversation on this machine or another one.
func (c *ConversationClient) NewSession(ctx context.Context, p FleetNewSession) (FleetSendResult, error) {
	var out FleetSendResult
	err := c.post(ctx, "/fleet/new", p, &out)
	return out, err
}

// Send adds a message to a conversation.
func (c *ConversationClient) Send(ctx context.Context, p FleetSend) (FleetSendResult, error) {
	var out FleetSendResult
	err := c.post(ctx, "/fleet/send", p, &out)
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

// Fork branches a conversation.
func (c *ConversationClient) Fork(ctx context.Context, key, prompt string) (FleetSendResult, error) {
	var out FleetSendResult
	err := c.post(ctx, "/fleet/fork", struct {
		Key    string `json:"key"`
		Prompt string `json:"prompt"`
	}{key, prompt}, &out)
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

func (c *ConversationClient) CreateWorkspace(ctx context.Context, name, path string) error {
	return c.post(ctx, "/fleet/workspace/create", struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}{name, path}, &struct{}{})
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
