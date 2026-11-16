package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/clis"
	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/daemon"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/fleet"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
	"github.com/AllenXu93/oneAgent/store/postgres"
	"github.com/AllenXu93/oneAgent/workspace"
)

// remoteOpenTimeout bounds connecting to the shared database at startup. A
// missing or slow database only costs the remote rows; the local sessions must
// still open.
const remoteOpenTimeout = 5 * time.Second

// remoteQueryTimeout bounds one query against the shared database so a network
// that silently drops packets cannot leave the window waiting forever.
const remoteQueryTimeout = 10 * time.Second

// activityLookback bounds the last-event lookup for the list. A session file
// whose modification time is older than this cannot have a newer event,
// because writing an event also writes the file.
const activityLookback = 32 * 24 * time.Hour

// Sessions reads local transcripts from the daemon and remote archives from the shared database.
type Sessions struct {
	cfg           config.Config
	manager       *session.Manager
	conversations *daemon.ConversationClient
	local         *local.Store
	pg            store.Store

	mu        sync.RWMutex
	routes    map[string]route
	rows      map[string]model.Session
	remoteErr error

	// prefs keeps the desktop's own choices: pinned rows, titles for
	// collected sessions, and the rows put away in this window.
	prefsMu sync.RWMutex
	prefs   uiPrefs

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

// Open opens this machine's oneAgent state. It collects once when no daemon is
// running, exactly as the command line's list does. The shared database is
// optional: when it is not configured or cannot be reached, the API returns a
// source with only this machine's sessions and a status line that says so.
func Open(ctx context.Context) (*Sessions, error) {
	cfg, err := config.Load("")
	if err != nil {
		return nil, fmt.Errorf("读取 oneagent 配置: %w", err)
	}
	manager, err := session.NewManager(session.Options{Config: cfg})
	if err != nil {
		return nil, fmt.Errorf("打开 session 目录: %w", err)
	}
	client, err := daemon.ConnectConversations(ctx, daemon.Options{Config: cfg}, "")
	if err != nil {
		return nil, err
	}
	db, err := local.Open(manager.Root(), cfg.Machine)
	if err != nil {
		client.Close()
		return nil, fmt.Errorf("打开本地采集库: %w", err)
	}
	s := &Sessions{
		cfg: cfg, manager: manager, conversations: client, local: db,
		routes: map[string]route{}, rows: map[string]model.Session{}, prefs: loadPrefs(),
	}
	if cfg.Database.URL == "" {
		return s, nil
	}
	// The remote database is a bonus: a machine without network still gets its
	// own sessions instead of an empty window.
	pctx, cancel := context.WithTimeout(ctx, remoteOpenTimeout)
	pg, err := postgres.Open(pctx, cfg.Database.URL)
	cancel()
	if err != nil {
		s.remoteErr = err
		return s, nil
	}
	s.pg = pg
	return s, nil
}

// Close releases the database handles.
func (s *Sessions) Close() {
	s.closeOnce.Do(func() {
		s.conversations.Close()
		s.local.Close()
		if s.pg != nil {
			s.pg.Close()
		}
	})
}

// Status names where the rows come from. Long database errors are left out;
// the list error already shows them.
func (s *Sessions) Status() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	status := "本机 · " + s.cfg.Machine
	switch {
	case s.pg != nil && s.remoteErr != nil:
		return status + " · 共享库读取失败"
	case s.pg != nil:
		return status + " · 共享库"
	case s.cfg.Database.URL != "":
		return status + " · 未连接共享库"
	default:
		return status
	}
}

// List returns managed and collected sessions on this machine, merged the same
// way the command line merges them, plus other machines' collected sessions.
func (s *Sessions) List(ctx context.Context) ([]model.Session, error) {
	opts := session.ListOptions{SkipWorkspaceResolution: true}
	rows, _, err := s.manager.ListMerged(ctx, s.local, opts)
	if err != nil {
		return nil, fmt.Errorf("列出本机 session: %w", err)
	}
	// Archived sessions are still listed: the window has its own "已归档" panel
	// and hides them from the tree itself. The CLI's stores own that flag now,
	// so it takes a second query.
	opts.Archived = true
	archivedRows, _, err := s.manager.ListMerged(ctx, s.local, opts)
	if err != nil {
		return nil, fmt.Errorf("列出已归档 session: %w", err)
	}
	rows = append(rows, archivedRows...)
	s.nameWorkspaces(rows)
	s.correctActivity(ctx, rows)
	s.followNativeAfterFailure(ctx, rows)
	out := make([]model.Session, 0, len(rows))
	routes := make(map[string]route, len(rows))
	byKey := make(map[string]model.Session, len(rows))
	add := func(row store.Session) {
		view, r := mapRow(row, s.cfg.Machine)
		if !view.Remote {
			s.migratePrefs(view.Key, "c:"+row.Engine+":"+row.NativeID, "m:"+row.ManagedID, "m:"+view.Key)
		}
		s.applyPrefs(&view)
		out = append(out, view)
		routes[view.Key] = r
		byKey[view.Key] = view
	}
	for _, row := range rows {
		add(row)
	}

	var remoteErr error
	if s.pg != nil {
		rctx, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
		remote, _, err := fleet.List(rctx, s.pg, store.SessionQuery{})
		if err == nil {
			var archivedRemote []store.Session
			archivedRemote, _, err = fleet.List(rctx, s.pg, store.SessionQuery{Archived: true})
			remote = append(remote, archivedRemote...)
		}
		cancel()
		if err != nil {
			remoteErr = err
		} else {
			for _, row := range remote {
				// This machine's rows are already here from its local store, with
				// fresher status and without depending on an upload.
				if row.Machine == s.cfg.Machine {
					continue
				}
				add(row)
			}
		}
	}

	s.mu.Lock()
	s.routes, s.rows, s.remoteErr = routes, byKey, remoteErr
	s.mu.Unlock()

	// The first list starts everything read. After that, a row is unread when
	// its latest update is newer than what the window last saw.
	s.prefsMu.Lock()
	if !s.prefs.Initialized {
		if s.prefs.ReadAt == nil {
			s.prefs.ReadAt = map[string]time.Time{}
		}
		for i := range out {
			s.prefs.ReadAt[out[i].Key] = out[i].Updated
			out[i].Unread = false
		}
		s.prefs.Initialized = true
		_ = savePrefs(s.prefs)
	}
	s.prefsMu.Unlock()

	// correctActivity gives up on rows older than its lookback, but such a row
	// can still carry a file time that moved for metadata or a summary. An
	// unread dot is worth one event lookup per candidate, otherwise the row
	// stays unread forever. This runs after the first list so a fresh window
	// still starts everything read.
	s.correctUnread(ctx, out, routes)
	return out, nil
}

// correctUnread clears an unread mark that came from a file's modification
// time rather than a message. correctActivity only corrects rows inside its
// lookback; an older row keeps the metadata time, which can be long after the
// last event and after the read mark. For the few rows that would be unread,
// the stored events decide: only an event past the read mark is new work.
func (s *Sessions) correctUnread(ctx context.Context, rows []model.Session, routes map[string]route) {
	if s.local == nil {
		return
	}
	indexes := make(map[local.Key][]int)
	for i := range rows {
		if !rows[i].Unread {
			continue
		}
		r, ok := routes[rows[i].Key]
		// A remote row's events belong to the other machine; this store has
		// nothing to say about them.
		if !ok || r.engine == "" || r.native == "" || r.kind == routeRemote {
			continue
		}
		key := local.Key{Engine: r.engine, NativeID: r.native}
		indexes[key] = append(indexes[key], i)
	}
	if len(indexes) == 0 {
		return
	}
	keys := make([]local.Key, 0, len(indexes))
	for key := range indexes {
		keys = append(keys, key)
	}
	last, err := s.local.LastEvents(ctx, keys)
	if err != nil {
		return
	}
	s.prefsMu.RLock()
	defer s.prefsMu.RUnlock()
	for key, at := range last {
		for _, i := range indexes[key] {
			// The file already agrees with its events; nothing to correct.
			if !at.Before(rows[i].Updated) {
				continue
			}
			rows[i].Updated = at
			readAt := s.prefs.ReadAt[rows[i].Key]
			rows[i].Unread = at.After(readAt.Add(readSlack))
		}
	}
}

// correctActivity replaces a collected row's modification time with its newest
// event time. A CLI can touch a session file for metadata or a summary long
// after the last message, and then an idle session would look recently active.
// Rows without stored events, and rows whose file is old enough that no event
// could fall in the activity windows, keep their modification time.
func (s *Sessions) correctActivity(ctx context.Context, rows []store.Session) {
	if s.local == nil {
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
	last, err := s.local.LastEvents(ctx, keys)
	if err != nil {
		return
	}
	for key, at := range last {
		for _, i := range indexes[key] {
			rows[i].Updated = at
		}
	}
}

// followNativeAfterFailure keeps a managed session from staying failed after the
// original app or CLI continued the same native conversation. The managed status
// describes oneAgent's last send; a newer event in the collected transcript means
// the conversation went on elsewhere, so the collected state is the honest answer.
// A busy send is the same story with an incomplete status: it never started, so a
// native continuation supersedes it too. Only those resting rows are looked up,
// which keeps the pass cheap.
func (s *Sessions) followNativeAfterFailure(ctx context.Context, rows []store.Session) {
	s.followNativeAfterFailureAt(ctx, rows, func(id string) (time.Time, bool) {
		managed, err := s.manager.Get(ctx, id)
		if err != nil {
			return time.Time{}, false
		}
		return managed.Updated, true
	})
}

// followNativeAfterFailureAt is followNativeAfterFailure with the managed
// session's last update supplied by failedAt, so the rule can be tested without a
// manager.
func (s *Sessions) followNativeAfterFailureAt(ctx context.Context, rows []store.Session, failedAt func(id string) (time.Time, bool)) {
	if s.local == nil {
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
		updated, ok := failedAt(rows[i].ManagedID)
		if !ok {
			continue
		}
		key := local.Key{Engine: rows[i].Engine, NativeID: rows[i].NativeID}
		indexes[key] = append(indexes[key], i)
		at[key] = updated
	}
	if len(indexes) == 0 {
		return
	}
	keys := make([]local.Key, 0, len(indexes))
	for key := range indexes {
		keys = append(keys, key)
	}
	last, err := s.local.LastEvents(ctx, keys)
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

// Events returns one conversation's complete history.
func (s *Sessions) Events(ctx context.Context, key string) ([]engine.Event, error) {
	r, ok := s.route(key)
	if !ok {
		return nil, fmt.Errorf("未知 session %s", key)
	}
	if r.kind == routeRemote {
		if s.pg == nil {
			return nil, errors.New("未配置共享数据库，无法读取远端 session")
		}
		rctx, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
		defer cancel()
		t, err := fleet.Read(rctx, s.pg, fleet.ReadParams{
			Ref: store.Ref{Machine: r.machine, Engine: r.engine, NativeID: r.native}, Raw: true,
		})
		return t.Events, err
	}
	t, err := s.conversations.Read(ctx, daemon.ConversationRead{ID: key, Raw: true})
	return t.Events, err
}

// Follow streams one local conversation through the same daemon used by Events.
func (s *Sessions) Follow(ctx context.Context, key string, update func([]engine.Event)) error {
	r, ok := s.route(key)
	if !ok || r.kind == routeRemote {
		return errors.New("本机会话不可订阅")
	}
	var events []engine.Event
	return s.conversations.Follow(ctx, daemon.ConversationFollow{
		ConversationRead: daemon.ConversationRead{ID: key, Raw: true},
		UntilIdle:        true,
	}, func(page daemon.ConversationUpdate) error {
		if len(page.Events) == 0 {
			return nil
		}
		events = append(events, page.Events...)
		slices.SortStableFunc(events, func(a, b engine.Event) int { return a.Time.Compare(b.Time) })
		update(slices.Clone(events))
		return nil
	})
}

// Send continues a session. A managed session is sent a message; a collected
// one is resumed as a managed session first, and the return value names the new
// managed key. A remote session goes through its daemon's command queue.
func (s *Sessions) Send(ctx context.Context, req SendRequest) (SendResult, error) {
	req.Text = strings.TrimSpace(req.Text)
	if req.Text == "" && len(req.Images) == 0 {
		return SendResult{}, errors.New("消息为空")
	}
	// The session layer wants words with every turn; an image alone gets a
	// short line that names the attachment.
	prompt := req.Text
	if prompt == "" {
		prompt = "请查看附带的图片。"
	}
	r, row, ok := s.lookup(req.Key)
	if !ok {
		return SendResult{}, fmt.Errorf("未知 session %s", req.Key)
	}
	switch r.kind {
	case routeManaged:
		params := session.SendParams{
			ID:        r.managed,
			Turn:      session.TurnSpec{Prompt: prompt, Images: req.Images},
			Change:    changeOf(req.Model, req.Effort),
			QueueOnly: req.Queue,
		}
		sent, err := s.manager.Send(ctx, params)
		if err == nil {
			return SendResult{Key: req.Key, Mode: sent.Mode, TurnID: sent.TurnID}, nil
		}
		// A paused session is cancelled at the session layer. Sending again
		// resumes its native conversation under a new managed session, the
		// same way a collected session is adopted, so the pause is not the end
		// of the conversation. We stopped the previous writer ourselves, so the
		// quiet-period guess does not apply.
		if !errors.Is(err, session.ErrStopped) || r.native == "" || r.cwd == "" {
			return SendResult{}, err
		}
		started, runErr := s.manager.Run(ctx, session.RunParams{
			Engine: r.engine,
			CWD:    r.cwd,
			Resume: r.native,
			Force:  true,
			Settings: session.SessionSettings{
				Model:  req.Model,
				Effort: req.Effort,
			},
			Turn: session.TurnSpec{Prompt: prompt, Images: req.Images},
		})
		if runErr != nil {
			return SendResult{}, runErr
		}
		key := req.Key
		s.adopt(key, r, row, started)
		return SendResult{Key: key, Mode: "started"}, nil

	case routeLocal:
		if r.native == "" {
			return SendResult{}, errors.New("这个 session 没有原生 ID，无法接管")
		}
		if r.cwd == "" {
			return SendResult{}, errors.New("这个 session 没有工作目录，无法接管")
		}
		started, err := s.manager.Run(ctx, session.RunParams{
			Engine: r.engine,
			CWD:    r.cwd,
			Resume: r.native,
			Settings: session.SessionSettings{
				Model:  req.Model,
				Effort: req.Effort,
			},
			Turn: session.TurnSpec{Prompt: prompt, Images: req.Images},
		})
		if err != nil {
			return SendResult{}, err
		}
		key := req.Key
		s.adopt(key, r, row, started)
		return SendResult{Key: key, Mode: "started"}, nil

	case routeRemote:
		if s.pg == nil {
			return SendResult{}, errors.New("未配置共享数据库，无法向远端 session 发送")
		}
		command := store.Command{
			Kind: "send", ID: r.managed, Text: prompt, Images: req.Images,
			Model: req.Model, Effort: req.Effort, Queue: req.Queue,
		}
		if r.managed == "" {
			if r.cwd == "" {
				return SendResult{}, errors.New("这个远端 session 没有工作目录，无法接管")
			}
			command = store.Command{
				Kind: "run", Engine: r.engine, CWD: r.cwd, Resume: r.native,
				Prompt: prompt, Images: req.Images, Model: req.Model, Effort: req.Effort,
			}
		}
		out, err := fleet.Dispatch(ctx, s.pg, r.machine, command)
		if err != nil {
			return SendResult{}, err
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
			// The daemon ran Run on the other machine. Remember its managed id so
			// the next message uses send instead of trying to resume a session
			// that now runs under a daemon.
			var started session.Session
			if json.Unmarshal([]byte(out), &started) == nil && started.ID != "" {
				s.mu.Lock()
				if saved, ok := s.routes[req.Key]; ok {
					saved.managed = started.ID
					s.routes[req.Key] = saved
				}
				s.mu.Unlock()
			}
		}
		return SendResult{Key: req.Key, Mode: mode, TurnID: turnID}, nil
	}
	return SendResult{}, fmt.Errorf("未知 session %s", req.Key)
}

// adopt records that the session r now runs as the managed session started,
// under key, so later reads and sends find it. A collected session being taken
// over and a paused one being resumed take the same path.
func (s *Sessions) adopt(key string, r route, row model.Session, started session.Session) {
	s.mu.Lock()
	s.routes[key] = route{
		kind: routeManaged, engine: r.engine, native: r.native,
		managed: started.ID, machine: s.cfg.Machine, cwd: r.cwd,
	}
	row.Key = key
	row.ManagedID = started.ID
	row.Status = started.Status
	row.Active = started.Status == store.StatusInProgress
	row.Updated = started.Updated
	s.rows[key] = row
	s.mu.Unlock()
}

// Steer moves a queued message into the turn that is running now.
func (s *Sessions) Steer(ctx context.Context, key, turnID string) (SendResult, error) {
	r, _, ok := s.lookup(key)
	if !ok {
		return SendResult{}, fmt.Errorf("未知 session %s", key)
	}
	switch r.kind {
	case routeManaged:
		sent, err := s.manager.Steer(ctx, r.managed, turnID)
		if err != nil {
			return SendResult{}, err
		}
		return SendResult{Key: key, Mode: sent.Mode, TurnID: sent.TurnID}, nil
	case routeRemote:
		if s.pg == nil {
			return SendResult{}, errors.New("未配置共享数据库，无法向远端 session 发送")
		}
		out, err := fleet.Dispatch(ctx, s.pg, r.machine, store.Command{
			Kind: "steer", ID: r.managed, TurnID: turnID,
		})
		if err != nil {
			return SendResult{}, err
		}
		var receipt session.SendResult
		if err = json.Unmarshal([]byte(out), &receipt); err != nil {
			return SendResult{}, fmt.Errorf("读取远端回执: %w", err)
		}
		return SendResult{Key: key, Mode: receipt.Mode, TurnID: receipt.TurnID}, nil
	default:
		return SendResult{}, errors.New("只有托管 session 支持转到当前 turn")
	}
}

// RemoveQueued takes a message still waiting behind the running turn out of
// the queue, on this machine or on the one that owns the session.
func (s *Sessions) RemoveQueued(ctx context.Context, key, turnID string) error {
	r, _, ok := s.lookup(key)
	if !ok {
		return fmt.Errorf("未知 session %s", key)
	}
	switch r.kind {
	case routeManaged:
		return s.manager.RemoveQueued(ctx, r.managed, turnID)
	case routeRemote:
		if s.pg == nil {
			return errors.New("未配置共享数据库，无法修改远端排队消息")
		}
		if r.managed == "" {
			return errors.New("这个远端 session 没有托管进程，无法修改排队消息")
		}
		_, err := fleet.Dispatch(ctx, s.pg, r.machine, store.Command{
			Kind: "remove", ID: r.managed, TurnID: turnID,
		})
		return err
	default:
		return errors.New("只有托管 session 支持修改排队消息")
	}
}

// Stop ends the turn that is running now. A collected session is running in a
// terminal this window does not own, so it is left alone.
func (s *Sessions) CancelTurn(ctx context.Context, key, turnID string) error {
	if turnID == "" {
		return errors.New("不知道当前 turn 的 ID，暂时无法停止")
	}
	r, _, ok := s.lookup(key)
	if !ok {
		return fmt.Errorf("未知 session %s", key)
	}
	switch r.kind {
	case routeManaged:
		_, err := s.manager.Cancel(ctx, r.managed, turnID)
		return err
	case routeRemote:
		if s.pg == nil {
			return errors.New("未配置共享数据库，无法停止远端 session")
		}
		if r.managed == "" {
			return errors.New("这个远端 session 没有托管进程，无法停止")
		}
		_, err := fleet.Dispatch(ctx, s.pg, r.machine, store.Command{
			Kind: "cancel", ID: r.managed, TurnID: turnID,
		})
		return err
	default:
		return errors.New("这个 session 正在别的终端里运行，无法从这里停止")
	}
}

// Fork starts a new managed session that branches from this one's native
// conversation. The prompt is the first turn: an engine fork needs something
// to answer, so the window sends the message the user branched at.
func (s *Sessions) Fork(ctx context.Context, key, prompt string) (SendResult, error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return SendResult{}, errors.New("分支需要一个起始消息")
	}
	r, row, ok := s.lookup(key)
	if !ok {
		return SendResult{}, fmt.Errorf("未知 session %s", key)
	}
	if r.native == "" {
		return SendResult{}, errors.New("这个 session 还没有原生会话，无法分支")
	}
	name := row.Title + " · 分支"
	switch r.kind {
	case routeManaged, routeLocal:
		started, err := s.manager.Run(ctx, session.RunParams{
			Engine: r.engine,
			CWD:    r.cwd,
			Resume: r.native,
			Fork:   true,
			Name:   name,
			Settings: session.SessionSettings{
				Model:  row.Model,
				Effort: row.Effort,
			},
			Turn: session.TurnSpec{Prompt: prompt},
		})
		if err != nil {
			return SendResult{}, err
		}
		return SendResult{Key: started.ID, Mode: "started"}, nil
	case routeRemote:
		if s.pg == nil {
			return SendResult{}, errors.New("未配置共享数据库，无法向远端 session 分支")
		}
		if r.cwd == "" {
			return SendResult{}, errors.New("这个远端 session 没有工作目录，无法分支")
		}
		if _, err := fleet.Dispatch(ctx, s.pg, r.machine, store.Command{
			Kind: "run", Engine: r.engine, CWD: r.cwd, Resume: r.native,
			Fork: true, Name: name, Prompt: prompt,
			Model: row.Model, Effort: row.Effort,
		}); err != nil {
			return SendResult{}, err
		}
		return SendResult{Key: key, Mode: "started"}, nil
	}
	return SendResult{}, fmt.Errorf("未知 session %s", key)
}

// enginesProbeTimeout bounds one CLI's model listing. Some CLIs fetch their
// catalog from a service before answering (agy takes about ten seconds), so
// the bound sits above engine's own catalog wait. The probe runs in the
// background while the window shows the cached catalogs, so waiting is not
// the user's cost.
const enginesProbeTimeout = 25 * time.Second

// CachedEngines returns the catalog the last probe found. The CLIs take
// seconds to answer, so a window offers the agents it knew at once and asks
// again in the background.
func (s *Sessions) CachedEngines() []EngineInfo {
	s.prefsMu.RLock()
	defer s.prefsMu.RUnlock()
	return append([]EngineInfo(nil), s.prefs.Engines...)
}

// Engines lists the agent CLIs installed on this machine. Each catalog is
// probed in parallel, because asking every CLI in turn would add their waits
// together; a CLI that fails to answer still offers its name and efforts, with
// no models, which leaves its own default model in charge.
func (s *Sessions) Engines(ctx context.Context) ([]EngineInfo, error) {
	cached := map[string]EngineInfo{}
	for _, e := range s.CachedEngines() {
		cached[e.ID] = e
	}
	drivers := engine.All()
	type probed struct {
		info EngineInfo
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
		results[i] = probed{ok: true, info: EngineInfo{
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
			for _, m := range list.Models {
				if m.ID != "" {
					results[i].info.Models = append(results[i].info.Models, m.ID)
				}
			}
		}(i)
	}
	wg.Wait()
	out := make([]EngineInfo, 0, len(drivers))
	for _, r := range results {
		if !r.ok {
			continue
		}
		// A probe that timed out must not erase a model list that worked;
		// the CLI's own default still stands until it answers again.
		if len(r.info.Models) == 0 {
			if old, ok := cached[r.info.ID]; ok {
				r.info.Models, r.info.DefaultModel = old.Models, old.DefaultModel
			}
		}
		out = append(out, r.info)
	}
	if len(out) == 0 {
		return nil, errors.New("没有找到可用的 agent CLI")
	}
	s.prefsMu.Lock()
	s.prefs.Engines = out
	_ = savePrefs(s.prefs)
	s.prefsMu.Unlock()
	return out, nil
}

// NewSession starts a new managed session with its first message. The session
// then appears in the list like any other managed session, with the key the
// window selects.
func (s *Sessions) NewSession(ctx context.Context, req NewSessionRequest) (SendResult, error) {
	text := strings.TrimSpace(req.Text)
	if req.Engine == "" {
		return SendResult{}, errors.New("新对话需要一个 agent")
	}
	if text == "" {
		return SendResult{}, errors.New("新对话需要一条消息")
	}
	dir, ws := strings.TrimSpace(req.Dir), strings.TrimSpace(req.Workspace)
	if dir == "" && ws == "" {
		return SendResult{}, errors.New("新对话需要一个目录或 workspace")
	}
	started, err := s.manager.Run(ctx, session.RunParams{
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
		return SendResult{}, err
	}
	return SendResult{Key: started.ID, Mode: "started"}, nil
}

// Rename changes a managed session's name in its store. A collected session
// has nowhere to keep a name, so the window remembers the new title itself.
func (s *Sessions) Rename(ctx context.Context, key, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("名称不能为空")
	}
	r, _, ok := s.lookup(key)
	if !ok {
		return fmt.Errorf("未知 session %s", key)
	}
	if r.kind == routeManaged {
		// The managed session keeps its own name; that is the place the CLI
		// reads it from too.
		_, err := s.manager.Set(ctx, session.SetParams{ID: r.managed, Name: name})
		return err
	}
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	setTitle(&s.prefs.Titles, key, name)
	return savePrefs(s.prefs)
}

// SetArchived hides a session through the CLI's own stores, so `oneagent ls`
// and other machines see the same answer: a managed session is archived in its
// session file, a collected one in the local store, and a remote one through
// its daemon. The window's prefs are only the fallback for a session none of
// those know. Archiving never stops or deletes anything.
func (s *Sessions) SetArchived(ctx context.Context, key string, archived bool) error {
	if r, ok := s.route(key); ok {
		switch r.kind {
		case routeManaged:
			found, err := s.manager.Archive(ctx, r.managed, archived)
			if err != nil {
				return err
			}
			// A managed session may also have a collected row; keep it in step,
			// as the CLI's archive does.
			if s.local != nil && found.NativeID != "" {
				_ = s.local.SetArchived(ctx, local.Key{Engine: found.Engine, NativeID: found.NativeID}, archived)
			}
			s.forgetArchived(key)
			return nil
		case routeLocal:
			if s.local != nil {
				if err := s.local.SetArchived(ctx, local.Key{Engine: r.engine, NativeID: r.native}, archived); err != nil {
					return err
				}
				s.forgetArchived(key)
				return nil
			}
		case routeRemote:
			if s.pg != nil {
				command := store.Command{Kind: "archive", Engine: r.engine, NativeID: r.native, Archived: archived}
				if r.managed != "" {
					command.ID = r.managed
				}
				rctx, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
				defer cancel()
				if _, err := fleet.Dispatch(rctx, s.pg, r.machine, command); err != nil {
					return err
				}
				s.forgetArchived(key)
				return nil
			}
		}
	}
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	setKey(&s.prefs.Archived, key, archived)
	return savePrefs(s.prefs)
}

// forgetArchived drops the window's old local mark once a store owns the
// answer; otherwise a pref-archived row would stay hidden after unarchiving.
func (s *Sessions) forgetArchived(key string) {
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	if !s.prefs.Archived[key] {
		return
	}
	delete(s.prefs.Archived, key)
	_ = savePrefs(s.prefs)
}

// SetPinned keeps a session above the others in its group.
func (s *Sessions) SetPinned(_ context.Context, key string, pinned bool) error {
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	setKey(&s.prefs.Pinned, key, pinned)
	return savePrefs(s.prefs)
}

// readSlack is how far past a read mark an update may still count as read.
// It covers a turn whose final events reach the store after the window marked
// the row read; a genuinely new message is much later.
const readSlack = 2 * time.Second

// applyPrefs puts the window's own choices on top of a store row.
func (s *Sessions) applyPrefs(view *model.Session) {
	s.prefsMu.RLock()
	defer s.prefsMu.RUnlock()
	if title := s.prefs.Titles[view.Key]; title != "" {
		view.Title = title
	}
	view.Pinned = s.prefs.Pinned[view.Key]
	if s.prefs.Archived[view.Key] {
		view.Archived = true
	}
	readAt, seen := s.prefs.ReadAt[view.Key]
	// A turn is judged when it ends, not while it streams. A running session
	// stays out of the unread list, and its update counts only once the turn
	// finishes; otherwise every message of a long turn would light the dot.
	//
	// readSlack absorbs a turn's tail: the collector can write the last events
	// of the turn the window just read a moment later, with timestamps only
	// milliseconds past the read mark. They are the same turn, not new work,
	// and without the slack such a session would stay unread forever.
	view.Unread = !view.Active && (!seen || view.Updated.After(readAt.Add(readSlack)))
}

// MarkRead records that the window showed the session up to at. The mark is
// the row's update time, not the wall clock: a turn that finishes right after
// reading is unread again.
func (s *Sessions) MarkRead(_ context.Context, key string, at time.Time) error {
	if key == "" || at.IsZero() {
		return nil
	}
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	if s.prefs.ReadAt == nil {
		s.prefs.ReadAt = map[string]time.Time{}
	}
	if current, ok := s.prefs.ReadAt[key]; ok && !at.After(current) {
		return nil
	}
	s.prefs.ReadAt[key] = at
	return savePrefs(s.prefs)
}

// Theme is the palette chosen in the window, from the same prefs file as the
// pinned rows, so the choice survives a relaunch.
func (s *Sessions) Theme(context.Context) string {
	s.prefsMu.RLock()
	defer s.prefsMu.RUnlock()
	return s.prefs.Theme
}

// SetTheme remembers the palette. An empty name returns to the default.
func (s *Sessions) SetTheme(_ context.Context, name string) error {
	s.prefsMu.Lock()
	defer s.prefsMu.Unlock()
	if s.prefs.Theme == name {
		return nil
	}
	s.prefs.Theme = name
	return savePrefs(s.prefs)
}

// nameWorkspaces groups a row under a registered workspace by its path alone.
// The list's own resolver also names unregistered directories, which means
// reading them: a symlink lookup, and git for a worktree. A window lists every
// session on the machine, so that would read a directory under Documents or an
// external volume and ask the user for permission — after every update, since
// an ad-hoc signed build is a new app to TCC. A registered workspace still
// names its sessions here, because its path is already written down.
func (s *Sessions) nameWorkspaces(rows []store.Session) {
	registry, err := workspace.Open(s.manager.Root())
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

// Workspaces lists the names registered on this machine.
func (s *Sessions) Workspaces(context.Context) ([]Workspace, error) {
	registry, err := workspace.Open(s.manager.Root())
	if err != nil {
		return nil, err
	}
	list := registry.List()
	out := make([]Workspace, 0, len(list))
	for _, w := range list {
		out = append(out, Workspace{Name: w.Name, Path: w.Path})
	}
	return out, nil
}

// CreateWorkspace registers path under name so sessions there group together.
func (s *Sessions) CreateWorkspace(_ context.Context, name, path string) error {
	registry, err := workspace.Open(s.manager.Root())
	if err != nil {
		return err
	}
	_, err = registry.Create(name, path)
	return err
}

// RenameWorkspace changes a registered workspace's name.
func (s *Sessions) RenameWorkspace(_ context.Context, oldName, newName string) error {
	registry, err := workspace.Open(s.manager.Root())
	if err != nil {
		return err
	}
	return registry.Rename(oldName, newName)
}

// RemoveWorkspace unregisters a workspace. Its sessions stay where they are
// and become unassigned.
func (s *Sessions) RemoveWorkspace(_ context.Context, name string) error {
	registry, err := workspace.Open(s.manager.Root())
	if err != nil {
		return err
	}
	return registry.Remove(name)
}

// Refresh leaves collection to the daemon.
func (s *Sessions) Refresh(context.Context) {}

func (s *Sessions) route(key string) (route, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.routes[key]
	return r, ok
}

func (s *Sessions) lookup(key string) (route, model.Session, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.routes[key]
	row, okRow := s.rows[key]
	return r, row, ok && okRow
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

// mapRow turns a stored session into the sidebar row and the route that reads
// it. A local row keeps the same conversation ID when it is adopted.
func mapRow(row store.Session, localMachine string) (model.Session, route) {
	local := row.Machine == "" || row.Machine == localMachine
	view := model.Session{
		ManagedID:        row.ManagedID,
		Address:          row.Address,
		Engine:           row.Engine,
		CWD:              row.CWD,
		Workspace:        row.Workspace,
		Machine:          row.Machine,
		Status:           row.Status,
		IncompleteReason: row.IncompleteReason,
		Model:            row.Model,
		Effort:           row.Effort,
		Updated:          row.Updated,
		Active:           row.IsActive(),
		Archived:         row.Archived,
		Remote:           !local,
	}
	view.Title = firstNonEmpty(row.Title, filepath.Base(row.CWD), row.NativeID, "未命名 session")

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
