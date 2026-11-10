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

func (d *daemon) serveConversations(ctx context.Context, service *Conversations, firstCollect <-chan struct{}) (func(), error) {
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
