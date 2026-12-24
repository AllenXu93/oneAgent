//go:build darwin || linux

package daemon

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/fleet"
	"github.com/AllenXu93/oneAgent/gatewayclient"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

// remoteQueryTimeout bounds one query against the gateway, so a network that
// silently drops packets cannot hold a window open forever.
const remoteQueryTimeout = 10 * time.Second

// remoteRefreshEvery keeps repeated list calls from hammering a gateway that
// is slow or down; a cached list is fine for this long.
const remoteRefreshEvery = 15 * time.Second

// Fleet is the session API a local client (the desktop window, and later the
// CLI) sees. It answers from this machine's stores and reaches other machines
// through the gateway, so clients never open SQLite or Postgres themselves.
type Fleet struct {
	flagsMu       sync.Mutex
	flagsGen      int
	flagAttempts  map[string]flagAttempt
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
	// completionsWake is the same notice for the completion reader, which has
	// its own wait while remote mode is off. Two channels because a wake is
	// consumed by exactly one waiter.
	completionsWake chan struct{}
	// refresh reports the local machine and syncModels refreshes one local CLI.
	refresh           func(context.Context) error
	refreshWorkspaces func(context.Context) error
	syncModels        func(context.Context, string) (bool, error)
	onReviewChange    func()
	links             *localLinks
	reviewOps         chan reviewOp
	reviewDone        chan struct{}
	reviewStatuses    atomic.Pointer[map[string]reviewSummary]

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

func newFleet(cfg config.Config, cfgPath string, manager *session.Manager, db *local.Store, conversations *Conversations) *Fleet {
	f := &Fleet{
		reviewOps: make(chan reviewOp), reviewDone: make(chan struct{}),
		cfg: cfg, cfgPath: cfgPath, manager: manager, db: db, conversations: conversations,
		routes: map[string]fleetRoute{}, rows: map[string]store.Session{},
		localFeed: newWakeFeed(), remoteFeed: newWakeFeed(),
		gwWake:          make(chan struct{}, 1),
		completionsWake: make(chan struct{}, 1),
		gwWatches:       map[string]*remoteWatch{},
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
