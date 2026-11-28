//go:build darwin || linux

package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AllenXu93/oneAgent/clis"
	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/fleet"
	"github.com/AllenXu93/oneAgent/gatewayclient"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
	"github.com/AllenXu93/oneAgent/streamproto"
	"github.com/AllenXu93/oneAgent/turnresult"
	"github.com/AllenXu93/oneAgent/turnreview"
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
	completionMu  sync.Mutex
	cfg           config.Config
	cfgPath       string
	manager       *session.Manager
	db            *local.Store
	conversations *Conversations
	// bus wakes the local feed after a write instead of the feed scanning the
	// stores on a timer. Nil means the caller polls (tests and embedded hosts).
	bus *Bus
	// remote is the gateway client, nil when remote mode is off or the client
	// could not be opened. remoteCfgMu guards it and the settings it came from,
	// since the settings page can replace them while the daemon runs.
	remoteCfgMu sync.RWMutex
	remote      fleetBackend
	remoteErr   error
	remoteOn    bool
	remoteURL   string
	remoteToken string
	remoteCA    string
	// remoteGen changes whenever remote mode is reconfigured, so a fetch that
	// was already in flight does not repopulate rows for the old server.
	remoteGen      int
	remoteRejected bool
	// remoteSaveMu serializes saves from the settings page.
	remoteSaveMu sync.Mutex
	// gwWake wakes watchGateway when remote mode or its server changed.
	gwWake chan struct{}
	// refresh reports the machine again after a workspace changed, so a new
	// registry reaches the server without waiting for the next timed report.
	refresh func(context.Context) error

	mu     sync.RWMutex
	routes map[string]fleetRoute
	rows   map[string]store.Session

	// localMu shares one build of the local rows between the windows and the
	// one-shot list for localRowsTTL.
	localMu    sync.Mutex
	localAt    time.Time
	localBuild []store.Session
	localErr   error

	// The gateway can be slow or unreachable, and a local list must not wait
	// for it. Remote rows are cached from the last successful fetch and
	// refreshed in the background.
	remoteMu      sync.RWMutex
	remoteRows    []store.Session
	remoteListErr error
	remoteSynced  bool
	remoteSyncing bool
	remoteAt      time.Time
	// The gateway's workspaces come from the same refresh as its rows. A client
	// that only reads local sessions has none, and keeps grouping by the IDs the
	// machines' registries give.
	remoteGroups     []store.WorkspaceGroup
	inventoryVersion atomic.Uint64

	// A remote conversation is downloaded once and then read by its cursor, so
	// an open conversation does not fetch its whole history every poll. The
	// readings are window state, not storage: a restart reads them again.
	transcriptsMu sync.Mutex
	transcripts   map[string]*remoteTranscript
	readLocksMu   sync.Mutex
	readLocks     map[string]*sync.Mutex

	// The feeds push rows to the windows instead of making them ask. localFeed
	// is woken when this machine's rows may have changed, remoteFeed when the
	// gateway's rows or its connection state did.
	localFeed  *wakeFeed
	remoteFeed *wakeFeed

	// gwConn is the one push connection to the gateway, shared by the remote
	// feed and the open remote transcripts. gwConn is nil while it reconnects.
	gwMu          sync.Mutex
	gwConn        *gatewayclient.Stream
	gwDown        error
	gwWatchMu     sync.Mutex
	gwWatchSendMu sync.Mutex
	gwWatches     map[string]*remoteWatch
}

// remoteTranscriptLimit bounds the transcripts kept in memory. A window reads
// one conversation at a time; a few let it switch back without downloading a
// long history again.
const remoteTranscriptLimit = 4

// remoteTranscript is a remote conversation as this daemon last read it. Events
// stay in stored order: the cursor is the server's, and canonicalization needs
// the whole transcript, so it is done when the transcript is handed out.
type remoteTranscript struct {
	events []engine.Event
	next   int64
	used   time.Time
}

// workspaceBackend is the gateway client part the workspace list and merge use.
// A test substitute that only lists sessions does not need it.
type workspaceBackend interface {
	Workspaces(ctx context.Context) ([]store.WorkspaceGroup, error)
	MergeWorkspaces(ctx context.Context, ids []string, name string) (store.WorkspaceGroup, error)
}

// fleetBackend is the gateway client this daemon uses for other machines.
type fleetBackend interface {
	List(ctx context.Context, q store.SessionQuery) ([]store.Session, int, error)
	Read(ctx context.Context, p fleet.ReadParams) (store.Transcript, error)
	Machine(ctx context.Context, machine string) (store.MachineInfo, error)
	Machines(ctx context.Context) ([]store.MachineStatus, error)
	Usage(ctx context.Context, opts store.UsageOptions) ([]store.UsageRow, error)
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
// WorkspaceGroup is the server workspace the row's machine workspace belongs
// to; it is empty when no gateway is configured or the server has not seen it.
type FleetRow struct {
	Key              string `json:"key"`
	WorkspaceGroup   string `json:"workspace_group,omitempty"`
	WorkspaceGroupID string `json:"workspace_group_id,omitempty"`
	store.Session
}

// FleetList is one complete list. Status is the sidebar's source line and
// RemoteError explains why other machines are missing, if they are.
type FleetList struct {
	Rows        []FleetRow `json:"rows"`
	Status      string     `json:"status"`
	RemoteError string     `json:"remote_error,omitempty"`
}

// FleetEngine is one agent CLI and what it can start with. Installed is false
// for a known CLI the machine does not have, which the settings view lists but
// the new-conversation picker does not.
type FleetEngine struct {
	Skills       []store.Skill `json:"skills"`
	ID           string        `json:"id"`
	Name         string        `json:"name"`
	Installed    bool          `json:"installed"`
	Version      string        `json:"version,omitempty"`
	Path         string        `json:"path,omitempty"`
	Models       []string      `json:"models,omitempty"`
	DefaultModel string        `json:"default_model,omitempty"`
	Efforts      []string      `json:"efforts,omitempty"`
}

// FleetMachine is one machine a client can see: this one or another the gateway
// reports, with the sessions it holds.
type FleetMachine struct {
	Name     string    `json:"name"`
	Local    bool      `json:"local"`
	Online   bool      `json:"online"`
	Sessions int       `json:"sessions"`
	Updated  time.Time `json:"updated,omitempty"`
	LastSeen time.Time `json:"last_seen,omitzero"`
}

// FleetNewSession is the first message of a new conversation. Machine empty
// or equal to this machine's name starts it locally.
type FleetNewSession struct {
	Engine    string   `json:"engine"`
	Machine   string   `json:"machine,omitempty"`
	Dir       string   `json:"dir,omitempty"`
	Workspace string   `json:"workspace,omitempty"`
	Worktree  string   `json:"worktree,omitempty"`
	Text      string   `json:"text"`
	Images    []string `json:"images,omitempty"`
	RequestID string   `json:"request_id,omitempty"`
	Model     string   `json:"model,omitempty"`
	Effort    string   `json:"effort,omitempty"`
}

// FleetSend is one message to an existing conversation.
type FleetSend struct {
	Key       string   `json:"key"`
	Text      string   `json:"text"`
	Images    []string `json:"images,omitempty"`
	RequestID string   `json:"request_id,omitempty"`
	Model     string   `json:"model,omitempty"`
	Effort    string   `json:"effort,omitempty"`
	Queue     bool     `json:"queue,omitempty"`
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

// FleetWorkspace is one named directory registered on this machine. ID is its
// cross-machine identity, shared by the same workspace's directories elsewhere.
// GroupID is the server workspace it belongs to, when a gateway is reachable.
type FleetWorkspace struct {
	ID            string   `json:"id,omitempty"`
	Name          string   `json:"name"`
	Path          string   `json:"path"`
	Paths         []string `json:"paths,omitempty"`
	GroupID       string   `json:"group_id,omitempty"`
	SourceProject string   `json:"source_project,omitempty"`
	Pinned        bool     `json:"pinned,omitempty"`
	Position      int      `json:"position,omitempty"`
}

type FleetWorkspaceDirectories struct {
	Name   string   `json:"name"`
	Paths  []string `json:"paths"`
	Create bool     `json:"create,omitempty"`
}

func newFleet(cfg config.Config, cfgPath string, manager *session.Manager, db *local.Store, conversations *Conversations) *Fleet {
	f := &Fleet{
		cfg: cfg, cfgPath: cfgPath, manager: manager, db: db, conversations: conversations,
		routes: map[string]fleetRoute{}, rows: map[string]store.Session{},
		localFeed: newWakeFeed(), remoteFeed: newWakeFeed(),
		gwWake:    make(chan struct{}, 1),
		gwWatches: map[string]*remoteWatch{},
	}
	f.remoteURL, f.remoteToken, f.remoteCA = cfg.Remote.URL, cfg.Remote.Token, cfg.Remote.CA
	if cfg.RemoteEnabled() {
		f.remoteOn = true
		client, err := gatewayclient.Open(gatewayclient.Options{
			URL: cfg.Remote.URL, Token: cfg.Remote.Token, CA: cfg.Remote.CA,
		})
		if err != nil {
			f.remoteErr = err
		} else {
			f.remote = client
		}
	}
	f.restoreRemoteCache()
	return f
}

// List returns this machine's managed and collected sessions plus the other
// machines' rows the gateway reports. It also records the route for every key,
// so a later read or control request can find the session without another
// lookup.
func (f *Fleet) List(ctx context.Context) (FleetList, error) {
	rows, err := f.localRows(ctx)
	if err != nil {
		return FleetList{}, err
	}
	out, routes, stored := f.fleetRowsFrom(rows, f.workspacesByKey())

	var remoteErr error
	if f.remoteConfigured() {
		remote, cachedErr := f.cachedRemote()
		remoteErr = cachedErr
		f.startRemoteRefresh()
		// This machine's rows are already here from its local store, fresher
		// and without waiting for an upload.
		known := make([]store.Session, 0, len(remote))
		for _, row := range remote {
			if row.Machine != f.cfg.Machine {
				known = append(known, row)
			}
		}
		remoteRows, remoteRoutes, remoteStored := f.fleetRowsFrom(known, f.workspacesByKey())
		out = append(out, remoteRows...)
		for key, r := range remoteRoutes {
			routes[key] = r
		}
		for key, row := range remoteStored {
			stored[key] = row
		}
	}

	f.mu.Lock()
	f.routes, f.rows = routes, stored
	f.mu.Unlock()

	errText := ""
	// Remote mode off is not an error; it just leaves the gateway's rows out.
	if f.remoteConfigured() {
		switch {
		case remoteErr != nil:
			errText = remoteErr.Error()
		case f.remoteClient() == nil && f.remoteError() != nil:
			errText = f.remoteError().Error()
		case f.remoteClient() == nil:
			errText = "未连接网关"
		}
	}
	slices.SortStableFunc(out, func(a, b FleetRow) int {
		return b.Updated.Compare(a.Updated)
	})
	return FleetList{Rows: out, Status: f.status(remoteErr), RemoteError: errText}, nil
}

// localRowsTTL is how long one build of this machine's rows serves every
// window and the one-shot list. Every managed session's metadata file is read
// to build them, and a window's feed asks once a second: without sharing one
// build, each open window multiplied that work and the daemon spent its time
// listing instead of serving transcripts.
const localRowsTTL = time.Second

// localRows reads this machine's managed and collected sessions, archived
// ones included, and puts the names and statuses a window shows on them. Both
// the one-shot list and the local feed build from it.
func (f *Fleet) localRows(ctx context.Context) ([]store.Session, error) {
	f.localMu.Lock()
	defer f.localMu.Unlock()
	if !f.localAt.IsZero() && time.Since(f.localAt) < localRowsTTL {
		return f.localBuild, f.localErr
	}
	rows, err := f.buildLocalRows(ctx, nil)
	f.localAt = time.Now()
	f.localBuild, f.localErr = rows, err
	return rows, err
}

// localRowsFor builds only the named sessions. It bypasses the shared cache:
// that cache holds a whole-list build, and a caller that knows which rows
// changed must not be served a snapshot that predates the change. The cache is
// dropped, so the next whole-list read sees them too.
func (f *Fleet) localRowsFor(ctx context.Context, refs []store.Ref) ([]store.Session, error) {
	if len(refs) == 0 {
		return f.localRows(ctx)
	}
	rows, err := f.buildLocalRows(ctx, refs)
	f.invalidateLocalRows()
	return rows, err
}

// invalidateLocalRows makes the next localRows build read the stores instead
// of reusing the previous second's answer. A bus wake is a write, not a poll.
func (f *Fleet) invalidateLocalRows() {
	f.localMu.Lock()
	f.localAt = time.Time{}
	f.localMu.Unlock()
}

// buildLocalRows reads this machine's rows and applies what a window shows that
// the store does not record. When refs is not empty only those sessions are
// read; the corrections below work per row, so the answer for them is the same
// as in a whole-list build.
func (f *Fleet) buildLocalRows(ctx context.Context, refs []store.Ref) ([]store.Session, error) {
	// Archived sessions are still listed: a window has its own archived panel
	// and hides them from its tree itself. One pass returns both; reading them
	// as two lists walked every session and its workspace twice.
	rows, _, err := f.manager.ListMerged(ctx, f.db, session.ListOptions{IncludeArchived: true, Refs: refs})
	if err != nil {
		return nil, fmt.Errorf("列出本机 session: %w", err)
	}
	f.correctActivity(ctx, rows)
	f.followNativeAfterFailure(ctx, rows)
	f.applyGatewayReadMarks(rows)
	f.applyWorkspaceResolution(ctx, rows)
	return rows, nil
}

// applyWorkspaceResolution enforces the fixed local workspace resolution priority:
// explicit override > workspace dir/repo match > native project mapping > unassigned.
func (f *Fleet) applyWorkspaceResolution(ctx context.Context, rows []store.Session) {
	if len(rows) == 0 {
		return
	}
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		return
	}
	list := registry.List()
	byID := make(map[string]workspace.Workspace, len(list))
	byName := make(map[string]workspace.Workspace, len(list))
	byProject := make(map[string]workspace.Workspace, len(list))
	for _, w := range list {
		byID[w.ID] = w
		byName[w.Name] = w
		if w.SourceProject != "" {
			byProject[w.SourceProject] = w
		}
	}
	var overrides map[string]string
	if f.db != nil {
		overrides, _ = f.db.WorkspaceOverrides(ctx)
	}
	lookupOverride := func(row store.Session) (string, bool) {
		if len(overrides) == 0 {
			return "", false
		}
		candidates := []string{
			fleetKeyForRow(row, f.cfg.Machine),
			row.ConversationID,
			row.ManagedID,
		}
		if row.Engine != "" && row.NativeID != "" {
			candidates = append(candidates, row.Engine+":"+row.NativeID)
		}
		if row.Ref.NativeID != "" {
			candidates = append(candidates, row.Ref.String())
		}
		for _, k := range candidates {
			if k == "" {
				continue
			}
			if v, ok := overrides[k]; ok {
				return v, true
			}
		}
		return "", false
	}
	for i := range rows {
		row := &rows[i]
		// Priority 3: native project mapping when no dir/repo workspace matched.
		if row.WorkspaceID == "" && row.Workspace == "" && row.ProjectID != "" {
			if w, ok := byProject[row.Engine+":"+row.ProjectID]; ok {
				row.Workspace, row.WorkspaceID = w.Name, w.ID
			} else if w, ok := byProject[row.ProjectID]; ok {
				row.Workspace, row.WorkspaceID = w.Name, w.ID
			}
		}
		// Priority 1: explicit per-session override wins over everything.
		if ov, ok := lookupOverride(*row); ok {
			row.WorkspaceOverride = ov
			if ov == local.WorkspaceOverrideNone {
				row.Workspace, row.WorkspaceID = "", ""
			} else if w, found := byID[ov]; found {
				row.Workspace, row.WorkspaceID = w.Name, w.ID
			} else if w, found := byName[ov]; found {
				row.Workspace, row.WorkspaceID = w.Name, w.ID
			}
		}
	}
}

func fleetKeyForRow(row store.Session, localMachine string) string {
	key, _ := fleetKey(row, localMachine)
	return key
}

// fleetRowsFrom turns stored sessions into the rows a window shows, with the
// key a client uses and where that key points.
func (f *Fleet) fleetRowsFrom(rows []store.Session, groups map[string]store.WorkspaceGroup) ([]FleetRow, map[string]fleetRoute, map[string]store.Session) {
	out := make([]FleetRow, 0, len(rows))
	routes := make(map[string]fleetRoute, len(rows))
	stored := make(map[string]store.Session, len(rows))
	paths := f.workspacePaths()
	for _, row := range rows {
		key, route := fleetKey(row, f.cfg.Machine)
		item := FleetRow{Key: key, Session: row}
		if row.WorkspaceOverride == local.WorkspaceOverrideNone {
			item.Session.Workspace, item.Session.WorkspaceID = "", ""
		} else if group, ok := groups[row.WorkspaceID]; ok {
			item.WorkspaceGroup, item.WorkspaceGroupID = group.Name, group.ID
		} else if member, ok := workspaceUnder(paths[row.Machine], row.CWD); ok && row.Machine != f.cfg.Machine {
			// A row uploaded before its machine reported its registry names no
			// workspace. The server knows which directory on that machine is one,
			// so the row still groups instead of falling into a directory.
			item.Session.Workspace, item.Session.WorkspaceID = member.Name, member.Key
			if group, found := groups[member.Key]; found {
				item.WorkspaceGroup, item.WorkspaceGroupID = group.Name, group.ID
			}
		}
		out = append(out, item)
		routes[key] = route
		stored[key] = row
	}
	return out, routes, stored
}

// workspacePaths lists the server's machine workspaces by machine, the deepest
// directory first, so a row whose upload named no workspace can still be placed.
func (f *Fleet) workspacePaths() map[string][]store.WorkspaceRef {
	f.remoteMu.RLock()
	groups := f.remoteGroups
	f.remoteMu.RUnlock()
	out := map[string][]store.WorkspaceRef{}
	for _, group := range groups {
		for _, member := range group.Members {
			if member.Machine == "" {
				continue
			}
			for _, p := range member.AllPaths() {
				entry := member
				entry.Path = p
				out[member.Machine] = append(out[member.Machine], entry)
			}
		}
	}
	for _, members := range out {
		slices.SortStableFunc(members, func(a, b store.WorkspaceRef) int {
			return len(b.Path) - len(a.Path)
		})
	}
	return out
}

// workspaceUnder returns the member whose directory holds cwd.
func workspaceUnder(members []store.WorkspaceRef, cwd string) (store.WorkspaceRef, bool) {
	for _, member := range members {
		if store.UnderDir(cwd, member.Path) {
			return member, true
		}
	}
	return store.WorkspaceRef{}, false
}

// rememberFleetRows records where fresh keys point, so a read or control call
// finds them without the window having to list first.
func (f *Fleet) rememberFleetRows(routes map[string]fleetRoute, stored map[string]store.Session) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for key, route := range routes {
		if f.routes == nil {
			f.routes = map[string]fleetRoute{}
		}
		f.routes[key] = route
		if f.rows == nil {
			f.rows = map[string]store.Session{}
		}
		f.rows[key] = stored[key]
	}
}

// forgetFleetRows drops keys the feed no longer sends, so a control request by
// an old key does not reach a session under a row the window no longer shows.
func (f *Fleet) forgetFleetRows(keys []string) {
	if len(keys) == 0 {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, key := range keys {
		delete(f.routes, key)
		delete(f.rows, key)
	}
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
	if f.gatewayConnected() {
		return
	}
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
	// A settings change while this fetch runs must not repopulate the cache
	// with rows from the server that was just replaced.
	f.remoteCfgMu.RLock()
	backend, gen := f.remote, f.remoteGen
	f.remoteCfgMu.RUnlock()
	if backend == nil {
		f.remoteMu.Lock()
		f.remoteSyncing = false
		f.remoteMu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), remoteQueryTimeout)
	defer cancel()
	rows, _, err := backend.List(ctx, store.SessionQuery{})
	if err == nil {
		var archived []store.Session
		archived, _, err = backend.List(ctx, store.SessionQuery{Archived: true})
		rows = append(rows, archived...)
	}
	if f.rejectRemoteCache(ctx, gen, err) {
		return
	}
	if err == nil {
		f.authorizeRemoteCache(gen)
	}
	var groups []store.WorkspaceGroup
	groupErr := error(nil)
	if workspace, ok := backend.(workspaceBackend); ok {
		groups, groupErr = workspace.Workspaces(ctx)
	}
	f.remoteCfgMu.RLock()
	if f.remoteGen != gen || f.remoteRejected {
		f.remoteCfgMu.RUnlock()
		return
	}
	f.remoteMu.Lock()
	if err == nil {
		f.remoteRows = rows
		f.remoteSynced = true
	}
	groupsChanged := groupErr == nil && !reflect.DeepEqual(f.remoteGroups, groups)
	if groupErr == nil {
		f.remoteGroups = groups
	}
	f.remoteListErr = err
	f.remoteSyncing = false
	f.remoteMu.Unlock()
	f.remoteCfgMu.RUnlock()
	if err == nil {
		f.saveRemoteCache(ctx, gen, cacheSessions, "", rows, 1)
	}
	if groupErr == nil {
		f.saveRemoteCache(ctx, gen, cacheGroups, "", groups, 1)
	}
	// This path is the fallback when the gateway cannot push; the feed still
	// has to hear that new rows arrived. That is the remote feed only: the
	// rows this machine lists did not change, and a local list notice would
	// make every open window rebuild all of them on each fallback refresh.
	f.remoteFeed.wake()
	if groupsChanged {
		// A group decides how a local row is grouped, so its rows did change.
		f.bus.PublishList()
	}
}

// workspacesByKey maps a machine workspace's own ID to the server workspace it
// belongs to. The server keeps one key in one group, so the machine part of a
// member is not needed to find it.
func (f *Fleet) workspacesByKey() map[string]store.WorkspaceGroup {
	f.remoteMu.RLock()
	defer f.remoteMu.RUnlock()
	return groupsByKey(f.remoteGroups)
}

func groupsByKey(groups []store.WorkspaceGroup) map[string]store.WorkspaceGroup {
	out := map[string]store.WorkspaceGroup{}
	for _, group := range groups {
		for _, member := range group.Members {
			out[member.Key] = group
		}
	}
	return out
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
	// Remote mode off means this machine is the whole source, without a
	// gateway note in the footer.
	if !f.remoteConfigured() {
		return status
	}
	f.remoteMu.RLock()
	synced := f.remoteSynced
	f.remoteMu.RUnlock()
	if remoteErr != nil || (f.remoteClient() == nil && f.remoteError() != nil) {
		return status + " · 网关读取失败"
	}
	if f.remoteClient() == nil {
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
	return f.ReadWindow(ctx, key, 0, false)
}

func (f *Fleet) ReadWindow(ctx context.Context, key string, tail int, cached bool) (store.Transcript, error) {
	if tail < 0 {
		return store.Transcript{}, errors.New("无效的历史窗口")
	}
	r, ok := f.readRoute(ctx, key)
	if !ok {
		return store.Transcript{}, fmt.Errorf("未知 session %s", key)
	}
	if r.kind != fleetRemote {
		p := ConversationRead{ID: key, Raw: true, Tail: tail}
		if cached {
			return f.conversations.cachedWindow(ctx, p)
		}
		return f.conversations.Read(ctx, p)
	}
	if cached {
		var window store.Transcript
		f.loadRemoteCache(ctx, cacheHistory, key, &window)
		f.loadRemoteCache(ctx, cacheResultWindow, key, &window.ResultSummaries)
		if tail > 0 && len(window.Events) > tail {
			window.Events = window.Events[len(window.Events)-tail:]
			window.HasEarlier, window.Previous = true, 0
		}
		return window, nil
	}
	if tail > 0 {
		return f.fetchRemoteWindow(ctx, key, r, tail)
	}
	if f.remoteClient() == nil {
		return store.Transcript{}, f.remoteUnavailable("读取远端 session")
	}
	// Two reads of one conversation can overlap, such as a poll and the read
	// after a send. They share one cursor, so they take turns.
	lock := f.readLock(key)
	lock.Lock()
	defer lock.Unlock()
	rctx, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
	defer cancel()
	return f.readRemote(rctx, key, r)
}

// readRemote serves a remote conversation from its cursor: the first read
// fetches the history, later ones only the events appended since. A transcript
// the server replaced starts earlier than the kept one, so the read starts over
// instead of appending a second copy.
func (f *Fleet) readRemote(ctx context.Context, key string, r fleetRoute) (store.Transcript, error) {
	ref := store.Ref{Machine: r.machine, Engine: r.engine, NativeID: r.native}
	cached := f.cachedTranscript(key)
	after := int64(0)
	if cached != nil {
		after = cached.next
	}
	client := f.remoteClient()
	if client == nil {
		return store.Transcript{}, f.remoteUnavailable("读取远端 session")
	}
	page, err := client.Read(ctx, fleet.ReadParams{Ref: ref, Raw: true, After: after, SkipCanonical: true})
	if err != nil {
		return store.Transcript{}, err
	}
	events := page.Events
	if cached != nil && resetsTranscript(cached.events, events) {
		page, err = client.Read(ctx, fleet.ReadParams{Ref: ref, Raw: true, SkipCanonical: true})
		if err != nil {
			return store.Transcript{}, err
		}
		cached, events = nil, page.Events
	}
	if cached != nil {
		events = append(cached.events, events...)
	}
	f.keepTranscript(key, &remoteTranscript{events: events, next: page.Next, used: time.Now()})
	page.Events = engine.Canonicalize(events)
	return page, nil
}

// resetsTranscript reports whether a page starts before what is already kept.
// A reparse deletes and re-inserts a session's events under new row ids, so a
// cursor read would return the whole conversation again rather than a suffix.
func resetsTranscript(kept, page []engine.Event) bool {
	return len(kept) > 0 && len(page) > 0 && page[0].Time.Before(kept[len(kept)-1].Time)
}

func (f *Fleet) cachedTranscript(key string) *remoteTranscript {
	f.transcriptsMu.Lock()
	defer f.transcriptsMu.Unlock()
	return f.transcripts[key]
}

func (f *Fleet) keepTranscript(key string, t *remoteTranscript) {
	f.transcriptsMu.Lock()
	defer f.transcriptsMu.Unlock()
	if f.transcripts == nil {
		f.transcripts = map[string]*remoteTranscript{}
	}
	if _, ok := f.transcripts[key]; !ok && len(f.transcripts) >= remoteTranscriptLimit {
		oldest, oldestAt := "", time.Time{}
		for k, cached := range f.transcripts {
			if oldest == "" || cached.used.Before(oldestAt) {
				oldest, oldestAt = k, cached.used
			}
		}
		delete(f.transcripts, oldest)
	}
	f.transcripts[key] = t
}

// readLock returns the lock that serializes reads of one conversation.
func (f *Fleet) readLock(key string) *sync.Mutex {
	f.readLocksMu.Lock()
	defer f.readLocksMu.Unlock()
	if f.readLocks == nil {
		f.readLocks = map[string]*sync.Mutex{}
	}
	lock, ok := f.readLocks[key]
	if !ok {
		lock = &sync.Mutex{}
		f.readLocks[key] = lock
	}
	return lock
}

// Follow streams a conversation: a local one from this machine's store, a
// remote one from the gateway's push stream. The window subscribes the
// conversation it is showing rather than polling it.
func (f *Fleet) Follow(ctx context.Context, p ConversationFollow, send func(ConversationUpdate) error) error {
	if p.Tail < 0 {
		return errors.New("无效的历史窗口")
	}
	r, ok := f.readRoute(ctx, p.ID)
	if ok && r.kind == fleetRemote {
		return f.followRemote(ctx, p, r, send)
	}
	return f.conversations.Follow(ctx, p, send)
}

func (f *Fleet) ReadEarlier(ctx context.Context, key string, before int64, tail int) (store.Transcript, error) {
	if before <= 0 || tail <= 0 || tail > streamproto.MaxWatchTail {
		return store.Transcript{}, store.ErrHistoryCursor
	}
	r, ok := f.readRoute(ctx, key)
	if !ok {
		return store.Transcript{}, fmt.Errorf("未知 session %s", key)
	}
	if r.kind == fleetRemote {
		f.remoteCfgMu.RLock()
		client, gen := f.remote, f.remoteGen
		f.remoteCfgMu.RUnlock()
		if client == nil {
			return store.Transcript{}, f.remoteUnavailable("读取远端历史消息")
		}
		page, err := client.Read(ctx, fleet.ReadParams{
			Ref:    store.Ref{Machine: r.machine, Engine: r.engine, NativeID: r.native},
			Before: before, Tail: tail, Raw: true, Window: true, SkipCanonical: true,
		})
		if f.remoteGeneration() != gen {
			return store.Transcript{}, f.remoteUnavailable("远程配置已更改")
		}
		if gatewayclient.IsStatus(err, http.StatusConflict) || err == nil && page.Next >= before {
			return store.Transcript{}, store.ErrHistoryCursor
		}
		return page, err
	}
	page, err := f.conversations.cachedWindow(ctx, ConversationRead{ID: key, Before: before, Raw: true, Tail: tail})
	if err != nil {
		return page, err
	}
	q := f.resultQueries()
	seen := map[string]bool{}
	var conversation session.Conversation
	for _, event := range page.Events {
		turn := event.TurnID
		if !strings.HasPrefix(turn, "turn_") || seen[turn] {
			continue
		}
		if len(seen) == 0 {
			conversation, err = q.resolve(ctx, key)
			if err != nil {
				break
			}
		}
		seen[turn] = true
		if result, err := q.summary(ctx, conversation, turn, turnreview.Query{}); err == nil {
			page.ResultSummaries = append(page.ResultSummaries, turnresult.Update{TurnID: turn, Result: result})
		}
	}
	return page, nil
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
	client := f.remoteClient()
	if client == nil {
		return nil, f.remoteUnavailable("读取机器 " + machine + " 的 agent")
	}
	rctx, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
	defer cancel()
	info, err := client.Machine(rctx, machine)
	if err != nil {
		return nil, err
	}
	out := make([]FleetEngine, 0, len(info.CLIs))
	for _, cli := range info.CLIs {
		if !cli.Installed {
			continue
		}
		entry := fleetEngine(cli, info)
		out = append(out, entry)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("机器 %s 没有上报可用的 agent", machine)
	}
	return out, nil
}

const enginesProbeTimeout = 25 * time.Second

func (f *Fleet) localEngines(ctx context.Context) ([]FleetEngine, error) {
	if f.db != nil {
		if info, found, err := f.db.MachineInfo(ctx); err == nil && found {
			if len(info.CLIs) == 0 {
				return nil, errors.New("没有找到可用的 agent CLI")
			}
			out := make([]FleetEngine, 0, len(info.CLIs))
			for _, cli := range info.CLIs {
				out = append(out, fleetEngine(cli, info))
			}
			return out, nil
		}
	}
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
			ID: id, Name: driver.DisplayName(), Installed: true, Path: bin,
			Efforts: driver.Capabilities().Efforts,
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

// fleetEngine maps one reported CLI, installed or not, to the settings shape.
func fleetEngine(cli store.CLI, info store.MachineInfo) FleetEngine {
	entry := FleetEngine{
		ID: cli.CLI, Name: cli.Name, Installed: cli.Installed,
		Version: cli.Version, Path: cli.Path, Efforts: cli.Capabilities.Efforts, Skills: info.Skills[cli.CLI],
	}
	if catalog, ok := info.Models[cli.CLI]; ok {
		entry.DefaultModel = catalog.Default
		for _, model := range catalog.Models {
			if model.ID != "" {
				entry.Models = append(entry.Models, model.ID)
			}
		}
	}
	return entry
}

// Agents lists every agent CLI a machine knows about, including ones it does
// not have installed, for the settings view. EnginesFor keeps only the ones a
// new conversation can start.
func (f *Fleet) Agents(ctx context.Context, machine string) ([]FleetEngine, error) {
	if machine == "" || machine == f.cfg.Machine {
		info, _, err := f.db.MachineInfo(ctx)
		if err != nil {
			return nil, err
		}
		installed := make(map[string]store.CLI, len(info.CLIs))
		for _, cli := range info.CLIs {
			installed[cli.CLI] = cli
		}
		out := make([]FleetEngine, 0, len(engine.All()))
		for _, driver := range engine.All() {
			if cli, ok := installed[driver.ID()]; ok {
				out = append(out, fleetEngine(cli, info))
			} else {
				out = append(out, FleetEngine{ID: driver.ID(), Name: driver.DisplayName()})
			}
		}
		return out, nil
	}
	var catalog cachedCatalog
	if !f.loadRemoteCache(ctx, cacheCatalog, machine, &catalog) {
		return nil, nil
	}
	out := make([]FleetEngine, 0, len(catalog.Info.CLIs))
	for _, cli := range catalog.Info.CLIs {
		out = append(out, fleetEngine(cli, catalog.Info))
	}
	return out, nil
}

// Machines lists this machine and every machine the gateway reports, with how
// many sessions each one holds.
func (f *Fleet) Machines(ctx context.Context) ([]FleetMachine, error) {
	list, err := f.List(ctx)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	updated := map[string]time.Time{}
	for _, row := range list.Rows {
		name := row.Machine
		if name == "" {
			name = f.cfg.Machine
		}
		counts[name]++
		if row.Updated.After(updated[name]) {
			updated[name] = row.Updated
		}
	}
	out := []FleetMachine{{
		Name: f.cfg.Machine, Local: true, Online: true,
		Sessions: counts[f.cfg.Machine], Updated: updated[f.cfg.Machine],
	}}
	var remote []store.MachineStatus
	f.loadRemoteCache(ctx, cacheMachines, "", &remote)
	seen := map[string]bool{f.cfg.Machine: true}
	for _, m := range remote {
		if m.Machine == f.cfg.Machine {
			continue
		}
		seen[m.Machine] = true
		out = append(out, FleetMachine{
			Name: m.Machine, Online: m.Online && time.Since(m.LastSeen) < store.OfflineAfter, LastSeen: m.LastSeen,
			Sessions: counts[m.Machine], Updated: updated[m.Machine],
		})
	}
	for name := range counts {
		if seen[name] {
			continue
		}
		out = append(out, FleetMachine{Name: name, Sessions: counts[name], Updated: updated[name]})
	}
	sortMachines(out)
	return out, nil
}

func sortMachines(list []FleetMachine) {
	slices.SortStableFunc(list, func(a, b FleetMachine) int {
		if a.Local != b.Local {
			if a.Local {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Name, b.Name)
	})
}

// Usage merges this machine's token totals with the gateway-wide report. The
// gateway's rows already include this machine when its daemon uploads there,
// so rows are keyed by machine, engine, model and hour to avoid double count.
func (f *Fleet) Usage(ctx context.Context, opts store.UsageOptions) ([]store.UsageRow, error) {
	// The local database and the gateway are independent, and each can take
	// a second on a large history: read them at the same time.
	type localResult struct {
		rows []store.UsageRow
		err  error
	}
	localc := make(chan localResult, 1)
	go func() {
		rows, err := f.db.Usage(ctx, opts)
		localc <- localResult{rows, err}
	}()
	client := f.remoteClient()
	var remote []store.UsageRow
	if client != nil {
		rctx, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
		remote, _ = client.Usage(rctx, opts)
		cancel()
	}
	local := <-localc
	if local.err != nil {
		return nil, local.err
	}
	if client == nil {
		return local.rows, nil
	}
	localRows := local.rows
	type key struct {
		at      int64
		machine string
		engine  string
		model   string
		project string
		long    bool
	}
	merged := map[key]store.UsageRow{}
	order := make([]key, 0, len(remote)+len(localRows))
	add := func(row store.UsageRow) {
		// Both reports group by project, so it must be part of the identity;
		// otherwise an hour's rows for different projects overwrite each other.
		k := key{row.Time.Unix(), row.Machine, row.Engine, row.Model, row.Project, row.LongContext}
		if _, ok := merged[k]; !ok {
			order = append(order, k)
		}
		merged[k] = row
	}
	// The gateway report is the complete one; local rows add a machine whose
	// daemon has not uploaded yet.
	for _, row := range remote {
		add(row)
	}
	for _, row := range localRows {
		if row.Machine == "" {
			row.Machine = f.cfg.Machine
		}
		add(row)
	}
	out := make([]store.UsageRow, 0, len(order))
	for _, k := range order {
		out = append(out, merged[k])
	}
	slices.SortFunc(out, func(a, b store.UsageRow) int { return a.Time.Compare(b.Time) })
	return out, nil
}

// NewSession starts a new managed session with its first message.
func (f *Fleet) NewSession(ctx context.Context, req FleetNewSession) (FleetSendResult, error) {
	machine := strings.TrimSpace(req.Machine)
	if req.RequestID == "" || (machine != "" && machine != f.cfg.Machine) {
		return f.newSession(ctx, req)
	}
	req.Machine = f.cfg.Machine
	// Complete the readiness check before recording the outcome. A retry can
	// reuse this receipt even if the first caller timed out while waiting.
	return f.recordSend(ctx, "", req.RequestID, req, func(ctx context.Context) (FleetSendResult, error) {
		return f.newSession(ctx, req)
	})
}

func (f *Fleet) newSession(ctx context.Context, req FleetNewSession) (FleetSendResult, error) {
	text := strings.TrimSpace(req.Text)
	if req.Engine == "" {
		return FleetSendResult{}, errors.New("新对话需要一个 agent")
	}
	machine := strings.TrimSpace(req.Machine)
	remote := machine != "" && machine != f.cfg.Machine
	if text == "" && len(req.Images) == 0 {
		return FleetSendResult{}, errors.New("新对话需要一条消息")
	}
	dir, ws := strings.TrimSpace(req.Dir), strings.TrimSpace(req.Workspace)
	if dir == "" && ws == "" {
		return FleetSendResult{}, errors.New("新对话需要一个目录或 workspace")
	}
	if remote {
		return f.newRemoteSession(ctx, machine, req)
	}
	if text == "" {
		text = engine.ImageOnlyPrompt
	}
	req.Images = cacheDesktopImages(req.Images)
	started, err := f.manager.Run(ctx, session.RunParams{
		Engine:    req.Engine,
		CWD:       dir,
		Workspace: ws,
		Worktree:  strings.TrimSpace(req.Worktree),
		Settings: session.SessionSettings{
			Model:  strings.TrimSpace(req.Model),
			Effort: strings.TrimSpace(req.Effort),
		},
		Turn: session.TurnSpec{Prompt: text, Images: req.Images},
	})
	if err != nil {
		return FleetSendResult{}, err
	}
	// The caller lists after starting and sees the row anyway; another window
	// or a feed does not, and would wait for the one-minute alignment.
	f.bus.PublishList()
	return FleetSendResult{Key: started.ID, Mode: "started", ManagedID: started.ID, Kind: "managed", TurnID: started.TurnID}, nil
}

func (f *Fleet) newRemoteSession(ctx context.Context, machine string, req FleetNewSession) (FleetSendResult, error) {
	client := f.remoteClient()
	if client == nil {
		return FleetSendResult{}, f.remoteUnavailable("在机器 " + machine + " 上新建对话")
	}
	command := store.Command{
		Kind: "run", Engine: req.Engine, CWD: strings.TrimSpace(req.Dir), Workspace: strings.TrimSpace(req.Workspace), Worktree: strings.TrimSpace(req.Worktree),
		Prompt: strings.TrimSpace(req.Text), Images: req.Images, Model: strings.TrimSpace(req.Model), Effort: strings.TrimSpace(req.Effort),
	}
	if err := f.uploadDesktopImages(ctx, machine, &command, req.RequestID); err != nil {
		return FleetSendResult{}, err
	}
	out, err := client.Dispatch(ctx, machine, command)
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
		rows, _, listErr := client.List(ctx, store.SessionQuery{Machine: machine})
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
	return FleetSendResult{Key: key, Mode: "started", ManagedID: started.ID, Kind: "remote", TurnID: started.TurnID}, nil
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
		prompt = engine.ImageOnlyPrompt
	}
	r, row, ok := f.lookup(req.Key)
	if !ok {
		return FleetSendResult{}, fmt.Errorf("未知 session %s", req.Key)
	}
	if r.kind != fleetRemote && req.RequestID != "" {
		return f.recordSend(ctx, req.Key, req.RequestID, req, func(ctx context.Context) (FleetSendResult, error) {
			return f.continueSend(ctx, req, r, row, prompt)
		})
	}
	return f.continueSend(ctx, req, r, row, prompt)
}

func (f *Fleet) continueSend(ctx context.Context, req FleetSend, r fleetRoute, row store.Session, prompt string) (FleetSendResult, error) {
	if r.kind != fleetRemote {
		req.Images = cacheDesktopImages(req.Images)
	}
	switch r.kind {
	case fleetManaged:
		sent, err := f.manager.Send(ctx, session.SendParams{
			ID:        r.managed,
			Turn:      session.TurnSpec{Prompt: prompt, Images: req.Images},
			Change:    changeOf(req.Model, req.Effort),
			QueueOnly: req.Queue || req.RequestID != "",
		})
		if err == nil {
			// The turn or its queue changed before the worker wrote anything.
			f.publishConversation(req.Key)
			return FleetSendResult{Key: req.Key, Mode: sent.Mode, TurnID: sent.TurnID, Kind: "managed"}, nil
		}
		// A paused session resumes its native conversation under a new managed
		// session, the same way a collected one is adopted.
		if !errors.Is(err, session.ErrStopped) || r.native == "" || r.cwd == "" {
			return FleetSendResult{}, err
		}
		started, runErr := f.manager.Run(ctx, session.RunParams{
			Engine: r.engine, CWD: r.cwd, Resume: r.native, Force: true,
			AcceptOnLaunch: req.RequestID != "",
			Settings:       session.SessionSettings{Model: req.Model, Effort: req.Effort},
			Turn:           session.TurnSpec{Prompt: prompt, Images: req.Images},
		})
		if runErr != nil {
			return FleetSendResult{}, runErr
		}
		f.adopt(req.Key, r, row, started)
		return FleetSendResult{Key: req.Key, Mode: "started", Kind: "managed", ManagedID: started.ID, TurnID: started.TurnID}, nil

	case fleetLocal:
		if r.native == "" {
			return FleetSendResult{}, errors.New("这个 session 没有原生 ID，无法接管")
		}
		if r.cwd == "" {
			return FleetSendResult{}, errors.New("这个 session 没有工作目录，无法接管")
		}
		started, err := f.manager.Run(ctx, session.RunParams{
			Engine: r.engine, CWD: r.cwd, Resume: r.native, Force: r.engine == "codex",
			AcceptOnLaunch: req.RequestID != "",
			Settings:       session.SessionSettings{Model: req.Model, Effort: req.Effort},
			Turn:           session.TurnSpec{Prompt: prompt, Images: req.Images},
		})
		if err != nil {
			return FleetSendResult{}, err
		}
		f.adopt(req.Key, r, row, started)
		return FleetSendResult{Key: req.Key, Mode: "started", Kind: "managed", ManagedID: started.ID, TurnID: started.TurnID}, nil

	case fleetRemote:
		client := f.remoteClient()
		if client == nil {
			return FleetSendResult{}, f.remoteUnavailable("向远端 session 发送")
		}
		command := store.Command{
			Kind: "send", ID: r.managed, Engine: r.engine, NativeID: r.native,
			Text: prompt, Images: req.Images,
			Model: req.Model, Effort: req.Effort, Queue: req.Queue,
		}
		if r.managed == "" && len(req.Images) == 0 && req.RequestID == "" {
			if r.cwd == "" {
				return FleetSendResult{}, errors.New("这个远端 session 没有工作目录，无法接管")
			}
			command = store.Command{
				Kind: "run", Engine: r.engine, CWD: r.cwd, Resume: r.native, Force: r.engine == "codex",
				Prompt: prompt, Images: req.Images, Model: req.Model, Effort: req.Effort,
			}
		}
		if err := f.uploadDesktopImages(ctx, r.machine, &command, req.RequestID); err != nil {
			return FleetSendResult{}, err
		}
		out, err := client.Dispatch(ctx, r.machine, command)
		if err != nil {
			if req.RequestID != "" && gatewayclient.SendOutcomeUnknown(err) {
				err = fmt.Errorf("%w: %v", store.ErrSendUnknown, err)
			}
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
			if req.RequestID != "" && turnID == "" {
				return FleetSendResult{}, store.ErrSendUnknown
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
		f.bus.PublishList()
		return FleetSendResult{Key: req.Key, Mode: mode, TurnID: turnID, Kind: "remote"}, nil
	}
	return FleetSendResult{}, fmt.Errorf("未知 session %s", req.Key)
}

// publishConversation wakes a follower after a control action changed the
// session. The list row changes too, so it is marked in the same notice.
func (f *Fleet) publishConversation(key string) {
	if key != "" {
		f.bus.PublishConversations(key)
	}
}

func (f *Fleet) adopt(key string, r fleetRoute, row store.Session, started session.Session) {
	defer f.publishConversation(key)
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

// Queued returns the actual queue on the machine that owns the session.
func (f *Fleet) Queued(ctx context.Context, key string) ([]store.QueuedMessage, error) {
	r, _, ok := f.lookup(key)
	if !ok {
		return nil, fmt.Errorf("未知 session %s", key)
	}
	switch {
	case r.kind == fleetManaged:
		return f.manager.Queued(r.managed)
	case r.kind == fleetRemote && r.managed != "":
		client := f.remoteClient()
		if client == nil {
			return nil, f.remoteUnavailable("读取排队消息")
		}
		out, err := client.Dispatch(ctx, r.machine, store.Command{
			Kind: "queue", ID: r.managed, Engine: r.engine, NativeID: r.native,
		})
		if err != nil {
			return nil, err
		}
		var items []store.QueuedMessage
		err = json.Unmarshal([]byte(out), &items)
		return items, err
	default:
		return []store.QueuedMessage{}, nil
	}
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
		f.publishConversation(key)
		return FleetSendResult{Key: key, Mode: sent.Mode, TurnID: sent.TurnID, Kind: "managed"}, nil
	case fleetRemote:
		client := f.remoteClient()
		if client == nil {
			return FleetSendResult{}, f.remoteUnavailable("向远端 session 发送")
		}
		out, err := client.Dispatch(ctx, r.machine, store.Command{
			Kind: "steer", ID: r.managed, Engine: r.engine, NativeID: r.native, TurnID: turnID,
		})
		if err != nil {
			return FleetSendResult{}, err
		}
		var receipt session.SendResult
		if err = json.Unmarshal([]byte(out), &receipt); err != nil {
			return FleetSendResult{}, fmt.Errorf("读取远端回执: %w", err)
		}
		f.bus.PublishList()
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
		if err := f.manager.RemoveQueued(ctx, r.managed, turnID); err != nil {
			return err
		}
		f.publishConversation(key)
		return nil
	case fleetRemote:
		client := f.remoteClient()
		if client == nil {
			return f.remoteUnavailable("修改远端排队消息")
		}
		if r.managed == "" {
			return errors.New("这个远端 session 没有托管进程，无法修改排队消息")
		}
		_, err := client.Dispatch(ctx, r.machine, store.Command{
			Kind: "remove", ID: r.managed, Engine: r.engine, NativeID: r.native, TurnID: turnID,
		})
		if err == nil {
			f.bus.PublishList()
		}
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
		if err == nil {
			f.publishConversation(key)
		}
		return err
	case fleetRemote:
		client := f.remoteClient()
		if client == nil {
			return f.remoteUnavailable("停止远端 session")
		}
		if r.managed == "" {
			return errors.New("这个远端 session 没有托管进程，无法停止")
		}
		_, err := client.Dispatch(ctx, r.machine, store.Command{
			Kind: "cancel", ID: r.managed, Engine: r.engine, NativeID: r.native, TurnID: turnID,
		})
		if err == nil {
			f.bus.PublishList()
		}
		return err
	default:
		return errors.New("这个 session 正在别的终端里运行，无法从这里停止")
	}
}

// Fork branches a session into a new managed one. at is the native message the
// branch keeps up to, empty for the end of the conversation.
func (f *Fleet) Fork(ctx context.Context, key, at, prompt string) (FleetSendResult, error) {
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
			Engine: r.engine, CWD: r.cwd, Resume: r.native, Fork: true, ForkAt: at, Name: name,
			Settings: session.SessionSettings{Model: row.Model, Effort: row.Effort},
			Turn:     session.TurnSpec{Prompt: prompt},
		})
		if err != nil {
			return FleetSendResult{}, err
		}
		f.publishConversation(started.ID)
		return FleetSendResult{Key: started.ID, Mode: "started", Kind: "managed", ManagedID: started.ID}, nil
	case fleetRemote:
		client := f.remoteClient()
		if client == nil {
			return FleetSendResult{}, f.remoteUnavailable("向远端 session 分支")
		}
		if r.cwd == "" {
			return FleetSendResult{}, errors.New("这个远端 session 没有工作目录，无法分支")
		}
		if _, err := client.Dispatch(ctx, r.machine, store.Command{
			Kind: "run", Engine: r.engine, CWD: r.cwd, Resume: r.native,
			Fork: true, ForkAt: at, Name: name, Prompt: prompt, Model: row.Model, Effort: row.Effort,
		}); err != nil {
			return FleetSendResult{}, err
		}
		f.invalidateRemoteRefresh()
		f.bus.PublishList()
		return FleetSendResult{Key: key, Mode: "started", Kind: "remote"}, nil
	}
	return FleetSendResult{}, fmt.Errorf("未知 session %s", key)
}

// Compact summarizes a conversation's context through its CLI. The CLI runs it
// as a job of its own, so it waits behind a running turn instead of competing
// with it. A collected session has no managed run to compact: sending one
// message adopts it, and the command can be repeated then. The prompt is the
// instruction the CLI follows, where it accepts one.
func (f *Fleet) Compact(ctx context.Context, key, prompt string) (FleetSendResult, error) {
	r, ok := f.route(key)
	if !ok {
		return FleetSendResult{}, fmt.Errorf("未知 session %s", key)
	}
	switch r.kind {
	case fleetManaged:
		queued, err := f.manager.CompactWith(ctx, r.managed, prompt)
		if err != nil {
			return FleetSendResult{}, err
		}
		f.publishConversation(key)
		return FleetSendResult{Key: key, Mode: queued.Mode, TurnID: queued.TurnID, Kind: "managed"}, nil
	case fleetLocal:
		return FleetSendResult{}, errors.New("这个 session 还没有被 oneAgent 托管，先发送一条消息再压缩上下文")
	case fleetRemote:
		client := f.remoteClient()
		if client == nil {
			return FleetSendResult{}, f.remoteUnavailable("压缩远端 session")
		}
		if r.managed == "" {
			return FleetSendResult{}, errors.New("远端 session 还没有托管，先发送一条消息再压缩上下文")
		}
		out, err := client.Dispatch(ctx, r.machine, store.Command{
			Kind: "compact", ID: r.managed, Engine: r.engine, NativeID: r.native, Prompt: prompt,
		})
		if err != nil {
			return FleetSendResult{}, err
		}
		var queued session.SendResult
		if err = json.Unmarshal([]byte(out), &queued); err != nil {
			return FleetSendResult{}, fmt.Errorf("读取远端回执: %w", err)
		}
		f.invalidateRemoteRefresh()
		f.bus.PublishList()
		return FleetSendResult{Key: key, Mode: queued.Mode, TurnID: queued.TurnID, Kind: "remote"}, nil
	}
	return FleetSendResult{}, fmt.Errorf("未知 session %s", key)
}

// FleetQuota is what an agent's CLI reports about the account's subscription:
// the plan and how much of each quota window is used. A CLI that cannot report
// it has Supported false, and one that failed carries the reason in Error.
type FleetQuota struct {
	Engine    string               `json:"engine"`
	Supported bool                 `json:"supported"`
	Plan      string               `json:"plan,omitempty"`
	Windows   []engine.UsageWindow `json:"windows,omitempty"`
	Error     string               `json:"error,omitempty"`
}

// Quota asks an agent's CLI for the subscription usage without spending any of
// it. The CLI lives where the agent runs, so a remote machine answers through
// its command queue, and an older remote daemon that does not know the command
// reports that instead.
func (f *Fleet) Quota(ctx context.Context, engineID, machine string) (FleetQuota, error) {
	engineID = strings.TrimSpace(engineID)
	if engineID == "" {
		return FleetQuota{}, errors.New("读取额度需要先知道 agent")
	}
	if machine != "" && machine != f.cfg.Machine {
		client := f.remoteClient()
		if client == nil {
			return FleetQuota{}, f.remoteUnavailable("读取远端额度")
		}
		out, err := client.Dispatch(ctx, machine, store.Command{Kind: "usage", Engine: engineID})
		if err != nil {
			return FleetQuota{}, err
		}
		var quota FleetQuota
		if err = json.Unmarshal([]byte(out), &quota); err != nil {
			return FleetQuota{}, fmt.Errorf("读取远端额度: %w", err)
		}
		return quota, nil
	}
	reports, err := clis.Usage(ctx, clis.UsageParams{Name: engineID})
	if err != nil {
		return FleetQuota{}, err
	}
	if len(reports) == 0 {
		return FleetQuota{}, fmt.Errorf("未知 agent %s", engineID)
	}
	return quotaFromReport(reports[0]), nil
}

func quotaFromReport(report clis.UsageReport) FleetQuota {
	quota := FleetQuota{Engine: report.CLI, Supported: report.Supported, Error: report.Error}
	if report.Usage != nil {
		quota.Plan = report.Usage.Plan
		quota.Windows = report.Usage.Windows
	}
	return quota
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
	if err == nil {
		f.publishConversation(key)
	}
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
		f.publishConversation(key)
		return nil
	case fleetLocal:
		if f.db == nil {
			return errors.New("没有本地采集库")
		}
		if err := f.db.SetArchived(ctx, local.Key{Engine: r.engine, NativeID: r.native}, archived); err != nil {
			return err
		}
		f.publishConversation(key)
		return nil
	case fleetRemote:
		client := f.remoteClient()
		if client == nil {
			return f.remoteUnavailable("修改远端 session")
		}
		command := store.Command{Kind: "archive", Engine: r.engine, NativeID: r.native, Archived: archived}
		if r.managed != "" {
			command.ID = r.managed
		}
		rctx, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
		defer cancel()
		if _, err := client.Dispatch(rctx, r.machine, command); err != nil {
			return err
		}
		f.invalidateRemoteRefresh()
		f.bus.PublishList()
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
	slices.SortStableFunc(list, workspace.CompareOrder)
	groups := f.workspacesByKey()
	out := make([]FleetWorkspace, 0, len(list))
	for _, w := range list {
		item := FleetWorkspace{
			ID: w.ID, Name: w.Name, Path: w.Path,
			SourceProject: w.SourceProject, Pinned: w.Pinned, Position: w.Position,
		}
		for _, dir := range w.Directories() {
			item.Paths = append(item.Paths, dir.Path)
		}
		if group, ok := groups[w.ID]; ok {
			item.GroupID = group.ID
		}
		out = append(out, item)
	}
	return out, nil
}

// WorkspaceGroups reads the last synchronized workspace group snapshot.
func (f *Fleet) WorkspaceGroups(context.Context) ([]store.WorkspaceGroup, error) {
	if !f.remoteConfigured() {
		return nil, f.remoteUnavailable("读取服务器工作空间")
	}
	f.remoteMu.RLock()
	defer f.remoteMu.RUnlock()
	return slices.Clone(f.remoteGroups), nil
}

// MergeWorkspaces puts several server workspaces' machine workspaces under one.
// The server enforces that they share a git address.
func (f *Fleet) MergeWorkspaces(ctx context.Context, ids []string, name string) (store.WorkspaceGroup, error) {
	f.remoteCfgMu.RLock()
	backend, ok := f.remote.(workspaceBackend)
	gen := f.remoteGen
	on := f.remoteOn
	f.remoteCfgMu.RUnlock()
	if !ok || !on {
		return store.WorkspaceGroup{}, f.remoteUnavailable("合并工作空间")
	}
	ctx, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
	defer cancel()
	group, err := backend.MergeWorkspaces(ctx, ids, name)
	if err != nil {
		return store.WorkspaceGroup{}, err
	}
	// The next list must not group by the groups that no longer exist.
	f.refreshWorkspaceGroups(ctx, backend, gen)
	return group, nil
}

func (f *Fleet) CreateWorkspace(_ context.Context, name, path string) error {
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		return err
	}
	if _, err = registry.Create(name, path); err != nil {
		return err
	}
	f.reportMachine()
	return nil
}

func (f *Fleet) SaveWorkspaceDirectories(_ context.Context, req FleetWorkspaceDirectories) error {
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		return err
	}
	if req.Create {
		_, err = registry.CreateDirectories(req.Name, req.Paths)
	} else {
		err = registry.SetDirectories(req.Name, req.Paths)
	}
	if err != nil {
		return err
	}
	f.reportMachine()
	return nil
}

func (f *Fleet) RenameWorkspace(_ context.Context, oldName, newName string) error {
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		return err
	}
	if err = registry.Rename(oldName, newName); err != nil {
		return err
	}
	f.reportMachine()
	return nil
}

func (f *Fleet) RemoveWorkspace(_ context.Context, name string) error {
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		return err
	}
	if err = registry.Remove(name); err != nil {
		return err
	}
	f.reportMachine()
	return nil
}

func (f *Fleet) SetWorkspacePinned(_ context.Context, name string, pinned bool) error {
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		return err
	}
	if err = registry.SetPinned(name, pinned); err != nil {
		return err
	}
	f.reportMachine()
	return nil
}

func (f *Fleet) MoveWorkspace(_ context.Context, name string, delta int) error {
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		return err
	}
	if err = registry.Move(name, delta); err != nil {
		return err
	}
	f.reportMachine()
	return nil
}

func (f *Fleet) ConvertProjectToWorkspace(_ context.Context, engineName, projectID, name, fallbackPath string) (FleetWorkspace, error) {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return FleetWorkspace{}, errors.New("project id cannot be empty")
	}
	var paths []string
	if engineName == "" || engineName == "codex" {
		paths = engine.CodexProjectRoots(projectID)
	}
	if len(paths) == 0 && strings.TrimSpace(fallbackPath) != "" {
		paths = []string{strings.TrimSpace(fallbackPath)}
	}
	if len(paths) == 0 {
		return FleetWorkspace{}, errors.New("project has no local directories to register")
	}
	if strings.TrimSpace(name) == "" {
		name = filepath.Base(filepath.Clean(paths[0]))
	}
	sourceProject := projectID
	if engineName != "" {
		sourceProject = engineName + ":" + projectID
	}
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		return FleetWorkspace{}, err
	}
	w, err := registry.CreateFromProject(name, sourceProject, paths)
	if err != nil {
		return FleetWorkspace{}, err
	}
	f.reportMachine()
	item := FleetWorkspace{
		ID: w.ID, Name: w.Name, Path: w.Path,
		SourceProject: w.SourceProject, Pinned: w.Pinned, Position: w.Position,
	}
	for _, dir := range w.Directories() {
		item.Paths = append(item.Paths, dir.Path)
	}
	return item, nil
}

func (f *Fleet) SetSessionWorkspaceOverride(ctx context.Context, key, workspaceID string) error {
	if f.db == nil {
		return errors.New("local store is unavailable")
	}
	if err := f.db.SetWorkspaceOverride(ctx, key, workspaceID); err != nil {
		return err
	}
	f.invalidateLocalRows()
	f.bus.PublishList()
	return nil
}

// reportMachine sends the registry to the server in the background. The next
// upload pass picks up the marked machine report, so a workspace created in the
// window can be merged right away.
func (f *Fleet) reportMachine() {
	f.invalidateLocalRows()
	f.bus.PublishList()
	if f.refresh == nil {
		return
	}
	go func() { _ = f.refresh(context.Background()) }()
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
	if err := f.remoteError(); err != nil {
		return fmt.Errorf("无法%s: %w", action, err)
	}
	if f.remoteAddress() != "" {
		return fmt.Errorf("无法%s: 远程模式已关闭", action)
	}
	return fmt.Errorf("无法%s: 未配置网关", action)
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
