//go:build darwin || linux

// Package daemonclient calls the local daemon over its socket. It imports the
// wire contract and the state directory helpers, never the daemon server, so a
// program that only needs to talk to a daemon does not compile the collector,
// uploader, gateways or stores that run it.
package daemonclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/testwait"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/pkg/daemonctl"
	"github.com/AllenXu93/oneAgent/pkg/memory"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// Options configures a connection to the local daemon.
type Options struct {
	// Config supplies the machine's [bin] table, which the state directory
	// helper applies to the engine as a Manager would.
	Config config.Config
	// StateDir is the state directory. Empty means the default one.
	StateDir string
}

// ConversationClient calls the local daemon. Embedded callers can use
// Conversations directly with the same request and response types.
type ConversationClient struct {
	http                  *http.Client
	localCatalogRequested atomic.Bool
}

// ConnectConversations connects to the daemon for opts.StateDir, starting one
// when this process can take the state directory's lock.
func ConnectConversations(ctx context.Context, opts Options, configPath string) (*ConversationClient, error) {
	client, root, err := localConversationClient(opts)
	if err != nil {
		return nil, err
	}
	if client.ready(ctx) {
		return client, nil
	}
	// Only a daemon that owns the state directory starts one. When another one holds
	// the lock it is starting or restarting, and its socket comes up shortly; a
	// second daemon could only lose the lock.
	spawn := false
	if lock, lerr := daemonctl.Lock(root); lerr == nil {
		_ = lock.Close()
		spawn = true
	} else if !errors.Is(lerr, daemonctl.ErrLocked) {
		return nil, lerr
	}
	logPath := filepath.Join(root, "daemon.log")
	if spawn {
		if err = daemonctl.Spawn(root, configPath, logPath); err != nil {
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

func localConversationClient(opts Options) (*ConversationClient, string, error) {
	root, err := session.PrepareStateDir(session.Options{StateDir: opts.StateDir, Config: opts.Config})
	if err != nil {
		return nil, "", err
	}
	path, err := session.DaemonSocket(root)
	if err != nil {
		return nil, "", err
	}
	return socketConversationClient(path), root, nil
}

func socketConversationClient(path string) *ConversationClient {
	dialer := &net.Dialer{Timeout: time.Second}
	return &ConversationClient{http: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", path)
		},
	}}}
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

// Close releases idle connections to the daemon.
func (c *ConversationClient) Close() { c.http.CloseIdleConnections() }

// daemonStarting reports a connection that never reached the daemon because
// its socket was gone or not yet listening: a daemon that is restarting takes
// its socket away for a moment. A reset or EOF after the connection is made
// is retried only for explicit reads, since a send may already have run.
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
		if resp.StatusCode == http.StatusNotFound && path == "/fleet/queue-snapshot" {
			return nil, errLegacyQueue
		}
		if resp.StatusCode == http.StatusNotFound && path == "/fleet/schedules" {
			return nil, errors.New("请升级并重启本机 daemon 以使用定时任务")
		}
		if resp.StatusCode == http.StatusNotFound && (path == "/fleet/desktop-state" || path == "/fleet/desktop-state/save") {
			return nil, errors.New("当前 daemon 不支持桌面状态数据库，请升级并重启本机 oneagent daemon")
		}
		if resp.StatusCode == http.StatusNotFound && (path == "/fleet/btw" || path == "/fleet/btw/turn") {
			return nil, ErrAsideUnavailable
		}
		if resp.StatusCode == http.StatusBadRequest && path == "/fleet/review" {
			if detail := strings.TrimSpace(string(msg)); detail != "" {
				return nil, errors.New(detail)
			}
		}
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

func (c *ConversationClient) Read(ctx context.Context, p daemonapi.ConversationRead) (store.Transcript, error) {
	var u daemonapi.ConversationUpdate
	if err := c.read(ctx, "/conversation/read", p, &u); err != nil {
		return u.Transcript, err
	}
	if u.Error != "" {
		return u.Transcript, errors.New(u.Error)
	}
	return u.Transcript, nil
}

func (c *ConversationClient) Follow(ctx context.Context, p daemonapi.ConversationFollow, send func(daemonapi.ConversationUpdate) error) error {
	body, err := c.request(ctx, "/conversation/follow", p)
	if err != nil {
		return err
	}
	defer body.Close()
	dec := json.NewDecoder(body)
	for {
		var u daemonapi.ConversationUpdate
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

// Interrupted reports a broken transport, including a truncated reply.
func Interrupted(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

// Only side-effect-free calls opt in. A POST may already have taken
// effect when its response is cut short.
func (c *ConversationClient) read(ctx context.Context, path string, in, out any) error {
	for attempt := 0; ; attempt++ {
		err := c.post(ctx, path, in, out)
		if attempt == 2 || !Interrupted(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(testwait.Period((100 * time.Millisecond) << attempt)):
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
func (c *ConversationClient) List(ctx context.Context) (daemonapi.FleetList, error) {
	var out daemonapi.FleetList
	err := c.read(ctx, "/fleet/list", struct{}{}, &out)
	return out, err
}

// FollowList streams one feed until ctx ends. The first message is a full
// snapshot; the rest name only what changed.
func (c *ConversationClient) FollowList(ctx context.Context, source string, send func(daemonapi.FleetFeedMessage) error) error {
	body, err := c.request(ctx, "/fleet/follow", struct {
		Source string `json:"source"`
	}{Source: source})
	if err != nil {
		return err
	}
	defer body.Close()
	dec := json.NewDecoder(body)
	for {
		var msg daemonapi.FleetFeedMessage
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

// ReadWindow reads a conversation's last tail events, or all of them when tail
// is zero. cached permits the daemon to answer from its last collected copy.
func (c *ConversationClient) ReadWindow(ctx context.Context, key string, tail int, cached bool) (store.Transcript, error) {
	var out store.Transcript
	err := c.read(ctx, "/fleet/read", struct {
		Key    string `json:"key"`
		Tail   int    `json:"tail,omitempty"`
		Cached bool   `json:"cached,omitempty"`
	}{Key: key, Tail: tail, Cached: cached}, &out)
	return out, err
}

// ReadEarlier reads tail events before a cursor.
func (c *ConversationClient) ReadEarlier(ctx context.Context, key string, before int64, tail int) (store.Transcript, error) {
	var out store.Transcript
	err := c.read(ctx, "/fleet/read", struct {
		Key    string `json:"key"`
		Before int64  `json:"before"`
		Tail   int    `json:"tail"`
	}{Key: key, Before: before, Tail: tail}, &out)
	return out, err
}

// LastEvents asks when given collected conversations last spoke.
func (c *ConversationClient) LastEvents(ctx context.Context, keys []daemonapi.FleetEventKey) ([]daemonapi.FleetEventTime, error) {
	var out []daemonapi.FleetEventTime
	err := c.read(ctx, "/fleet/last-events", struct {
		Keys []daemonapi.FleetEventKey `json:"keys"`
	}{Keys: keys}, &out)
	return out, err
}

// EnginesFor lists a machine's agent CLI catalog.
func (c *ConversationClient) EnginesFor(ctx context.Context, machine string) ([]daemonapi.FleetEngine, error) {
	var out []daemonapi.FleetEngine
	startup := machine == "" && c.localCatalogRequested.CompareAndSwap(false, true)
	err := c.read(ctx, "/fleet/engines", struct {
		Machine string `json:"machine"`
		Startup bool   `json:"startup,omitempty"`
	}{Machine: machine, Startup: startup}, &out)
	if startup && err != nil {
		c.localCatalogRequested.Store(false)
	}
	return out, err
}

// Agents lists every agent CLI a machine knows about, installed or not.
func (c *ConversationClient) Agents(ctx context.Context, machine string) ([]daemonapi.FleetEngine, error) {
	var out []daemonapi.FleetEngine
	err := c.read(ctx, "/fleet/agents", struct {
		Machine string `json:"machine"`
	}{Machine: machine}, &out)
	return out, err
}

// SyncAgentModels refreshes a single local agent catalog.
func (c *ConversationClient) SyncAgentModels(ctx context.Context, agent string) (bool, error) {
	var updated bool
	err := c.post(ctx, "/fleet/agents/sync-models", struct {
		Agent string `json:"agent"`
	}{Agent: agent}, &updated)
	return updated, err
}

// Machines lists this machine and the others the gateway reports.
func (c *ConversationClient) Machines(ctx context.Context) ([]daemonapi.FleetMachine, error) {
	var out []daemonapi.FleetMachine
	err := c.read(ctx, "/fleet/machines", struct{}{}, &out)
	return out, err
}

// Usage returns token totals over the requested window, from every machine the
// daemon can reach.
func (c *ConversationClient) Usage(ctx context.Context, opts store.UsageOptions) ([]store.UsageRow, error) {
	var out []store.UsageRow
	err := c.read(ctx, "/fleet/usage", struct {
		From   time.Time `json:"from,omitempty"`
		To     time.Time `json:"to,omitempty"`
		Engine string    `json:"engine,omitempty"`
	}{opts.From, opts.To, opts.Engine}, &out)
	return out, err
}

// NewSession starts a conversation on this machine or another one.
func (c *ConversationClient) NewSession(ctx context.Context, p daemonapi.FleetNewSession) (daemonapi.FleetSendResult, error) {
	var out daemonapi.FleetSendResult
	path := "/fleet/new"
	if p.Interactive {
		path += "/interactive"
	}
	err := c.post(ctx, path, p, &out)
	return out, err
}

// SendReceipt reads once. The caller budgets both pending and interrupted lookups.
func (c *ConversationClient) SendReceipt(ctx context.Context, p daemonapi.FleetSendReceipt) (store.SendReceipt, error) {
	var out store.SendReceipt
	err := c.post(ctx, "/fleet/send-receipt", p, &out)
	return out, err
}

// Send adds a message to a conversation.
func (c *ConversationClient) Send(ctx context.Context, p daemonapi.FleetSend) (daemonapi.FleetSendResult, error) {
	var out daemonapi.FleetSendResult
	err := c.post(ctx, "/fleet/send", p, &out)
	return out, err
}

// PromptSuggestion waits for the draft offered by this turn's live worker.
func (c *ConversationClient) PromptSuggestion(ctx context.Context, key, turnID string) (string, error) {
	var text string
	err := c.post(ctx, "/fleet/prompt-suggestion", map[string]string{"key": key, "turn_id": turnID}, &text)
	return text, err
}

// Queued lists messages waiting behind a conversation's running turn.
func (c *ConversationClient) Schedules(ctx context.Context, p store.ScheduleRequest) (out store.ScheduleReply, err error) {
	// A missed response must not create a second rule.
	err = c.post(ctx, "/fleet/schedules", p, &out)
	return out, err
}

var errLegacyQueue = errors.New("legacy daemon queue")

func (c *ConversationClient) QueueSnapshot(ctx context.Context, key string) (store.QueueSnapshot, error) {
	var out store.QueueSnapshot
	err := c.read(ctx, "/fleet/queue-snapshot", map[string]string{"key": key}, &out)
	if errors.Is(err, errLegacyQueue) {
		out.Items, err = c.Queued(ctx, key)
	}
	return out, err
}

func (c *ConversationClient) Queued(ctx context.Context, key string) ([]store.QueuedMessage, error) {
	var out []store.QueuedMessage
	err := c.read(ctx, "/fleet/queue", struct {
		Key string `json:"key"`
	}{key}, &out)
	return out, err
}

// Steer moves a queued message into the running turn.
func (c *ConversationClient) Steer(ctx context.Context, key, turnID string) (daemonapi.FleetSendResult, error) {
	var out daemonapi.FleetSendResult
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

var ErrAsideUnavailable = errors.New("本机后台暂不支持分叉提问")

// AnswerAside uses a dedicated endpoint so older daemons never create an
// unlabelled fork for a side question.
func (c *ConversationClient) AnswerAside(ctx context.Context, key, question string) (string, error) {
	var answer string
	err := c.post(ctx, "/fleet/btw", daemonapi.BTWRequest{Key: key, Question: question}, &answer)
	return answer, err
}

// AsideTurn uses a separate route so old daemons cannot ignore a branch ID
// and silently start a second fork.
func (c *ConversationClient) AsideTurn(ctx context.Context, p daemonapi.BTWTurnRequest, update func(engine.Event)) (daemonapi.BTWTurnResult, error) {
	p.Stream = update != nil
	body, err := c.request(ctx, "/fleet/btw/turn", p)
	if err != nil {
		return daemonapi.BTWTurnResult{}, err
	}
	defer body.Close()
	dec := json.NewDecoder(body)
	for {
		var frame daemonapi.BTWTurnResult
		if err := dec.Decode(&frame); err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return daemonapi.BTWTurnResult{}, err
		}
		if frame.Error != "" {
			return frame, errors.New(frame.Error)
		}
		if frame.Event == nil {
			return frame, nil
		}
		if update != nil {
			update(*frame.Event)
		}
	}
}

// Fork branches a conversation. at is the native message to keep up to, empty
// for the end of the conversation.
func (c *ConversationClient) Fork(ctx context.Context, key, at, prompt string) (daemonapi.FleetSendResult, error) {
	var out daemonapi.FleetSendResult
	err := c.post(ctx, "/fleet/fork", struct {
		Key    string `json:"key"`
		At     string `json:"at,omitempty"`
		Prompt string `json:"prompt"`
	}{key, at, prompt}, &out)
	return out, err
}

// ForkTarget submits an explicit boundary. A distinct path makes older daemons reject it.
func (c *ConversationClient) ForkTarget(ctx context.Context, p daemonapi.ForkRequest) (daemonapi.FleetSendResult, error) {
	var out daemonapi.FleetSendResult
	err := c.post(ctx, "/fleet/fork-target", p, &out)
	return out, err
}

// Compact asks the conversation's CLI to summarize its context. The turn it
// queues is the one whose events report the compaction.
func (c *ConversationClient) Compact(ctx context.Context, key, prompt string) (daemonapi.FleetSendResult, error) {
	var out daemonapi.FleetSendResult
	err := c.post(ctx, "/fleet/compact", struct {
		Key    string `json:"key"`
		Prompt string `json:"prompt"`
	}{key, prompt}, &out)
	return out, err
}

// Quota asks an agent's CLI for the account's subscription usage. machine is
// the machine the agent runs on, empty for this one.
func (c *ConversationClient) Quota(ctx context.Context, engineID, machine string) (daemonapi.FleetQuota, error) {
	var out daemonapi.FleetQuota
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

// ReplyAction answers a notification from an agent.
func (c *ConversationClient) ReplyAction(ctx context.Context, p daemonapi.FleetActionReply) error {
	return c.post(ctx, "/fleet/action", p, &struct{}{})
}

// AttachInfo returns the native session a terminal should attach to.
func (c *ConversationClient) AttachInfo(ctx context.Context, key string) (daemonapi.FleetAttach, error) {
	var out daemonapi.FleetAttach
	err := c.post(ctx, "/fleet/attach", struct {
		Key string `json:"key"`
	}{key}, &out)
	return out, err
}

// Workspaces lists this machine's registered workspaces.
func (c *ConversationClient) Workspaces(ctx context.Context) ([]daemonapi.FleetWorkspace, error) {
	var out []daemonapi.FleetWorkspace
	err := c.read(ctx, "/fleet/workspaces", struct{}{}, &out)
	return out, err
}

// WorkspaceGroups lists workspace groups.
func (c *ConversationClient) WorkspaceGroups(ctx context.Context) ([]store.WorkspaceGroup, error) {
	var out []store.WorkspaceGroup
	err := c.read(ctx, "/fleet/workspace-groups", struct{}{}, &out)
	return out, err
}

// RemoteSettings reads the daemon's gateway configuration. The token is
// reported as set or not, never as a value.
func (c *ConversationClient) RemoteSettings(ctx context.Context) (daemonapi.RemoteSettings, error) {
	var out daemonapi.RemoteSettings
	err := c.read(ctx, "/settings/remote", struct{}{}, &out)
	return out, err
}

// SetRemoteSettings saves the gateway configuration and applies it without a
// restart. An empty Token keeps the stored one.
func (c *ConversationClient) SetRemoteSettings(ctx context.Context, p daemonapi.RemoteSettingsChange) (daemonapi.RemoteSettings, error) {
	var out daemonapi.RemoteSettings
	err := c.post(ctx, "/settings/remote/save", p, &out)
	return out, err
}

func (c *ConversationClient) SetWorkspaceMapping(ctx context.Context, req store.WorkspaceMapping) error {
	return c.post(ctx, "/fleet/workspace-groups/mapping", req, &struct{}{})
}

// MergeWorkspaces merges workspaces into one group.
func (c *ConversationClient) MergeWorkspaces(ctx context.Context, ids []string, name string) (store.WorkspaceGroup, error) {
	var out store.WorkspaceGroup
	err := c.post(ctx, "/fleet/workspace-groups/merge", struct {
		IDs  []string `json:"ids"`
		Name string   `json:"name,omitempty"`
	}{ids, name}, &out)
	return out, err
}

// CreateWorkspace registers a workspace.
func (c *ConversationClient) CreateWorkspace(ctx context.Context, name, path string) error {
	return c.post(ctx, "/fleet/workspace/create", struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}{name, path}, &struct{}{})
}

// SaveWorkspaceDirectories replaces the directories that form a workspace.
func (c *ConversationClient) SaveWorkspaceDirectories(ctx context.Context, req daemonapi.FleetWorkspaceDirectories) error {
	path := "/fleet/workspace/directories"
	if req.Create && req.Machine != "" {
		path = "/fleet/workspace/create-on"
	}
	return c.post(ctx, path, req, &struct{}{})
}

// RenameWorkspace renames a workspace.
func (c *ConversationClient) RenameWorkspace(ctx context.Context, oldName, newName string) error {
	return c.post(ctx, "/fleet/workspace/rename", struct {
		Old string `json:"old"`
		New string `json:"new"`
	}{oldName, newName}, &struct{}{})
}

// RemoveWorkspace unregisters a workspace.
func (c *ConversationClient) RemoveWorkspace(ctx context.Context, name string) error {
	return c.post(ctx, "/fleet/workspace/remove", struct {
		Name string `json:"name"`
	}{name}, &struct{}{})
}

// SetWorkspacePinned pins or unpins a workspace.
func (c *ConversationClient) SetWorkspacePinned(ctx context.Context, name string, pinned bool) error {
	return c.post(ctx, "/fleet/workspace/pin", struct {
		Name   string `json:"name"`
		Pinned bool   `json:"pinned"`
	}{name, pinned}, &struct{}{})
}

// MoveWorkspace moves a workspace within its list.
func (c *ConversationClient) MoveWorkspace(ctx context.Context, name string, delta int) error {
	return c.post(ctx, "/fleet/workspace/move", struct {
		Name  string `json:"name"`
		Delta int    `json:"delta"`
	}{name, delta}, &struct{}{})
}

// ConvertProjectToWorkspace turns an engine project into a workspace.
func (c *ConversationClient) ConvertProjectToWorkspace(ctx context.Context, engineName, projectID, name, fallbackPath string) (daemonapi.FleetWorkspace, error) {
	var out daemonapi.FleetWorkspace
	err := c.post(ctx, "/fleet/workspace/from-project", struct {
		Engine       string `json:"engine"`
		ProjectID    string `json:"project_id"`
		Name         string `json:"name"`
		FallbackPath string `json:"fallback_path"`
	}{engineName, projectID, name, fallbackPath}, &out)
	return out, err
}

// SetSessionWorkspaceOverride assigns a session to a workspace, or to none
// when workspaceID is empty.
func (c *ConversationClient) SetSessionWorkspaceOverride(ctx context.Context, key, workspaceID string) error {
	return c.post(ctx, "/fleet/session/workspace-override", struct {
		Key         string `json:"key"`
		WorkspaceID string `json:"workspace_id"`
	}{key, workspaceID}, &struct{}{})
}

// ListenSession registers an asynchronous, one-shot completion notification.
func (c *ConversationClient) ListenSession(ctx context.Context, p daemonapi.SessionListen) (daemonapi.SessionWatch, error) {
	var out daemonapi.SessionWatch
	err := c.post(ctx, "/session/listen", p, &out)
	return out, err
}

func (c *ConversationClient) ProjectMemory(ctx context.Context, p memory.Action) (memory.Snapshot, error) {
	var out memory.Snapshot
	err := c.post(ctx, "/settings/memory", p, &out)
	return out, err
}

func (c *ConversationClient) SetApproval(ctx context.Context, p daemonapi.FleetApproval) (string, error) {
	var mode string
	err := c.post(ctx, "/fleet/approval", p, &mode)
	return mode, err
}
