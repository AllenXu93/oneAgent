package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/testwait"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/pkg/daemonclient"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// daemonAPI is the local daemon client the window talks to. The daemon owns
// the SQLite store, the session manager and the gateway connection, so the
// window never opens a database or reaches another machine by itself.
type daemonAPI interface {
	List(ctx context.Context) (daemonapi.FleetList, error)
	FollowList(ctx context.Context, source string, send func(daemonapi.FleetFeedMessage) error) error
	Read(ctx context.Context, p daemonapi.ConversationRead) (store.Transcript, error)
	Follow(ctx context.Context, p daemonapi.ConversationFollow, send func(daemonapi.ConversationUpdate) error) error
	ReadSession(ctx context.Context, key string) (store.Transcript, error)
	TurnCompletions(ctx context.Context, after int64, limit int) (store.TurnCompletionPage, error)
	LastEvents(ctx context.Context, keys []daemonapi.FleetEventKey) ([]daemonapi.FleetEventTime, error)
	EnginesFor(ctx context.Context, machine string) ([]daemonapi.FleetEngine, error)
	Agents(ctx context.Context, machine string) ([]daemonapi.FleetEngine, error)
	SyncAgentModels(ctx context.Context, agent string) (bool, error)
	Machines(ctx context.Context) ([]daemonapi.FleetMachine, error)
	Usage(ctx context.Context, opts store.UsageOptions) ([]store.UsageRow, error)
	NewSession(ctx context.Context, p daemonapi.FleetNewSession) (daemonapi.FleetSendResult, error)
	Send(ctx context.Context, p daemonapi.FleetSend) (daemonapi.FleetSendResult, error)
	Steer(ctx context.Context, key, turnID string) (daemonapi.FleetSendResult, error)
	Queued(ctx context.Context, key string) ([]store.QueuedMessage, error)
	RemoveQueued(ctx context.Context, key, turnID string) error
	CancelTurn(ctx context.Context, key, turnID string) error
	ForkTarget(ctx context.Context, req daemonapi.ForkRequest) (daemonapi.FleetSendResult, error)
	Compact(ctx context.Context, key, prompt string) (daemonapi.FleetSendResult, error)
	Quota(ctx context.Context, engine, machine string) (daemonapi.FleetQuota, error)
	Archive(ctx context.Context, key string, archived bool) error
	Rename(ctx context.Context, key, name string) error
	AttachInfo(ctx context.Context, key string) (daemonapi.FleetAttach, error)
	Workspaces(ctx context.Context) ([]daemonapi.FleetWorkspace, error)
	CreateWorkspace(ctx context.Context, name, path string) error
	SaveWorkspaceDirectories(ctx context.Context, req daemonapi.FleetWorkspaceDirectories) error
	RenameWorkspace(ctx context.Context, oldName, newName string) error
	RemoveWorkspace(ctx context.Context, name string) error
	WorkspaceGroups(ctx context.Context) ([]store.WorkspaceGroup, error)
	SetWorkspaceMapping(ctx context.Context, req store.WorkspaceMapping) error
	MergeWorkspaces(ctx context.Context, ids []string, name string) (store.WorkspaceGroup, error)
	RemoteSettings(ctx context.Context) (daemonapi.RemoteSettings, error)
	SetRemoteSettings(ctx context.Context, p daemonapi.RemoteSettingsChange) (daemonapi.RemoteSettings, error)
	Close()
}

// readSharer is the daemon client part that shares read marks with the gateway.
// A test substitute that only lists rows does not implement it.
type readSharer interface {
	MarkRead(ctx context.Context, marks map[string]time.Time) error
}

// Sessions reads local transcripts from the daemon and remote archives through
// that same daemon. It keeps only the window's own preferences.
type Sessions struct {
	cfg           config.Config
	conversations daemonAPI

	mu     sync.RWMutex
	routes map[string]route
	status string

	// The daemon owns persistence. prefsMu protects the window's read cache.
	state      desktopStore
	prefsMu    sync.RWMutex
	prefs      uiPrefs
	sharedRead map[string]time.Time

	// The daemon pushes this machine's rows and the gateway's as two feeds.
	// The window composes them here, because which machines it shows and how
	// it labels their rows is its own business.
	feedMu           sync.Mutex
	composeMu        sync.Mutex
	feedRows         map[string]map[string]daemonapi.FleetRow
	feedStatus       map[string]string
	feedErr          map[string]string
	pendingInventory bool

	closeOnce sync.Once
}

type routeKind int

const (
	routeManaged routeKind = iota
	routeLocal
	routeRemote
)

// route is where a session key points: the managed session, the collected ref,
// or the remote machine and ref.
type route struct {
	kind    routeKind
	engine  string
	native  string
	managed string
	machine string
	cwd     string
}

// Open connects to this machine's daemon. The daemon collects when no other
// one is running, so the first list is already current.
func Open(ctx context.Context) (*Sessions, error) {
	cfg, err := config.Load("")
	if err != nil {
		return nil, fmt.Errorf("读取 oneagent 配置: %w", err)
	}
	client, err := daemonclient.ConnectConversations(ctx, daemonclient.Options{Config: cfg}, "")
	if err != nil {
		return nil, err
	}
	if err := importPrefs(ctx, client); err != nil {
		client.Close()
		return nil, fmt.Errorf("迁移桌面配置: %w", err)
	}
	prefs, err := loadPrefs(ctx, client)
	if err != nil {
		client.Close()
		return nil, fmt.Errorf("读取桌面状态: %w", err)
	}
	return &Sessions{
		cfg: cfg, conversations: client, state: client,
		routes: map[string]route{}, prefs: prefs,
		status:     "本机 · " + cfg.Machine,
		feedRows:   map[string]map[string]daemonapi.FleetRow{},
		feedStatus: map[string]string{},
		feedErr:    map[string]string{},
	}, nil
}

// Close releases the daemon connection.
func (s *Sessions) Close() {
	s.closeOnce.Do(func() {
		s.conversations.Close()
	})
}

// Status names where the rows come from. The daemon says which sources it
// could reach; before the first list it names this machine only.
func (s *Sessions) Status() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.status == "" {
		return "本机 · " + s.cfg.Machine
	}
	return s.status
}

// List asks the daemon for managed and collected sessions on this machine
// plus the other machines' sessions its gateway reports.
func (s *Sessions) List(ctx context.Context) ([]model.Session, error) {
	list, err := s.conversations.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("列出 session: %w", err)
	}
	out := make([]model.Session, 0, len(list.Rows))
	routes := make(map[string]route, len(list.Rows))
	s.mergeSharedState(list.Rows)
	for _, item := range list.Rows {
		view, r := mapRow(item.Session, s.cfg.Machine)
		view.Key = item.Key
		view.ReviewStatus = item.ReviewStatus
		view.ReviewRevision = item.ReviewRevision
		view.WorkspaceGroup, view.WorkspaceGroupID = item.WorkspaceGroup, item.WorkspaceGroupID
		if !view.Remote {
			s.migratePrefs(view.Key, "c:"+item.Engine+":"+item.NativeID, "m:"+item.ManagedID, "m:"+view.Key)
		} else if item.ManagedID != "" {
			s.migratePrefs(view.Key, PendingRemoteSpeedKey(view.Machine, item.ManagedID))
		}
		s.applyPrefs(&view)
		out = append(out, view)
		routes[view.Key] = r
	}

	s.mu.Lock()
	s.routes, s.status = routes, list.Status
	s.mu.Unlock()

	// The first list starts everything read. After that, a row is unread when
	// its latest update is newer than what the window last saw.
	s.initializeRead(out)

	// Older daemons can still report file time for historical rows.
	s.correctUnread(ctx, out, routes)
	return out, nil
}

// correctUnread clears an unread mark that came from a file's modification
// time rather than a message.
func (s *Sessions) correctUnread(ctx context.Context, rows []model.Session, routes map[string]route) {
	indexes := make(map[daemonapi.FleetEventKey][]int)
	for i := range rows {
		if !rows[i].Unread {
			continue
		}
		r, ok := routes[rows[i].Key]
		if !ok || r.engine == "" || r.native == "" || r.kind == routeRemote {
			continue
		}
		key := daemonapi.FleetEventKey{Engine: r.engine, NativeID: r.native}
		indexes[key] = append(indexes[key], i)
	}
	if len(indexes) == 0 {
		return
	}
	keys := make([]daemonapi.FleetEventKey, 0, len(indexes))
	for key := range indexes {
		keys = append(keys, key)
	}
	last, err := s.conversations.LastEvents(ctx, keys)
	if err != nil {
		return
	}
	s.prefsMu.RLock()
	defer s.prefsMu.RUnlock()
	for _, item := range last {
		key := daemonapi.FleetEventKey{Engine: item.Engine, NativeID: item.NativeID}
		for _, i := range indexes[key] {
			if !item.At.Before(rows[i].Updated) {
				continue
			}
			rows[i].Updated = item.At
			readAt := s.prefs.ReadAt[rows[i].Key]
			rows[i].Unread = item.At.After(readAt.Add(readSlack))
		}
	}
}

// Events returns one conversation's complete history.
func (s *Sessions) Events(ctx context.Context, key string) ([]engine.Event, error) {
	r, ok := s.route(key)
	// A notification can open a key before the desktop has the matching
	// sidebar row. The daemon can already have the route in its fleet.
	if !ok || r.kind == routeRemote {
		t, err := s.conversations.ReadSession(ctx, key)
		return t.Events, err
	}
	t, err := s.conversations.Read(ctx, daemonapi.ConversationRead{ID: key, Raw: true})
	return t.Events, err
}

// Follow streams one conversation through the daemon, local or remote. The
// daemon pushes it from this machine's store or from the gateway, so the
// window holds one subscription instead of reading pages on a timer. reset
// says the daemon replaced the transcript rather than appending to it.
func (s *Sessions) Follow(ctx context.Context, key string, update func(reset bool, events []engine.Event)) error {
	var events []engine.Event
	return s.conversations.Follow(ctx, daemonapi.ConversationFollow{
		ConversationRead: daemonapi.ConversationRead{ID: key, Raw: true},
		UntilIdle:        true,
	}, func(page daemonapi.ConversationUpdate) error {
		if page.Reset {
			events = nil
		}
		if len(page.Events) == 0 && !page.Reset {
			return nil
		}
		events = append(events, page.Events...)
		if slices.ContainsFunc(events, func(e engine.Event) bool { return e.Position > 0 }) {
			engine.SortTranscript(events)
		} else {
			slices.SortStableFunc(events, func(a, b engine.Event) int { return a.Time.Compare(b.Time) })
		}
		update(page.Reset, slices.Clone(events))
		return nil
	})
}

// Send continues a session. The daemon decides whether that means sending to
// a managed process, adopting a collected conversation, or dispatching to
// another machine.
func (s *Sessions) Send(ctx context.Context, req SendRequest) (SendResult, error) {
	result, err := s.conversations.Send(ctx, daemonapi.FleetSend{
		PromptSuggestions: req.PromptSuggestions,

		Key: req.Key, Text: req.Text, Images: req.Images,
		Model: req.Model, Effort: req.Effort, ServiceTier: req.ServiceTier, Queue: req.Queue, RequestID: req.RequestID,
	})
	if err != nil {
		result, err = s.checkSendReceipt(ctx, req.Key, req.RequestID, err)
	}
	if err != nil {
		return SendResult{}, err
	}
	s.noteResult(result)
	return sendResult(result), nil
}

// VerifySend looks up an existing request without submitting a second message.
func (s *Sessions) VerifySend(ctx context.Context, key, id string) (SendResult, error) {
	result, err := s.checkSendReceipt(ctx, key, id, store.ErrSendUnknown)
	if err != nil {
		return SendResult{}, err
	}
	s.noteResult(result)
	return sendResult(result), nil
}

// A lost response can race the commit of a local or remote receipt.
// Check the original request under a short independent deadline. Never resend.
func (s *Sessions) checkSendReceipt(ctx context.Context, key, id string, sendErr error) (daemonapi.FleetSendResult, error) {
	var result daemonapi.FleetSendResult
	receipts, ok := s.conversations.(interface {
		SendReceipt(context.Context, daemonapi.FleetSendReceipt) (store.SendReceipt, error)
	})
	var network *url.Error
	uncertain := errors.As(sendErr, &network) || daemonclient.Interrupted(sendErr) ||
		errors.Is(sendErr, context.DeadlineExceeded) || errors.Is(sendErr, store.ErrSendUnknown)
	if !ok || id == "" || !uncertain || errors.Is(sendErr, context.Canceled) {
		return result, sendErr
	}
	lookup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	req := daemonapi.FleetSendReceipt{Key: key, RequestID: id}
	for attempt := 0; ; attempt++ {
		receipt, err := receipts.SendReceipt(lookup, req)
		if err == nil {
			switch receipt.State {
			case store.SendAccepted:
				if json.Unmarshal(receipt.Result, &result) != nil || result.Key == "" || (key != "" && result.Key != key) ||
					(key == "" && (result.Kind != "managed" || result.Mode != "started")) {
					return daemonapi.FleetSendResult{}, store.ErrSendUnknown
				}
				return result, nil
			case store.SendRejected:
				return result, errors.New(receipt.Failure)
			}
		}
		if attempt == 4 || err != nil && !daemonclient.Interrupted(err) && !errors.As(err, &network) {
			return result, fmt.Errorf("%w: %v", store.ErrSendUnknown, errors.Join(sendErr, err))
		}
		select {
		case <-lookup.Done():
			return result, store.ErrSendUnknown
		case <-time.After(testwait.Period((100 * time.Millisecond) << attempt)):
		}
	}
}

// noteResult keeps this window's route map in step when a collected session
// was adopted by a managed one, so a later rename or archive reaches the same
// place as the daemon's route.
func (s *Sessions) noteResult(result daemonapi.FleetSendResult) {
	if result.Key == "" || result.Kind == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.routes[result.Key]
	if !ok {
		return
	}
	switch result.Kind {
	case "managed":
		r.kind = routeManaged
		if result.ManagedID != "" {
			r.managed = result.ManagedID
		}
	case "remote":
		r.kind = routeRemote
	}
	s.routes[result.Key] = r
}

func sendResult(result daemonapi.FleetSendResult) SendResult {
	return SendResult{Key: result.Key, Mode: result.Mode, TurnID: result.TurnID, ManagedID: result.ManagedID}
}

func (s *Sessions) PromptSuggestion(ctx context.Context, key, turnID string) (string, error) {
	if client, ok := s.conversations.(interface {
		PromptSuggestion(context.Context, string, string) (string, error)
	}); ok {
		return client.PromptSuggestion(ctx, key, turnID)
	}
	return "", nil
}

func (s *Sessions) Schedules(ctx context.Context, p store.ScheduleRequest) (store.ScheduleReply, error) {
	if client, ok := s.conversations.(interface {
		Schedules(context.Context, store.ScheduleRequest) (store.ScheduleReply, error)
	}); ok {
		return client.Schedules(ctx, p)
	}
	return store.ScheduleReply{}, errors.New("请更新本机 daemon")
}

func (s *Sessions) QueueSnapshot(ctx context.Context, key string) (store.QueueSnapshot, error) {
	if client, ok := s.conversations.(interface {
		QueueSnapshot(context.Context, string) (store.QueueSnapshot, error)
	}); ok {
		return client.QueueSnapshot(ctx, key)
	}
	items, err := s.Queued(ctx, key)
	return store.QueueSnapshot{Items: items}, err
}

func (s *Sessions) Queued(ctx context.Context, key string) ([]store.QueuedMessage, error) {
	return s.conversations.Queued(ctx, key)
}

// Steer moves a queued message into the turn that is running now.
func (s *Sessions) Steer(ctx context.Context, key, turnID string) (SendResult, error) {
	result, err := s.conversations.Steer(ctx, key, turnID)
	return sendResult(result), err
}

// RemoveQueued takes a message still waiting behind the running turn out of
// the queue.
func (s *Sessions) RemoveQueued(ctx context.Context, key, turnID string) error {
	return s.conversations.RemoveQueued(ctx, key, turnID)
}

// CancelTurn ends the turn that is running now.
func (s *Sessions) CancelTurn(ctx context.Context, key, turnID string) error {
	return s.conversations.CancelTurn(ctx, key, turnID)
}

// Fork starts a new managed session that branches from this one's native
// conversation, keeping it up to the native message at when one is named.
func (s *Sessions) Fork(ctx context.Context, key string, at engine.ForkTarget, prompt string) (SendResult, error) {
	result, err := s.conversations.ForkTarget(ctx, daemonapi.ForkRequest{Key: key, Target: at, Prompt: prompt})
	if err != nil {
		return SendResult{}, err
	}
	s.noteResult(result)
	return sendResult(result), nil
}

// Compact summarizes a conversation's context through its CLI. A session whose
// agent cannot compact the context reports that from the daemon.
func (s *Sessions) Compact(ctx context.Context, key, prompt string) (SendResult, error) {
	result, err := s.conversations.Compact(ctx, key, prompt)
	if err != nil {
		return SendResult{}, err
	}
	s.noteResult(result)
	return sendResult(result), nil
}

// Quota asks an agent's CLI for the account's subscription usage. machine is
// the machine the agent runs on, empty for this one; a CLI without a usage
// reporter comes back Supported false rather than as an error.
func (s *Sessions) Quota(ctx context.Context, engineID, machine string) (AgentQuota, error) {
	out, err := s.conversations.Quota(ctx, engineID, machine)
	if err != nil {
		return AgentQuota{}, err
	}
	return AgentQuota{
		Engine: out.Engine, Supported: out.Supported, Plan: out.Plan,
		Windows: out.Windows, Error: out.Error,
	}, nil
}

// CachedEngines returns the catalog the last probe found.
func (s *Sessions) CachedEngines() []EngineInfo {
	s.prefsMu.RLock()
	defer s.prefsMu.RUnlock()
	return append([]EngineInfo(nil), s.prefs.Engines...)
}

// Engines lists the agent CLIs installed on this machine.
func (s *Sessions) Engines(ctx context.Context) ([]EngineInfo, error) {
	return s.EnginesFor(ctx, "")
}

// EnginesFor lists the CLIs a machine reported. This machine's daemon probes
// its own binaries; another machine's catalog comes from its upload.
func (s *Sessions) EnginesFor(ctx context.Context, machine string) ([]EngineInfo, error) {
	list, err := s.conversations.EnginesFor(ctx, machine)
	if err != nil {
		return nil, err
	}
	out := make([]EngineInfo, 0, len(list))
	for _, e := range list {
		out = append(out, engineInfo(e))
	}
	if machine == "" || machine == s.cfg.Machine {
		s.prefsMu.Lock()
		s.prefs.Engines = out
		_ = s.saveOne("engines", "", out)
		s.prefsMu.Unlock()
	}
	return out, nil
}

// Agents lists every CLI a machine knows, installed or not, for the settings
// view.
func (s *Sessions) Agents(ctx context.Context, machine string) ([]EngineInfo, error) {
	list, err := s.conversations.Agents(ctx, machine)
	if err != nil {
		return nil, err
	}
	out := make([]EngineInfo, 0, len(list))
	for _, e := range list {
		out = append(out, engineInfo(e))
	}
	return out, nil
}

// SyncAgentModels refreshes the catalog of a single local agent.
func (s *Sessions) SyncAgentModels(ctx context.Context, agent string) (bool, error) {
	return s.conversations.SyncAgentModels(ctx, agent)
}

// Machines lists this machine and the others the daemon can reach.
func (s *Sessions) Machines(ctx context.Context) ([]model.Machine, error) {
	list, err := s.conversations.Machines(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]model.Machine, 0, len(list))
	for _, m := range list {
		out = append(out, model.Machine{
			Name: m.Name, Local: m.Local, Online: m.Online,
			Sessions: m.Sessions, Updated: m.Updated, LastSeen: m.LastSeen,
		})
	}
	return out, nil
}

// Usage returns token totals from every machine the daemon can reach.
func (s *Sessions) Usage(ctx context.Context, opts UsageOptions) ([]model.UsageRow, error) {
	rows, err := s.conversations.Usage(ctx, store.UsageOptions{
		From: opts.From, To: opts.To, Engine: opts.Engine,
	})
	if err != nil {
		return nil, err
	}
	out := make([]model.UsageRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, model.UsageRow{
			Time: row.Time, Machine: row.Machine, Engine: row.Engine, Model: row.Model,
			Project: row.Project, Calls: row.Calls, Input: row.Input, Output: row.Output,
			CacheRead: row.CacheRead, CacheWrite: row.CacheWrite, LongContext: row.LongContext,
		})
	}
	return out, nil
}

func engineInfo(e daemonapi.FleetEngine) EngineInfo {
	return EngineInfo{
		ID: e.ID, Name: e.Name, Installed: e.Installed, Version: e.Version, Path: e.Path,
		Models: e.Models, DefaultModel: e.DefaultModel, Efforts: e.Efforts, FastModels: e.FastModels, Skills: e.Skills,
	}
}

// NewSession starts a new managed session with its first message.
func (s *Sessions) NewSession(ctx context.Context, req NewSessionRequest) (SendResult, error) {
	result, err := s.conversations.NewSession(ctx, daemonapi.FleetNewSession{
		PromptSuggestions: req.PromptSuggestions,

		Interactive: req.Interactive,
		Engine:      req.Engine, Machine: req.Machine, Dir: req.Dir, Workspace: req.Workspace,
		CreateWorkspace: req.CreateWorkspace, Worktree: req.Worktree,
		Text: req.Text, Images: req.Images, Model: req.Model, Effort: req.Effort, ServiceTier: req.ServiceTier, RequestID: req.RequestID,
	})
	if err != nil && (req.Machine == "" || req.Machine == s.cfg.Machine) {
		result, err = s.checkSendReceipt(ctx, "", req.RequestID, err)
	}
	if err != nil {
		return SendResult{}, err
	}
	if result.Key != "" {
		kind := routeManaged
		machine := s.cfg.Machine
		if req.Machine != "" && req.Machine != s.cfg.Machine {
			kind, machine = routeRemote, req.Machine
		}
		native := result.Key
		if kind == routeRemote {
			if _, tail, ok := strings.Cut(result.Key, ":"+req.Engine+":"); ok {
				native = tail
			}
		}
		s.mu.Lock()
		if s.routes == nil {
			s.routes = map[string]route{}
		}
		s.routes[result.Key] = route{
			kind: kind, engine: req.Engine, native: native,
			managed: result.ManagedID, machine: machine, cwd: req.Dir,
		}
		s.mu.Unlock()
	}
	return sendResult(result), nil
}

// Rename writes the shared title and clears any old device-specific override.
func (s *Sessions) Rename(ctx context.Context, key, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("名称不能为空")
	}
	if err := s.conversations.Rename(ctx, key, name); err != nil {
		return err
	}
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	if _, exists := s.prefs.Titles[key]; !exists {
		return nil
	}
	if err := s.saveOne("titles", key, nil); err != nil {
		return err
	}
	delete(s.prefs.Titles, key)
	return nil
}

// SetArchived hides a session through the daemon's stores, so `oneagent ls`
// and other machines see the same answer. The window's prefs are only the
// fallback for a key the daemon does not know.
func (s *Sessions) SetArchived(ctx context.Context, key string, archived bool) error {
	if _, ok := s.route(key); ok {
		if err := s.conversations.Archive(ctx, key, archived); err != nil {
			return err
		}
		return s.forgetArchived(key)
	}
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	var value any
	if archived {
		value = true
	}
	if err := s.saveOne("archived", key, value); err != nil {
		return err
	}
	setKey(&s.prefs.Archived, key, archived)
	return nil
}

// forgetArchived drops the window's old local mark once a store owns the
// answer.
func (s *Sessions) forgetArchived(key string) error {
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	if !s.prefs.Archived[key] {
		return nil
	}
	if err := s.saveOne("archived", key, nil); err != nil {
		return err
	}
	delete(s.prefs.Archived, key)
	return nil
}

// SetPinned keeps a session above the others in its group.
func (s *Sessions) SetPinned(_ context.Context, key string, pinned bool) error {
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	// Commit both clocks together. Otherwise a legacy follow could pin a
	// session again as soon as the next fleet snapshot arrives.
	at := max(time.Now().UnixMilli(), s.prefs.Pinned[key].At+1, s.prefs.Followed[key].At+1)
	pin := store.SessionFlag{Value: pinned, At: at}
	cleared := store.SessionFlag{At: at}
	var c changes
	c.set("pinned", key, pin)
	c.set("followed", key, cleared)
	if err := s.save(c); err != nil {
		return err
	}
	if s.prefs.Pinned == nil {
		s.prefs.Pinned = map[string]store.SessionFlag{}
	}
	if s.prefs.Followed == nil {
		s.prefs.Followed = map[string]store.SessionFlag{}
	}
	s.prefs.Pinned[key] = pin
	s.prefs.Followed[key] = cleared
	return nil
}

// FirstSessionLoad reports whether the desktop has initialized its read
// marks. Capture it before the two feeds begin delivering rows.
func (s *Sessions) FirstSessionLoad() bool {
	s.prefsMu.RLock()
	defer s.prefsMu.RUnlock()
	return !s.prefs.Initialized
}

func (s *Sessions) initializeRead(rows []model.Session) {
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	if s.prefs.Initialized || len(rows) == 0 {
		return
	}
	var c changes
	c.set("initialized", "", true)
	for _, row := range rows {
		if row.Updated.After(s.prefs.ReadAt[row.Key]) {
			c.set("read_at", row.Key, row.Updated)
		}
	}
	if s.save(c) != nil {
		return
	}
	s.prefs.Initialized = true
	for i, row := range rows {
		if row.Updated.After(s.prefs.ReadAt[row.Key]) {
			s.prefs.ReadAt[row.Key] = row.Updated
		}
		rows[i].Unread = false
	}
}

// readSlack is how far past a read mark an update may still count as read.
const readSlack = 2 * time.Second

// applyPrefs puts the window's own choices on top of a store row.
func (s *Sessions) applyPrefs(view *model.Session) {
	s.prefsMu.RLock()
	defer s.prefsMu.RUnlock()
	if title := s.prefs.Titles[view.Key]; title != "" && !view.SharedTitle {
		view.Title = title
	}
	view.Pinned = s.prefs.Pinned[view.Key].Value || s.prefs.Followed[view.Key].Value
	if s.prefs.Archived[view.Key] {
		view.Archived = true
	}
	readAt, seen := s.prefs.ReadAt[view.Key]
	// A turn is judged when it ends, not while it streams.
	view.Unread = !view.Active && (!seen || view.Updated.After(readAt.Add(readSlack)))
}

// mergeSharedState adopts flags reconciled by the daemon and exchanges read
// marks with the gateway. The newest transcript timestamp always wins.
func (s *Sessions) mergeSharedState(rows []daemonapi.FleetRow) {
	s.prefsMu.Lock()
	if s.prefs.ReadAt == nil {
		s.prefs.ReadAt = map[string]time.Time{}
	}
	if s.sharedRead == nil {
		s.sharedRead = map[string]time.Time{}
	}
	var c changes
	outbound := map[string]time.Time{}
	for _, item := range rows {
		if item.Pin.At > 0 && item.Pin.At >= s.prefs.Pinned[item.Key].At {
			if s.prefs.Pinned == nil {
				s.prefs.Pinned = map[string]store.SessionFlag{}
			}
			s.prefs.Pinned[item.Key] = item.Pin
		}
		if item.Follow.At > 0 && item.Follow.At >= s.prefs.Followed[item.Key].At {
			if s.prefs.Followed == nil {
				s.prefs.Followed = map[string]store.SessionFlag{}
			}
			s.prefs.Followed[item.Key] = item.Follow
		}
		local := s.prefs.ReadAt[item.Key]
		if item.ReadAt.After(local) {
			c.set("read_at", item.Key, item.ReadAt)
			local = item.ReadAt
		}
		if local.IsZero() || !local.After(item.ReadAt) || !local.After(s.sharedRead[item.Key]) {
			continue
		}
		outbound[item.Key] = local
		s.sharedRead[item.Key] = local
	}
	if len(c.entries) > 0 && s.save(c) == nil {
		for _, item := range rows {
			if item.ReadAt.After(s.prefs.ReadAt[item.Key]) {
				s.prefs.ReadAt[item.Key] = item.ReadAt
			}
		}
	}
	s.prefsMu.Unlock()
	s.shareReadMarks(outbound)
}

// shareReadMarks sends marks through the daemon without holding a list back:
// the gateway may be slow, and the window already shows the rows as read.
func (s *Sessions) shareReadMarks(marks map[string]time.Time) {
	if len(marks) == 0 {
		return
	}
	sharer, ok := s.conversations.(readSharer)
	if !ok {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := sharer.MarkRead(ctx, marks); err != nil {
			// Allow the next feed update to retry failed marks, without
			// forgetting a newer in-flight update for the same session.
			s.prefsMu.Lock()
			defer s.prefsMu.Unlock()
			for key, at := range marks {
				if s.sharedRead[key].Equal(at) {
					delete(s.sharedRead, key)
				}
			}
		}
	}()
}

// MarkRead persists the newest read timestamp for each session key.
func (s *Sessions) MarkRead(_ context.Context, marks map[string]time.Time) error {
	s.prefsMu.Lock()
	if s.prefs.ReadAt == nil {
		s.prefs.ReadAt = map[string]time.Time{}
	}
	var c changes
	for key, at := range marks {
		if key != "" && at.After(s.prefs.ReadAt[key]) {
			c.set("read_at", key, at)
		}
	}
	if len(c.entries) == 0 {
		s.prefsMu.Unlock()
		return nil
	}
	if err := s.save(c); err != nil {
		s.prefsMu.Unlock()
		return err
	}
	for _, e := range c.entries {
		s.prefs.ReadAt[e.Key] = marks[e.Key]
	}
	shared := make(map[string]time.Time, len(marks))
	if s.sharedRead == nil {
		s.sharedRead = map[string]time.Time{}
	}
	for key := range marks {
		if at := s.prefs.ReadAt[key]; !at.IsZero() && at.After(s.sharedRead[key]) {
			shared[key] = at
			s.sharedRead[key] = at
		}
	}
	s.prefsMu.Unlock()
	s.shareReadMarks(shared)
	return nil
}

// Theme is the palette chosen in the window.
func (s *Sessions) Theme(context.Context) string {
	s.prefsMu.RLock()
	defer s.prefsMu.RUnlock()
	return s.prefs.Theme
}

// SetTheme remembers the palette.
func (s *Sessions) SetTheme(_ context.Context, name string) error {
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	if s.prefs.Theme == name {
		return nil
	}
	if err := s.saveOne("theme", "", name); err != nil {
		return err
	}
	s.prefs.Theme = name
	return nil
}

// BubbleStyle is the user bubble's style; empty means the default tint.
func (s *Sessions) BubbleStyle() string {
	s.prefsMu.RLock()
	defer s.prefsMu.RUnlock()
	return s.prefs.Bubble
}

// SetBubbleStyle remembers the user bubble's style.
func (s *Sessions) SetBubbleStyle(name string) error {
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	if s.prefs.Bubble == name {
		return nil
	}
	if err := s.saveOne("bubble", "", name); err != nil {
		return err
	}
	s.prefs.Bubble = name
	return nil
}

// AgentIsland is opt-in because the panel is visible outside the main window.
func (s *Sessions) AgentIsland() bool {
	s.prefsMu.RLock()
	defer s.prefsMu.RUnlock()
	return s.prefs.AgentIsland
}

func (s *Sessions) SetAgentIsland(enabled bool) error {
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	if err := s.saveOne("agent_island", "", enabled); err != nil {
		return err
	}
	s.prefs.AgentIsland = enabled
	return nil
}

// HeaderAutoHide says whether the session header's toolbar waits for the
// pointer.
func (s *Sessions) HeaderAutoHide() bool {
	s.prefsMu.RLock()
	defer s.prefsMu.RUnlock()
	return s.prefs.HeaderAutoHide
}

// SetHeaderAutoHide remembers the toolbar's hiding choice.
func (s *Sessions) SetHeaderAutoHide(hide bool) error {
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	if s.prefs.HeaderAutoHide == hide {
		return nil
	}
	if err := s.saveOne("header_autohide", "", hide); err != nil {
		return err
	}
	s.prefs.HeaderAutoHide = hide
	return nil
}

// Workspaces lists the names registered on this machine.
func (s *Sessions) Workspaces(ctx context.Context) ([]Workspace, error) {
	list, err := s.conversations.Workspaces(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Workspace, 0, len(list))
	for _, w := range list {
		out = append(out, Workspace{
			ID: w.ID, Name: w.Name, Path: w.Path, Paths: w.Paths, GroupID: w.GroupID,
			SourceProject: w.SourceProject, Pinned: w.Pinned, Position: w.Position,
		})
	}
	return out, nil
}

type workspaceOrganizerClient interface {
	SetWorkspacePinned(ctx context.Context, name string, pinned bool) error
	MoveWorkspace(ctx context.Context, name string, delta int) error
	ConvertProjectToWorkspace(ctx context.Context, engineName, projectID, name, fallbackPath string) (daemonapi.FleetWorkspace, error)
	SetSessionWorkspaceOverride(ctx context.Context, key, workspaceID string) error
}

func (s *Sessions) SetWorkspacePinned(ctx context.Context, name string, pinned bool) error {
	c, ok := s.conversations.(workspaceOrganizerClient)
	if !ok {
		return errors.New("当前连接不支持工作空间置顶")
	}
	return c.SetWorkspacePinned(ctx, name, pinned)
}

func (s *Sessions) MoveWorkspace(ctx context.Context, name string, delta int) error {
	c, ok := s.conversations.(workspaceOrganizerClient)
	if !ok {
		return errors.New("当前连接不支持工作空间排序")
	}
	return c.MoveWorkspace(ctx, name, delta)
}

func (s *Sessions) ConvertProjectToWorkspace(ctx context.Context, engineName, projectID, name, fallbackPath string) (Workspace, error) {
	c, ok := s.conversations.(workspaceOrganizerClient)
	if !ok {
		return Workspace{}, errors.New("当前连接不支持转换原生项目")
	}
	w, err := c.ConvertProjectToWorkspace(ctx, engineName, projectID, name, fallbackPath)
	if err != nil {
		return Workspace{}, err
	}
	return Workspace{
		ID: w.ID, Name: w.Name, Path: w.Path, Paths: w.Paths, GroupID: w.GroupID,
		SourceProject: w.SourceProject, Pinned: w.Pinned, Position: w.Position,
	}, nil
}

func (s *Sessions) SetSessionWorkspaceOverride(ctx context.Context, key, workspaceID string) error {
	c, ok := s.conversations.(workspaceOrganizerClient)
	if !ok {
		return errors.New("当前连接不支持手动归属会话")
	}
	return c.SetSessionWorkspaceOverride(ctx, key, workspaceID)
}

// WorkspaceGroups reads the server's workspaces and their machine members.
func (s *Sessions) WorkspaceGroups(ctx context.Context) ([]WorkspaceGroup, error) {
	return s.conversations.WorkspaceGroups(ctx)
}

func (s *Sessions) SetWorkspaceMapping(ctx context.Context, req store.WorkspaceMapping) error {
	return s.conversations.SetWorkspaceMapping(ctx, req)
}

// MergeWorkspaces puts server workspaces with the same git address together.
func (s *Sessions) MergeWorkspaces(ctx context.Context, ids []string, name string) (WorkspaceGroup, error) {
	return s.conversations.MergeWorkspaces(ctx, ids, name)
}

// RemoteSettings reads the daemon's gateway configuration. The token is only
// reported as set or not.
func (s *Sessions) RemoteSettings(ctx context.Context) (RemoteSettings, error) {
	return s.conversations.RemoteSettings(ctx)
}

// SetRemoteSettings saves the gateway server and turns remote mode on or off.
// An empty Token keeps the stored one.
func (s *Sessions) SetRemoteSettings(ctx context.Context, p RemoteSettingsChange) (RemoteSettings, error) {
	return s.conversations.SetRemoteSettings(ctx, p)
}

// CreateWorkspace registers path under name.
func (s *Sessions) CreateWorkspace(ctx context.Context, name, path string) error {
	return s.conversations.CreateWorkspace(ctx, name, path)
}

func (s *Sessions) SaveWorkspaceDirectories(ctx context.Context, req daemonapi.FleetWorkspaceDirectories) error {
	return s.conversations.SaveWorkspaceDirectories(ctx, req)
}

// RenameWorkspace changes a registered workspace's name.
func (s *Sessions) RenameWorkspace(ctx context.Context, oldName, newName string) error {
	return s.conversations.RenameWorkspace(ctx, oldName, newName)
}

// RemoveWorkspace unregisters a workspace; its sessions stay.
func (s *Sessions) RemoveWorkspace(ctx context.Context, name string) error {
	return s.conversations.RemoveWorkspace(ctx, name)
}

// Refresh leaves collection to the daemon.
func (s *Sessions) Refresh(context.Context) {}

func (s *Sessions) route(key string) (route, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.routes[key]
	return r, ok
}

// mapRow turns a stored session into the sidebar row and the route that reads
// it. A local row keeps the same conversation ID when it is adopted.
func mapRow(row store.Session, localMachine string) (model.Session, route) {
	local := row.Machine == "" || row.Machine == localMachine
	view := model.Session{
		ManagedID:         row.ManagedID,
		NativeID:          row.NativeID,
		ParentThreadID:    row.ParentThreadID,
		AgentPath:         row.AgentPath,
		ProjectID:         row.ProjectID,
		ProjectName:       row.ProjectName,
		ProjectPath:       row.ProjectPath,
		IsWorktree:        row.IsWorktree,
		WorkspaceOverride: row.WorkspaceOverride,
		Address:           row.Address,
		Engine:            row.Engine,
		CWD:               row.CWD,
		Workspace:         row.Workspace,
		WorkspaceID:       row.WorkspaceID,
		Machine:           firstNonEmpty(row.Machine, localMachine),
		Status:            row.Status,
		IncompleteReason:  row.IncompleteReason,
		Model:             row.Model,
		Effort:            row.Effort,
		Updated:           row.Updated,
		Active:            row.IsActive(),
		Archived:          row.Archived,
		Remote:            !local,
	}
	if parent := row.Labels[session.BTWParentLabel]; parent != "" {
		view.BTW, view.ParentThreadID = true, parent
	}
	if row.Started != nil {
		view.Started = *row.Started
	}
	view.SharedTitle = row.CustomTitle != ""
	view.Title = strings.TrimSpace(row.Title)
	if view.Title == "" {
		if row.IsWorktree {
			view.Title = "未命名会话"
		} else if dir := filepath.Base(row.CWD); dir != "." && dir != string(filepath.Separator) {
			view.Title = dir
		} else if row.NativeID != "" {
			id := []rune(row.NativeID)
			view.Title = row.Engine + " · " + string(id[:min(8, len(id))])
		} else {
			view.Title = "未命名 session"
		}
	}

	r := route{engine: row.Engine, native: row.NativeID, managed: row.ManagedID, cwd: row.CWD}
	switch {
	case local && row.ManagedID != "":
		r.kind, r.machine = routeManaged, localMachine
		view.Key = firstNonEmpty(row.ConversationID, row.ManagedID)
	case local:
		r.kind, r.machine = routeLocal, localMachine
		view.Key = firstNonEmpty(row.ConversationID, row.Engine+":"+row.NativeID)
	case row.NativeID != "":
		r.kind, r.machine = routeRemote, row.Machine
		view.Key = "r:" + row.Machine + ":" + row.Engine + ":" + row.NativeID
	default:
		// A remote managed session without a native id has no collected
		// transcript to read, but the row should still be visible.
		r.kind, r.machine = routeRemote, row.Machine
		view.Key = "r:" + row.Machine + ":" + row.Engine + ":" + row.ManagedID
	}
	return view, r
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func (s *Sessions) Review(ctx context.Context, p daemonapi.ReviewAction) (daemonapi.ReviewResult, error) {
	c, ok := s.conversations.(interface {
		Review(context.Context, daemonapi.ReviewAction) (daemonapi.ReviewResult, error)
	})
	if !ok {
		return daemonapi.ReviewResult{}, errors.New("daemon does not support workspace handoff")
	}
	return c.Review(ctx, p)
}

func (s *Sessions) WorkspaceRules(ctx context.Context, p daemonapi.WorkspaceRulesAction) (handoff.WorkspaceRulesVersion, error) {
	c, ok := s.conversations.(interface {
		WorkspaceRules(context.Context, daemonapi.WorkspaceRulesAction) (handoff.WorkspaceRulesVersion, error)
	})
	if !ok {
		return handoff.WorkspaceRulesVersion{}, errors.New("本机服务不支持工作区规则")
	}
	return c.WorkspaceRules(ctx, p)
}

func (s *Sessions) AsideTurn(ctx context.Context, row model.Session, branch, prompt string, update func(engine.Event)) (string, string, error) {
	if row.Remote {
		return "", "", errors.New("远端会话暂不支持临时提问")
	}
	client, ok := s.conversations.(interface {
		AsideTurn(context.Context, daemonapi.BTWTurnRequest, func(engine.Event)) (daemonapi.BTWTurnResult, error)
	})
	if !ok {
		return "", "", errors.New("本机服务不支持分叉提问")
	}
	result, err := client.AsideTurn(ctx, daemonapi.BTWTurnRequest{BTWRequest: daemonapi.BTWRequest{Key: row.Key, Question: prompt}, BranchID: branch}, update)
	if !errors.Is(err, daemonclient.ErrAsideUnavailable) {
		return result.BranchID, result.Answer, err
	}
	// Only a missing route guarantees that a legacy daemon started no work.
	m, err := session.NewManager(session.Options{Config: s.cfg})
	if err != nil {
		return "", "", err
	}
	return m.AsideTurn(ctx, session.Aside{Engine: row.Engine, CWD: row.CWD, ManagedID: row.ManagedID, NativeID: row.NativeID, Model: row.Model, Effort: row.Effort, Question: prompt}, branch, nil, update)
}
