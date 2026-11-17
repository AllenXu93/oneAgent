//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/clis"
	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/fleet"
	"github.com/AllenXu93/oneAgent/gatewayclient"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
	"github.com/AllenXu93/oneAgent/workspace"
)

// remoteQueryTimeout bounds one query against the gateway, so a network that
// silently drops packets cannot hold a window open forever.
const remoteQueryTimeout = 10 * time.Second

// remoteRefreshEvery keeps repeated list calls from hammering a gateway that
// is slow or down; a cached list is fine for this long.
const remoteRefreshEvery = 15 * time.Second

// activityLookback bounds the last-event lookup for the list. A session file
// whose modification time is older than this cannot have a newer event,
// because writing an event also writes the file.
const activityLookback = 32 * 24 * time.Hour

// Fleet is the session API a local client (the desktop window, and later the
// CLI) sees. It answers from this machine's stores and reaches other machines
// through the gateway, so clients never open SQLite or Postgres themselves.
type Fleet struct {
	cfg           config.Config
	manager       *session.Manager
	db            *local.Store
	conversations *Conversations
	remote        fleetBackend
	remoteErr     error

	mu     sync.RWMutex
	routes map[string]fleetRoute
	rows   map[string]store.Session

	// The gateway can be slow or unreachable, and a local list must not wait
	// for it. Remote rows are cached from the last successful fetch and
	// refreshed in the background.
	remoteMu      sync.RWMutex
	remoteRows    []store.Session
	remoteListErr error
	remoteSynced  bool
	remoteSyncing bool
	remoteAt      time.Time
}

// fleetBackend is the gateway client this daemon uses for other machines.
type fleetBackend interface {
	List(ctx context.Context, q store.SessionQuery) ([]store.Session, int, error)
	Read(ctx context.Context, p fleet.ReadParams) (store.Transcript, error)
	Machine(ctx context.Context, machine string) (store.MachineInfo, error)
	Dispatch(ctx context.Context, machine string, command store.Command) (string, error)
}

type fleetRouteKind int

const (
	fleetManaged fleetRouteKind = iota
	fleetLocal
	fleetRemote
)

type fleetRoute struct {
	kind    fleetRouteKind
	engine  string
	native  string
	managed string
	machine string
	cwd     string
}

// FleetRow is one sidebar row and the key a client uses to read or control it.
type FleetRow struct {
	Key string `json:"key"`
	store.Session
}

// FleetList is one complete list. Status is the sidebar's source line and
// RemoteError explains why other machines are missing, if they are.
type FleetList struct {
	Rows        []FleetRow `json:"rows"`
	Status      string     `json:"status"`
	RemoteError string     `json:"remote_error,omitempty"`
}

// FleetEngine is one installed agent CLI and what it can start with.
type FleetEngine struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Models       []string `json:"models,omitempty"`
	DefaultModel string   `json:"default_model,omitempty"`
	Efforts      []string `json:"efforts,omitempty"`
}

// FleetNewSession is the first message of a new conversation. Machine empty
// or equal to this machine's name starts it locally.
type FleetNewSession struct {
	Engine    string `json:"engine"`
	Machine   string `json:"machine,omitempty"`
	Dir       string `json:"dir,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	Text      string `json:"text"`
	Model     string `json:"model,omitempty"`
	Effort    string `json:"effort,omitempty"`
}

// FleetSend is one message to an existing conversation.
type FleetSend struct {
	Key    string   `json:"key"`
	Text   string   `json:"text"`
	Images []string `json:"images,omitempty"`
	Model  string   `json:"model,omitempty"`
	Effort string   `json:"effort,omitempty"`
	Queue  bool     `json:"queue,omitempty"`
}

// FleetSendResult names the key that now carries the turn and how it was
// accepted. Kind tells a client whether the key is managed, collected or
// remote, so its own per-key preferences follow an adoption.
type FleetSendResult struct {
	Key       string `json:"key"`
	Mode      string `json:"mode,omitempty"`
	TurnID    string `json:"turn_id,omitempty"`
	ManagedID string `json:"managed_id,omitempty"`
	Kind      string `json:"kind,omitempty"`
}

// FleetEventKey names one collected conversation for the last-event lookup.
type FleetEventKey struct {
	Engine   string `json:"engine"`
	NativeID string `json:"native_id"`
}

// FleetEventTime is one answer from that lookup.
type FleetEventTime struct {
	Engine   string    `json:"engine"`
	NativeID string    `json:"native_id"`
	At       time.Time `json:"at"`
}

// FleetAttach is what a window needs to open a terminal on a local session.
type FleetAttach struct {
	Engine   string `json:"engine"`
	NativeID string `json:"native_id"`
	Binary   string `json:"binary,omitempty"`
	CWD      string `json:"cwd"`
}

// FleetWorkspace is one named directory registered on this machine.
type FleetWorkspace struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

func newFleet(cfg config.Config, manager *session.Manager, db *local.Store, conversations *Conversations) *Fleet {
	f := &Fleet{
		cfg: cfg, manager: manager, db: db, conversations: conversations,
		routes: map[string]fleetRoute{}, rows: map[string]store.Session{},
	}
	if cfg.Remote.URL != "" {
		client, err := gatewayclient.Open(gatewayclient.Options{
			URL: cfg.Remote.URL, Token: cfg.Remote.Token, CA: cfg.Remote.CA,
		})
		if err != nil {
			f.remoteErr = err
		} else {
			f.remote = client
		}
	}
	return f
}

// List returns this machine's managed and collected sessions plus the other
// machines' rows the gateway reports. It also records the route for every key,
// so a later read or control request can find the session without another
// lookup.
func (f *Fleet) List(ctx context.Context) (FleetList, error) {
	opts := session.ListOptions{SkipWorkspaceResolution: true}
	rows, _, err := f.manager.ListMerged(ctx, f.db, opts)
	if err != nil {
		return FleetList{}, fmt.Errorf("列出本机 session: %w", err)
	}
	// Archived sessions are still listed: a window has its own archived panel
	// and hides them from its tree itself.
	opts.Archived = true
	archived, _, err := f.manager.ListMerged(ctx, f.db, opts)
	if err != nil {
		return FleetList{}, fmt.Errorf("列出已归档 session: %w", err)
	}
	rows = append(rows, archived...)
	f.nameWorkspaces(rows)
	f.correctActivity(ctx, rows)
	f.followNativeAfterFailure(ctx, rows)

	out := make([]FleetRow, 0, len(rows))
	routes := make(map[string]fleetRoute, len(rows))
	stored := make(map[string]store.Session, len(rows))
	add := func(row store.Session) {
		key, route := fleetKey(row, f.cfg.Machine)
		out = append(out, FleetRow{Key: key, Session: row})
		routes[key] = route
		stored[key] = row
	}
	for _, row := range rows {
		add(row)
	}

	var remoteErr error
	if f.remote != nil {
		remote, cachedErr := f.cachedRemote()
		remoteErr = cachedErr
		f.startRemoteRefresh()
		for _, row := range remote {
			// This machine's rows are already here from its local store,
			// fresher and without waiting for an upload.
			if row.Machine == f.cfg.Machine {
				continue
			}
			add(row)
		}
	}

	f.mu.Lock()
	f.routes, f.rows = routes, stored
	f.mu.Unlock()

	errText := ""
	if remoteErr != nil {
		errText = remoteErr.Error()
	} else if f.remote == nil && f.remoteErr != nil {
		errText = f.remoteErr.Error()
	} else if f.remote == nil && f.cfg.Remote.URL != "" {
		errText = "未连接网关"
	}
	slices.SortStableFunc(out, func(a, b FleetRow) int {
		return b.Updated.Compare(a.Updated)
	})
	return FleetList{Rows: out, Status: f.status(remoteErr), RemoteError: errText}, nil
}

// cachedRemote returns what the last gateway fetch found without waiting for
// a new one.
func (f *Fleet) cachedRemote() ([]store.Session, error) {
	f.remoteMu.RLock()
	defer f.remoteMu.RUnlock()
	return slices.Clone(f.remoteRows), f.remoteListErr
}

// startRemoteRefresh fetches remote rows in the background when none is in
// flight. The first list therefore returns local rows at once and the other
// machines appear on the next poll.
func (f *Fleet) startRemoteRefresh() {
	f.remoteMu.Lock()
	if f.remoteSyncing || (!f.remoteAt.IsZero() && time.Since(f.remoteAt) < remoteRefreshEvery) {
		f.remoteMu.Unlock()
		return
	}
	f.remoteSyncing = true
	f.remoteAt = time.Now()
	f.remoteMu.Unlock()
	go f.refreshRemote()
}

func (f *Fleet) refreshRemote() {
	ctx, cancel := context.WithTimeout(context.Background(), remoteQueryTimeout)
	defer cancel()
	rows, _, err := f.remote.List(ctx, store.SessionQuery{})
	if err == nil {
		var archived []store.Session
		archived, _, err = f.remote.List(ctx, store.SessionQuery{Archived: true})
		rows = append(rows, archived...)
	}
	f.remoteMu.Lock()
	if err == nil {
		f.remoteRows = rows
		f.remoteSynced = true
	}
	f.remoteListErr = err
	f.remoteSyncing = false
	f.remoteMu.Unlock()
}

// invalidateRemoteRefresh lets the next list fetch a change just made on a
// remote machine instead of waiting out the refresh interval.
func (f *Fleet) invalidateRemoteRefresh() {
	f.remoteMu.Lock()
	f.remoteAt = time.Time{}
	f.remoteMu.Unlock()
}

// status names where the rows come from, for the window's footer.
func (f *Fleet) status(remoteErr error) string {
	status := "本机 · " + f.cfg.Machine
	if f.cfg.Remote.URL == "" && f.remote == nil && f.remoteErr == nil {
		return status
	}
	f.remoteMu.RLock()
	synced := f.remoteSynced
	f.remoteMu.RUnlock()
	if remoteErr != nil || (f.remote == nil && f.remoteErr != nil) {
		return status + " · 网关读取失败"
	}
	if f.remote == nil {
		return status + " · 未连接网关"
	}
	if !synced {
		return status + " · 网关同步中"
	}
	return status + " · 网关"
}

// Read returns a conversation's raw events. Local conversations go through the
// same unified transcript the daemon has always served; a remote one is read
// from its machine's gateway.
func (f *Fleet) Read(ctx context.Context, key string) (store.Transcript, error) {
	r, ok := f.route(key)
	if !ok {
		return store.Transcript{}, fmt.Errorf("未知 session %s", key)
	}
	if r.kind != fleetRemote {
		return f.conversations.Read(ctx, ConversationRead{ID: key, Raw: true})
	}
	if f.remote == nil {
		return store.Transcript{}, f.remoteUnavailable("读取远端 session")
	}
	rctx, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
	defer cancel()
	return f.remote.Read(rctx, fleet.ReadParams{
		Ref: store.Ref{Machine: r.machine, Engine: r.engine, NativeID: r.native}, Raw: true,
	})
}

// Follow is local-only: a remote conversation is polled by its client.
func (f *Fleet) Follow(ctx context.Context, p ConversationFollow, send func(ConversationUpdate) error) error {
	r, ok := f.route(p.ID)
	if ok && r.kind == fleetRemote {
		return errors.New("远端 session 不能订阅本地 daemon")
	}
	return f.conversations.Follow(ctx, p, send)
}

// LastEvents answers the unread check for specific collected conversations.
func (f *Fleet) LastEvents(ctx context.Context, keys []FleetEventKey) ([]FleetEventTime, error) {
	if len(keys) == 0 || f.db == nil {
		return nil, nil
	}
	localKeys := make([]local.Key, 0, len(keys))
	for _, key := range keys {
		if key.Engine == "" || key.NativeID == "" {
			continue
		}
		localKeys = append(localKeys, local.Key{Engine: key.Engine, NativeID: key.NativeID})
	}
	last, err := f.db.LastEvents(ctx, localKeys)
	if err != nil {
		return nil, err
	}
	out := make([]FleetEventTime, 0, len(last))
	for key, at := range last {
		out = append(out, FleetEventTime{Engine: key.Engine, NativeID: key.NativeID, At: at})
	}
	return out, nil
}

// EnginesFor lists a machine's agent CLIs. This machine probes its own
// binaries; another machine's catalog is the one its daemon uploaded.
func (f *Fleet) EnginesFor(ctx context.Context, machine string) ([]FleetEngine, error) {
	if machine == "" || machine == f.cfg.Machine {
		return f.localEngines(ctx)
	}
	if f.remote == nil {
		return nil, f.remoteUnavailable("读取机器 " + machine + " 的 agent")
	}
	rctx, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
	defer cancel()
	info, err := f.remote.Machine(rctx, machine)
	if err != nil {
		return nil, err
	}
	out := make([]FleetEngine, 0, len(info.CLIs))
	for _, cli := range info.CLIs {
		if !cli.Installed {
			continue
		}
		entry := FleetEngine{ID: cli.CLI, Name: cli.Name, Efforts: cli.Capabilities.Efforts}
		if catalog, ok := info.Models[cli.CLI]; ok {
			entry.DefaultModel = catalog.Default
			for _, model := range catalog.Models {
				if model.ID != "" {
					entry.Models = append(entry.Models, model.ID)
				}
			}
		}
		out = append(out, entry)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("机器 %s 没有上报可用的 agent", machine)
	}
	return out, nil
}

const enginesProbeTimeout = 25 * time.Second

func (f *Fleet) localEngines(ctx context.Context) ([]FleetEngine, error) {
	drivers := engine.All()
	type probed struct {
		info FleetEngine
		ok   bool
	}
	results := make([]probed, len(drivers))
	var wg sync.WaitGroup
	for i, driver := range drivers {
		bin, err := engine.Binary(driver, "")
		if err != nil {
			continue // not installed
		}
		id := driver.ID()
		results[i] = probed{ok: true, info: FleetEngine{
			ID: id, Name: driver.DisplayName(), Efforts: driver.Capabilities().Efforts,
		}}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, enginesProbeTimeout)
			defer cancel()
			list, err := clis.Models(cctx, clis.ModelsParams{Name: id, Bin: bin})
			if err != nil {
				return
			}
			results[i].info.DefaultModel = list.Default
			for _, model := range list.Models {
				if model.ID != "" {
					results[i].info.Models = append(results[i].info.Models, model.ID)
				}
			}
		}(i)
	}
	wg.Wait()
	out := make([]FleetEngine, 0, len(drivers))
	for _, r := range results {
		if r.ok {
			out = append(out, r.info)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("没有找到可用的 agent CLI")
	}
	return out, nil
}

// NewSession starts a new managed session with its first message.
func (f *Fleet) NewSession(ctx context.Context, req FleetNewSession) (FleetSendResult, error) {
	text := strings.TrimSpace(req.Text)
	if req.Engine == "" {
		return FleetSendResult{}, errors.New("新对话需要一个 agent")
	}
	if text == "" {
		return FleetSendResult{}, errors.New("新对话需要一条消息")
	}
	dir, ws := strings.TrimSpace(req.Dir), strings.TrimSpace(req.Workspace)
	if dir == "" && ws == "" {
		return FleetSendResult{}, errors.New("新对话需要一个目录或 workspace")
	}
	if machine := strings.TrimSpace(req.Machine); machine != "" && machine != f.cfg.Machine {
		return f.newRemoteSession(ctx, machine, req)
	}
	started, err := f.manager.Run(ctx, session.RunParams{
		Engine:    req.Engine,
		CWD:       dir,
		Workspace: ws,
		Settings: session.SessionSettings{
			Model:  strings.TrimSpace(req.Model),
			Effort: strings.TrimSpace(req.Effort),
		},
		Turn: session.TurnSpec{Prompt: text},
	})
	if err != nil {
		return FleetSendResult{}, err
	}
	return FleetSendResult{Key: started.ID, Mode: "started", ManagedID: started.ID, Kind: "managed"}, nil
}

func (f *Fleet) newRemoteSession(ctx context.Context, machine string, req FleetNewSession) (FleetSendResult, error) {
	if f.remote == nil {
		return FleetSendResult{}, f.remoteUnavailable("在机器 " + machine + " 上新建对话")
	}
	out, err := f.remote.Dispatch(ctx, machine, store.Command{
		Kind: "run", Engine: req.Engine, CWD: strings.TrimSpace(req.Dir), Workspace: strings.TrimSpace(req.Workspace),
		Prompt: strings.TrimSpace(req.Text), Model: strings.TrimSpace(req.Model), Effort: strings.TrimSpace(req.Effort),
	})
	if err != nil {
		return FleetSendResult{}, err
	}
	var started session.Session
	if err = json.Unmarshal([]byte(out), &started); err != nil {
		return FleetSendResult{}, fmt.Errorf("读取远端回执: %w", err)
	}
	key := ""
	if started.NativeID != "" {
		key = remoteKey(machine, firstNonEmpty(started.Engine, req.Engine), started.NativeID)
	}
	// Run answers once the worker starts, which may be before the CLI has
	// reported a native ID and before the row is uploaded. Wait for the row so
	// the window can select the conversation it just started.
	const waitForRow = 15 * time.Second
	deadline := time.Now().Add(waitForRow)
	for key == "" && started.ID != "" {
		rows, _, listErr := f.remote.List(ctx, store.SessionQuery{Machine: machine})
		if listErr == nil {
			for _, row := range rows {
				if row.ManagedID != started.ID {
					continue
				}
				if row.NativeID != "" {
					key = remoteKey(machine, firstNonEmpty(row.Engine, started.Engine, req.Engine), row.NativeID)
				}
				break
			}
		}
		if key != "" || ctx.Err() != nil || time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	if key != "" {
		f.mu.Lock()
		f.routes[key] = fleetRoute{
			kind: fleetRemote, engine: firstNonEmpty(started.Engine, req.Engine),
			native: started.NativeID, managed: started.ID, machine: machine,
			cwd: strings.TrimSpace(req.Dir),
		}
		f.mu.Unlock()
	}
	f.invalidateRemoteRefresh()
	return FleetSendResult{Key: key, Mode: "started", ManagedID: started.ID, Kind: "remote"}, nil
}

// Send continues a session. A collected session is resumed as a managed one
// first; a remote one goes through its daemon's command queue.
func (f *Fleet) Send(ctx context.Context, req FleetSend) (FleetSendResult, error) {
	req.Text = strings.TrimSpace(req.Text)
	if req.Text == "" && len(req.Images) == 0 {
		return FleetSendResult{}, errors.New("消息为空")
	}
	prompt := req.Text
	if prompt == "" {
		prompt = "请查看附带的图片。"
	}
	r, row, ok := f.lookup(req.Key)
	if !ok {
		return FleetSendResult{}, fmt.Errorf("未知 session %s", req.Key)
	}
	switch r.kind {
	case fleetManaged:
		sent, err := f.manager.Send(ctx, session.SendParams{
			ID:        r.managed,
			Turn:      session.TurnSpec{Prompt: prompt, Images: req.Images},
			Change:    changeOf(req.Model, req.Effort),
			QueueOnly: req.Queue,
		})
		if err == nil {
			return FleetSendResult{Key: req.Key, Mode: sent.Mode, TurnID: sent.TurnID, Kind: "managed"}, nil
		}
		// A paused session resumes its native conversation under a new managed
		// session, the same way a collected one is adopted.
		if !errors.Is(err, session.ErrStopped) || r.native == "" || r.cwd == "" {
			return FleetSendResult{}, err
		}
		started, runErr := f.manager.Run(ctx, session.RunParams{
			Engine: r.engine, CWD: r.cwd, Resume: r.native, Force: true,
			Settings: session.SessionSettings{Model: req.Model, Effort: req.Effort},
			Turn:     session.TurnSpec{Prompt: prompt, Images: req.Images},
		})
		if runErr != nil {
			return FleetSendResult{}, runErr
		}
		f.adopt(req.Key, r, row, started)
		return FleetSendResult{Key: req.Key, Mode: "started", Kind: "managed", ManagedID: started.ID}, nil

	case fleetLocal:
		if r.native == "" {
			return FleetSendResult{}, errors.New("这个 session 没有原生 ID，无法接管")
		}
		if r.cwd == "" {
			return FleetSendResult{}, errors.New("这个 session 没有工作目录，无法接管")
		}
		started, err := f.manager.Run(ctx, session.RunParams{
			Engine: r.engine, CWD: r.cwd, Resume: r.native,
			Settings: session.SessionSettings{Model: req.Model, Effort: req.Effort},
			Turn:     session.TurnSpec{Prompt: prompt, Images: req.Images},
		})
		if err != nil {
			return FleetSendResult{}, err
		}
		f.adopt(req.Key, r, row, started)
		return FleetSendResult{Key: req.Key, Mode: "started", Kind: "managed", ManagedID: started.ID}, nil

	case fleetRemote:
		if f.remote == nil {
			return FleetSendResult{}, f.remoteUnavailable("向远端 session 发送")
		}
		command := store.Command{
			Kind: "send", ID: r.managed, Engine: r.engine, NativeID: r.native,
			Text: prompt, Images: req.Images,
			Model: req.Model, Effort: req.Effort, Queue: req.Queue,
		}
		if r.managed == "" {
			if r.cwd == "" {
				return FleetSendResult{}, errors.New("这个远端 session 没有工作目录，无法接管")
			}
			command = store.Command{
				Kind: "run", Engine: r.engine, CWD: r.cwd, Resume: r.native,
				Prompt: prompt, Images: req.Images, Model: req.Model, Effort: req.Effort,
			}
		}
		out, err := f.remote.Dispatch(ctx, r.machine, command)
		if err != nil {
			return FleetSendResult{}, err
		}
		mode, turnID := "started", ""
		if command.Kind == "send" {
			var receipt session.SendResult
			if json.Unmarshal([]byte(out), &receipt) == nil {
				if receipt.Mode != "" {
					mode = receipt.Mode
				}
				turnID = receipt.TurnID
			}
		} else {
			var started session.Session
			if json.Unmarshal([]byte(out), &started) == nil && started.ID != "" {
				f.mu.Lock()
				if saved, ok := f.routes[req.Key]; ok {
					saved.managed = started.ID
					f.routes[req.Key] = saved
				}
				f.mu.Unlock()
			}
		}
		f.invalidateRemoteRefresh()
		return FleetSendResult{Key: req.Key, Mode: mode, TurnID: turnID, Kind: "remote"}, nil
	}
	return FleetSendResult{}, fmt.Errorf("未知 session %s", req.Key)
}

func (f *Fleet) adopt(key string, r fleetRoute, row store.Session, started session.Session) {
	f.mu.Lock()
	f.routes[key] = fleetRoute{
		kind: fleetManaged, engine: r.engine, native: r.native,
		managed: started.ID, machine: f.cfg.Machine, cwd: r.cwd,
	}
	row.ManagedID = started.ID
	row.Status = started.Status
	row.Updated = started.Updated
	f.rows[key] = row
	f.mu.Unlock()
}

// Steer moves a queued message into the turn that is running now.
func (f *Fleet) Steer(ctx context.Context, key, turnID string) (FleetSendResult, error) {
	r, _, ok := f.lookup(key)
	if !ok {
		return FleetSendResult{}, fmt.Errorf("未知 session %s", key)
	}
	switch r.kind {
	case fleetManaged:
		sent, err := f.manager.Steer(ctx, r.managed, turnID)
		if err != nil {
			return FleetSendResult{}, err
		}
		return FleetSendResult{Key: key, Mode: sent.Mode, TurnID: sent.TurnID, Kind: "managed"}, nil
	case fleetRemote:
		if f.remote == nil {
			return FleetSendResult{}, f.remoteUnavailable("向远端 session 发送")
		}
		out, err := f.remote.Dispatch(ctx, r.machine, store.Command{
			Kind: "steer", ID: r.managed, Engine: r.engine, NativeID: r.native, TurnID: turnID,
		})
		if err != nil {
			return FleetSendResult{}, err
		}
		var receipt session.SendResult
		if err = json.Unmarshal([]byte(out), &receipt); err != nil {
			return FleetSendResult{}, fmt.Errorf("读取远端回执: %w", err)
		}
		return FleetSendResult{Key: key, Mode: receipt.Mode, TurnID: receipt.TurnID, Kind: "remote"}, nil
	default:
		return FleetSendResult{}, errors.New("只有托管 session 支持转到当前 turn")
	}
}

// RemoveQueued takes a queued message out of the queue.
func (f *Fleet) RemoveQueued(ctx context.Context, key, turnID string) error {
	r, _, ok := f.lookup(key)
	if !ok {
		return fmt.Errorf("未知 session %s", key)
	}
	switch r.kind {
	case fleetManaged:
		return f.manager.RemoveQueued(ctx, r.managed, turnID)
	case fleetRemote:
		if f.remote == nil {
			return f.remoteUnavailable("修改远端排队消息")
		}
		if r.managed == "" {
			return errors.New("这个远端 session 没有托管进程，无法修改排队消息")
		}
		_, err := f.remote.Dispatch(ctx, r.machine, store.Command{
			Kind: "remove", ID: r.managed, Engine: r.engine, NativeID: r.native, TurnID: turnID,
		})
		return err
	default:
		return errors.New("只有托管 session 支持修改排队消息")
	}
}

// CancelTurn ends the turn that is running now.
func (f *Fleet) CancelTurn(ctx context.Context, key, turnID string) error {
	if turnID == "" {
		return errors.New("不知道当前 turn 的 ID，暂时无法停止")
	}
	r, _, ok := f.lookup(key)
	if !ok {
		return fmt.Errorf("未知 session %s", key)
	}
	switch r.kind {
	case fleetManaged:
		_, err := f.manager.Cancel(ctx, r.managed, turnID)
		return err
	case fleetRemote:
		if f.remote == nil {
			return f.remoteUnavailable("停止远端 session")
		}
		if r.managed == "" {
			return errors.New("这个远端 session 没有托管进程，无法停止")
		}
		_, err := f.remote.Dispatch(ctx, r.machine, store.Command{
			Kind: "cancel", ID: r.managed, Engine: r.engine, NativeID: r.native, TurnID: turnID,
		})
		return err
	default:
		return errors.New("这个 session 正在别的终端里运行，无法从这里停止")
	}
}

// Fork branches a session into a new managed one.
func (f *Fleet) Fork(ctx context.Context, key, prompt string) (FleetSendResult, error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return FleetSendResult{}, errors.New("分支需要一个起始消息")
	}
	r, row, ok := f.lookup(key)
	if !ok {
		return FleetSendResult{}, fmt.Errorf("未知 session %s", key)
	}
	if r.native == "" {
		return FleetSendResult{}, errors.New("这个 session 还没有原生会话，无法分支")
	}
	name := row.Title + " · 分支"
	switch r.kind {
	case fleetManaged, fleetLocal:
		started, err := f.manager.Run(ctx, session.RunParams{
			Engine: r.engine, CWD: r.cwd, Resume: r.native, Fork: true, Name: name,
			Settings: session.SessionSettings{Model: row.Model, Effort: row.Effort},
			Turn:     session.TurnSpec{Prompt: prompt},
		})
		if err != nil {
			return FleetSendResult{}, err
		}
		return FleetSendResult{Key: started.ID, Mode: "started", Kind: "managed", ManagedID: started.ID}, nil
	case fleetRemote:
		if f.remote == nil {
			return FleetSendResult{}, f.remoteUnavailable("向远端 session 分支")
		}
		if r.cwd == "" {
			return FleetSendResult{}, errors.New("这个远端 session 没有工作目录，无法分支")
		}
		if _, err := f.remote.Dispatch(ctx, r.machine, store.Command{
			Kind: "run", Engine: r.engine, CWD: r.cwd, Resume: r.native,
			Fork: true, Name: name, Prompt: prompt, Model: row.Model, Effort: row.Effort,
		}); err != nil {
			return FleetSendResult{}, err
		}
		f.invalidateRemoteRefresh()
		return FleetSendResult{Key: key, Mode: "started", Kind: "remote"}, nil
	}
	return FleetSendResult{}, fmt.Errorf("未知 session %s", key)
}

// Rename changes a managed session's name.
func (f *Fleet) Rename(ctx context.Context, key, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("名称不能为空")
	}
	r, _, ok := f.lookup(key)
	if !ok {
		return fmt.Errorf("未知 session %s", key)
	}
	if r.kind != fleetManaged {
		return errors.New("只有托管 session 的名称在这里修改")
	}
	_, err := f.manager.Set(ctx, session.SetParams{ID: r.managed, Name: name})
	return err
}

// Archive hides or shows a session through the same stores the CLI uses.
func (f *Fleet) Archive(ctx context.Context, key string, archived bool) error {
	r, ok := f.route(key)
	if !ok {
		return fmt.Errorf("未知 session %s", key)
	}
	switch r.kind {
	case fleetManaged:
		found, err := f.manager.Archive(ctx, r.managed, archived)
		if err != nil {
			return err
		}
		if f.db != nil && found.NativeID != "" {
			_ = f.db.SetArchived(ctx, local.Key{Engine: found.Engine, NativeID: found.NativeID}, archived)
		}
		return nil
	case fleetLocal:
		if f.db == nil {
			return errors.New("没有本地采集库")
		}
		return f.db.SetArchived(ctx, local.Key{Engine: r.engine, NativeID: r.native}, archived)
	case fleetRemote:
		if f.remote == nil {
			return f.remoteUnavailable("修改远端 session")
		}
		command := store.Command{Kind: "archive", Engine: r.engine, NativeID: r.native, Archived: archived}
		if r.managed != "" {
			command.ID = r.managed
		}
		rctx, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
		defer cancel()
		if _, err := f.remote.Dispatch(rctx, r.machine, command); err != nil {
			return err
		}
		f.invalidateRemoteRefresh()
		return nil
	}
	return fmt.Errorf("未知 session %s", key)
}

// AttachInfo returns what a window needs to open a terminal on a local
// session. A remote one cannot be attached from this machine.
func (f *Fleet) AttachInfo(ctx context.Context, key string) (FleetAttach, error) {
	r, _, ok := f.lookup(key)
	if !ok {
		return FleetAttach{}, fmt.Errorf("未知 session %s", key)
	}
	if r.kind == fleetRemote {
		return FleetAttach{}, errors.New("attach 需要在拥有这个 session 的机器上运行")
	}
	var nativeID, binary, cwd string
	switch r.kind {
	case fleetManaged:
		managed, err := f.manager.Get(ctx, r.managed)
		if err != nil {
			return FleetAttach{}, err
		}
		if managed.NativeID == "" {
			return FleetAttach{}, errors.New("这个 session 还没有原生会话，暂时无法 attach")
		}
		nativeID, binary, cwd = managed.NativeID, managed.Binary, managed.CWD
	case fleetLocal:
		nativeID, binary, cwd = r.native, "", r.cwd
	default:
		return FleetAttach{}, errors.New("这个 session 无法 attach")
	}
	if err := f.manager.NativeInUse(r.engine, nativeID); err != nil {
		return FleetAttach{}, err
	}
	return FleetAttach{Engine: r.engine, NativeID: nativeID, Binary: binary, CWD: cwd}, nil
}

// Workspaces lists the named directories registered on this machine.
func (f *Fleet) Workspaces(context.Context) ([]FleetWorkspace, error) {
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		return nil, err
	}
	list := registry.List()
	out := make([]FleetWorkspace, 0, len(list))
	for _, w := range list {
		out = append(out, FleetWorkspace{Name: w.Name, Path: w.Path})
	}
	return out, nil
}

func (f *Fleet) CreateWorkspace(_ context.Context, name, path string) error {
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		return err
	}
	_, err = registry.Create(name, path)
	return err
}

func (f *Fleet) RenameWorkspace(_ context.Context, oldName, newName string) error {
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		return err
	}
	return registry.Rename(oldName, newName)
}

func (f *Fleet) RemoveWorkspace(_ context.Context, name string) error {
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		return err
	}
	return registry.Remove(name)
}

func (f *Fleet) route(key string) (fleetRoute, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	r, ok := f.routes[key]
	return r, ok
}

func (f *Fleet) lookup(key string) (fleetRoute, store.Session, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	r, ok := f.routes[key]
	row, okRow := f.rows[key]
	return r, row, ok && okRow
}

func (f *Fleet) remoteUnavailable(action string) error {
	if f.remoteErr != nil {
		return fmt.Errorf("无法%s: %w", action, f.remoteErr)
	}
	return fmt.Errorf("无法%s: 未配置网关", action)
}

func (f *Fleet) nameWorkspaces(rows []store.Session) {
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		return
	}
	list := registry.List()
	for i := range rows {
		if rows[i].Workspace != "" {
			continue
		}
		best, bestLen := "", -1
		for _, w := range list {
			if store.UnderDir(rows[i].CWD, w.Path) && len(w.Path) > bestLen {
				best, bestLen = w.Name, len(w.Path)
			}
		}
		rows[i].Workspace = best
	}
}

func (f *Fleet) correctActivity(ctx context.Context, rows []store.Session) {
	if f.db == nil {
		return
	}
	cutoff := time.Now().Add(-activityLookback)
	indexes := make(map[local.Key][]int, len(rows))
	for i, row := range rows {
		if row.Engine == "" || row.NativeID == "" || row.Updated.Before(cutoff) {
			continue
		}
		key := local.Key{Engine: row.Engine, NativeID: row.NativeID}
		indexes[key] = append(indexes[key], i)
	}
	keys := make([]local.Key, 0, len(indexes))
	for key := range indexes {
		keys = append(keys, key)
	}
	last, err := f.db.LastEvents(ctx, keys)
	if err != nil {
		return
	}
	for key, at := range last {
		for _, i := range indexes[key] {
			rows[i].Updated = at
		}
	}
}

func (f *Fleet) followNativeAfterFailure(ctx context.Context, rows []store.Session) {
	if f.db == nil {
		return
	}
	indexes := make(map[local.Key][]int)
	at := make(map[local.Key]time.Time)
	for i := range rows {
		if rows[i].ManagedID == "" {
			continue
		}
		if rows[i].Status != store.StatusFailed &&
			!(rows[i].Status == store.StatusIncomplete && rows[i].IncompleteReason == store.ReasonBusy) {
			continue
		}
		managed, err := f.manager.Get(ctx, rows[i].ManagedID)
		if err != nil {
			continue
		}
		key := local.Key{Engine: rows[i].Engine, NativeID: rows[i].NativeID}
		indexes[key] = append(indexes[key], i)
		at[key] = managed.Updated
	}
	if len(indexes) == 0 {
		return
	}
	keys := make([]local.Key, 0, len(indexes))
	for key := range indexes {
		keys = append(keys, key)
	}
	last, err := f.db.LastEvents(ctx, keys)
	if err != nil {
		return
	}
	now := time.Now()
	for key, eventAt := range last {
		failed := at[key]
		if !eventAt.After(failed) {
			continue
		}
		for _, i := range indexes[key] {
			rows[i].Updated = eventAt
			rows[i].Status = store.CollectedStatus(rows[i].State, eventAt, now)
			rows[i].IncompleteReason = store.CollectedReason(rows[i].State, eventAt, now)
		}
	}
}

// fleetKey is the key a client uses for a row, and where that key points. A
// local managed row keeps the same conversation ID when it is adopted.
func fleetKey(row store.Session, localMachine string) (string, fleetRoute) {
	local := row.Machine == "" || row.Machine == localMachine
	r := fleetRoute{engine: row.Engine, native: row.NativeID, managed: row.ManagedID, cwd: row.CWD}
	switch {
	case local && row.ManagedID != "":
		r.kind, r.machine = fleetManaged, localMachine
		return firstNonEmpty(row.ConversationID, row.ManagedID), r
	case local:
		r.kind, r.machine = fleetLocal, localMachine
		return firstNonEmpty(row.ConversationID, row.Engine+":"+row.NativeID), r
	case row.NativeID != "":
		r.kind, r.machine = fleetRemote, row.Machine
		return remoteKey(row.Machine, row.Engine, row.NativeID), r
	default:
		r.kind, r.machine = fleetRemote, row.Machine
		return remoteKey(row.Machine, row.Engine, row.ManagedID), r
	}
}

func remoteKey(machine, engine, id string) string {
	return "r:" + machine + ":" + engine + ":" + id
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func changeOf(modelName, effort string) *session.SettingsChange {
	if modelName == "" && effort == "" {
		return nil
	}
	change := &session.SettingsChange{}
	if modelName != "" {
		change.Model = &modelName
	}
	if effort != "" {
		change.Effort = &effort
	}
	return change
}
