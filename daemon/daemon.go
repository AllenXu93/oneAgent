//go:build darwin || linux

// Package daemon is the background task of a machine. Two loops that do not wait for
// each other move its sessions along a chain:
//
//	CLI session files --collector--> local store --uploader--> Sink (optional)
//
// The collector keeps working when the Sink is down, and the uploader catches up when it
// is back. A third loop runs the commands other machines send. Nothing here prints,
// reads os.Args or exits.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/testwait"
	"github.com/AllenXu93/oneAgent/pkg/clis"
	"github.com/AllenXu93/oneAgent/pkg/daemonctl"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/pkg/journalwatch"
	"github.com/AllenXu93/oneAgent/pkg/memory"
	"github.com/AllenXu93/oneAgent/pkg/workitem"
	"github.com/AllenXu93/oneAgent/pkg/workspace"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

const (
	syncEvery    = 5 * time.Second
	commandEvery = 2 * time.Second
	modelEvery   = 24 * time.Hour
	// Opening the Sink again after a failure waits retryMin, doubling up to retryMax.
	retryMin = 2 * time.Second
	retryMax = time.Minute
	// uploadMerge collects a burst of change notices into one upload pass, and
	// uploadMaxWait caps how long continuous writing may defer it.
	uploadMerge   = 200 * time.Millisecond
	uploadMaxWait = 5 * time.Second
	// uploadRetry is the fallback tick: a Sink that failed is tried again, and
	// a lost notice cannot leave the outbox waiting forever.
	uploadRetry = 30 * time.Second
)

// Options configures a daemon.
type Options struct {
	Config config.Config
	// ConfigPath is the file Config was read from. The settings page writes
	// the [remote] section back here. Empty means the default location.
	ConfigPath string
	// StateDir is the state directory. Empty means the default one.
	StateDir string
	// Open connects the Sink that receives the collected sessions. It is called again
	// after a failure, with a growing wait, and its error never stops collection. Nil
	// means local only. If the Sink is also a store.CommandSource, accept_commands can
	// use it. A Sink with a Close method is closed before it is opened again.
	Open func(ctx context.Context) (store.Sink, error)
	// Reparse reads every session file from the start again, replacing what was
	// stored. It is for a change in how a file is interpreted (a parser fix, or a
	// new field such as token usage), which an incremental pass cannot see: a file
	// that did not change is not read. SyncOnce applies it to its one pass.
	Reparse bool
	// Log receives progress and failures.
	Log io.Writer
}

type recordedSession struct {
	id, status, reason, name string
}

type daemon struct {
	watchMu       sync.Mutex
	cfg           config.Config
	cfgPath       string
	root          string
	db            *local.Store
	sessions      *session.Manager
	conversations *Conversations
	fleet         *Fleet
	commandWake   chan struct{}
	// bus wakes followers and maintenance loops after a write. Nil when this
	// daemon object only performs one pass (SyncOnce, Local).
	bus        *Bus
	journals   *journalWatch
	collection *collectionQueue
	work       *workitem.Service
	open       func(ctx context.Context) (store.Sink, error)
	log        io.Writer
	reparse    bool

	// Only the upload loop reads these. Yield background image checks when
	// a new pass is already queued, without consuming its wake.
	uploadWake  <-chan struct{}
	nextMissing local.ResultPending

	// The managed sessions as last recorded, so only a change writes.
	managed       map[local.Key]recordedSession
	recordedRoots map[string]struct{}

	mu                                  sync.Mutex
	sink                                store.Sink // nil until opened
	lastBeat                            time.Time
	summaryMissingProbes                map[string]summaryMissingBaseline
	imageRetry, summaryRetry, linkRetry resultRetry
	wait                                time.Duration
	retryAt                             time.Time
	// retryMin and retryMax are fields so that a test can shorten them.
	retryMin, retryMax time.Duration
	taskFeed           taskFeedCache
	// workspaceChanged reports this machine's registry again after a command
	// changed it, so the server sees the new directories without a restart.
	workspaceChanged func()
	machineInfoMu    sync.Mutex
	startupCLIs      map[string]cliFile
}

// Run collects this machine's sessions into its local store, uploads them to the Sink
// when Options.Open is set, and serves its commands, until ctx ends. A host embedding
// oneagent calls this from its own long-running process.
func Run(ctx context.Context, opts Options) error {
	if opts.Config.Remote.AcceptCommands && opts.Open == nil {
		return errors.New("accept_commands needs a backend that can queue commands: configure [database]")
	}
	begin := time.Now()
	d, release, err := start(opts)
	if err != nil {
		return err
	}
	defer release()
	raiseOpenFileLimit(d.log)
	startProfiling(d.log)
	fmt.Fprintf(d.log, "oneagent daemon: machine=%s accept_commands=%v upload=%v (store %s)\n", d.cfg.Machine, d.cfg.Remote.AcceptCommands, d.open != nil, time.Since(begin))
	firstCollect := make(chan struct{})
	// One bus carries the invalidation notices of every local writer.
	d.bus = newBus()
	d.collection = newCollectionQueue()
	service := newConversations(d.sessions, d.db)
	service.bus = d.bus
	service.cache = &conversationCache{pages: make(map[conversationPageKey]cachedConversationPage)}
	d.conversations = service
	fleetService := newFleet(d.cfg, d.cfgPath, d.sessions, d.db, service)
	fleetService.bus = d.bus
	fleetService.onReviewChange = d.invalidateTaskContext
	fleetService.links = d.openLocalLinks()
	d.fleet = fleetService
	assistantCtx, stopAssistant := context.WithCancel(ctx)
	defer stopAssistant()
	if h, err := d.newAssistantHost(assistantCtx, assistantResources()); err != nil {
		fmt.Fprintln(d.log, "assistant:", err)
	} else if h != nil {
		fleetService.assistant = h
		defer h.close()
	}
	if len(d.cfg.Work.Roots) != 0 {
		workDB, workErr := local.OpenWork(d.root)
		if workErr != nil {
			fmt.Fprintln(d.log, "local work database unavailable")
		} else {
			defer workDB.Close()
			d.work = workitem.NewScoped(workDB, func(path string) bool { return d.workPath(path, false) })
		}
	}
	// A cross-machine command that edits the registry must reach the server the
	// same way a change made in this machine's window does.
	d.workspaceChanged = fleetService.reportMachine
	// The journal watcher is process-wide; its failures belong in this log.
	journalwatch.SetLog(d.log)
	d.journals = newJournalWatch(d.bus, d.root, d.log)
	notifyInventory := func(ctx context.Context, before store.MachineInfo) {
		after, _, _ := d.db.MachineInfo(ctx)
		if fleetService.notifyInventoryChange(before, after) {
			d.bus.PublishList()
		}
	}
	fleetService.refresh = func(ctx context.Context) error {
		before, _, _ := d.db.MachineInfo(ctx)
		if err := d.probeAtStartup(ctx); err != nil {
			return err
		}
		notifyInventory(ctx, before)
		return nil
	}
	fleetService.refreshWorkspaces = func(ctx context.Context) error {
		d.machineInfoMu.Lock()
		defer d.machineInfoMu.Unlock()
		before, found, err := d.db.MachineInfo(ctx)
		if err != nil || !found {
			return err // The startup probe will include the current workspace registry.
		}
		info := before
		d.readWorkspaces(&info)
		if err := d.db.SetInfo(ctx, info); err != nil {
			return err
		}
		notifyInventory(ctx, before)
		return nil
	}
	fleetService.syncModels = func(ctx context.Context, agent string) (bool, error) {
		before, _, _ := d.db.MachineInfo(ctx)
		ok, err := d.syncAgentModels(ctx, agent)
		if ok && err == nil {
			notifyInventory(ctx, before)
		}
		return ok, err
	}
	// A socket request may stop the daemon, so the lifetime of its loops is its
	// own context, not only the caller's.
	ctx, shutdown := context.WithCancel(ctx)
	defer shutdown()
	closeSocket, err := d.serveConversations(ctx, service, fleetService, firstCollect, shutdown)
	if err != nil {
		return err
	}
	defer closeSocket()
	var loops sync.WaitGroup
	loops.Go(func() { fleetService.runReviewLoops(ctx) })
	if d.work != nil {
		loops.Go(func() { d.runWork(ctx, begin) })
	}
	loops.Go(func() { d.journals.run(ctx) })
	d.every(ctx, &loops, "conversation cache", time.Minute, nil, func(context.Context) error {
		service.cache.expire(time.Now())
		return nil
	})
	collectorDone := make(chan struct{})
	loops.Go(func() { d.writeCollected(ctx, collectorDone) })
	loops.Go(func() {
		defer close(collectorDone)
		newCollectorWatch(d).run(ctx, firstCollect, collectionFallback)
	})
	d.watchLoop(ctx, &loops, "managed sessions", firstCollect, time.Second, func(ctx context.Context) error {
		return errors.Join(d.recordManaged(ctx), service.reclaimSettled(ctx))
	})
	// A completed turn writes a receipt into the state directory, and the
	// journal watcher turns that into a bus notice. Polling for receipts would
	// wake an idle machine every second for nothing.
	d.watchLoop(ctx, &loops, "turn completions", firstCollect, time.Second, fleetService.collectCompletions)
	d.watchLoop(ctx, &loops, "idle memory", nil, time.Minute, func(ctx context.Context) error {
		return memory.SweepIdle(ctx, d.root, time.Now(), d.sessions.ReviewMemory)
	})
	d.watchLoop(ctx, &loops, "project memory", nil, 3*time.Second, func(ctx context.Context) error { return memory.Sweep(ctx, d.root) })
	loops.Go(func() { d.gatewayCompletions(ctx, fleetService) })
	d.watchLoop(ctx, &loops, "session watches", nil, time.Second, d.syncSessionWatches)
	// The windows listen to this daemon; this daemon listens to the gateway.
	loops.Add(1)
	go func() {
		defer loops.Done()
		fleetService.watchGateway(ctx)
	}()
	if d.open != nil {
		d.uploadLoop(ctx, &loops)
	}
	// Probe at startup only. A desktop that starts later asks for a fresh
	// check with its first local catalog read.
	loops.Go(func() {
		if err := fleetService.refresh(ctx); err != nil && ctx.Err() == nil {
			fmt.Fprintln(d.log, "machine info:", err)
		}
	})
	d.every(ctx, &loops, "remote inventory", remoteRefreshEvery, nil, fleetService.refreshInventory)
	if route := d.cfg.DraftIngest(); route.URL != "" {
		loops.Go(func() {
			if err := d.relayDrafts(ctx, service, route); err != nil && ctx.Err() == nil {
				fmt.Fprintln(d.log, "live drafts:", err)
			}
		})
	}
	if d.cfg.Remote.AcceptCommands {
		d.every(ctx, &loops, "commands", testwait.Period(commandEvery), d.commandWake, d.commandsOnce)
	}
	loops.Wait()
	return nil
}

// SyncOnce collects once, uploads once if Options.Open is set, and returns. It is for a
// machine that does not run a daemon, and fails if one is running.
func SyncOnce(ctx context.Context, opts Options) error {
	d, release, err := start(opts)
	if err != nil {
		return err
	}
	defer release()
	// Collection can fail on one file and still have stored the rest, so go on to upload.
	d.conversations = newConversations(d.sessions, d.db)
	failures := []error{d.collect(ctx), d.conversations.reclaimSettled(ctx)}
	f := newFleet(d.cfg, d.cfgPath, d.sessions, d.db, nil)
	failures = append(failures, f.collectCompletions(ctx))
	if d.open != nil {
		failures = append(failures, d.refreshMachine(ctx), d.upload(ctx))
	}
	return errors.Join(failures...)
}

// Local opens the machine's local store for reading. When no daemon is running it first
// collects once, so the answer is current; a running daemon keeps the store current
// itself. The caller closes the store.
func Local(ctx context.Context, opts Options) (*local.Store, error) {
	sessions, err := session.NewManager(session.Options{StateDir: opts.StateDir, Config: opts.Config})
	if err != nil {
		return nil, err
	}
	db, err := local.Open(sessions.Root(), opts.Config.Machine)
	if err != nil {
		return nil, err
	}
	lock, err := lockState(sessions.Root())
	if err != nil {
		return db, nil
	}
	defer lock.Close()
	d := newDaemon(opts, sessions, db)
	if err = d.collect(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintln(d.log, "collect:", err)
	}
	return db, ctx.Err()
}

func newDaemon(opts Options, sessions *session.Manager, db *local.Store) *daemon {
	cfgPath := opts.ConfigPath
	if cfgPath == "" {
		cfgPath, _ = config.DefaultPath()
	}
	d := &daemon{
		cfg: opts.Config, cfgPath: cfgPath, root: sessions.Root(), db: db, sessions: sessions,
		open: opts.Open, log: opts.Log, commandWake: make(chan struct{}, 1),
		reparse: opts.Reparse, managed: map[local.Key]recordedSession{}, retryMin: retryMin, retryMax: retryMax,
	}
	if d.log == nil {
		d.log = io.Discard
	} else if _, ok := d.log.(*timestampWriter); !ok {
		d.log = newTimestampWriter(d.log)
	}
	return d
}

// start takes the state directory's lock, which one daemon or sync holds at a time, and
// opens what it works on.
func start(opts Options) (*daemon, func(), error) {
	var stateRoot string
	sessions, err := session.NewManager(session.Options{
		StateDir:       opts.StateDir,
		Config:         opts.Config,
		WorkspaceRules: workspaceRulesLookup(&stateRoot, gatewayclient.WorkspaceRulesLookup(opts.Config)),
	})
	if err != nil {
		return nil, nil, err
	}
	stateRoot = sessions.Root()
	lock, err := lockState(sessions.Root())
	if err != nil {
		return nil, nil, err
	}
	db, err := local.Open(sessions.Root(), opts.Config.Machine)
	if err != nil {
		_ = lock.Close()
		return nil, nil, err
	}
	if opts.Open != nil {
		if err = db.BackfillSessionMetadata(context.Background()); err != nil {
			db.Close()
			_ = lock.Close()
			return nil, nil, err
		}
	}
	// The progress file of the version that had no local store: the local store
	// replaces it, and what it knew is not worth keeping.
	_ = os.Remove(filepath.Join(sessions.Root(), "collect.json"))
	d := newDaemon(opts, sessions, db)
	sessions.SetTaskContext(d.taskContextFor)
	return d, func() {
		d.drop(false)
		db.Close()
		_ = lock.Close()
	}, nil
}

// errStateLocked says another daemon or sync holds the state directory.
var errStateLocked = daemonctl.ErrLocked

func lockState(root string) (*os.File, error) { return daemonctl.Lock(root) }

// every runs fn serially on startup, on a wake signal, or after an idle period.
func (d *daemon) every(ctx context.Context, loops *sync.WaitGroup, name string, period time.Duration, wake <-chan struct{}, fn func(context.Context) error) {
	loops.Add(1)
	go func() {
		defer loops.Done()
		timer := time.NewTimer(0)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			case <-wake:
			}
			started := time.Now()
			if err := fn(ctx); err != nil && ctx.Err() == nil {
				fmt.Fprintln(d.log, name+":", err)
			}
			if took := time.Since(started); took > time.Second {
				fmt.Fprintln(d.log, name+": took", took)
			}
			timer.Reset(period)
		}
	}()
}

// gatewayCompletions drains the gateway's completion feed while remote mode is
// on. With remote mode off nothing can arrive, so it waits for a settings change
// rather than asking every few seconds for an answer it knows is empty.
func (d *daemon) gatewayCompletions(ctx context.Context, f *Fleet) {
	for {
		if f.remoteClient() == nil {
			if !f.waitRemoteChange(ctx) {
				return
			}
			continue
		}
		started := time.Now()
		if err := f.syncRemoteCompletions(ctx); err != nil && ctx.Err() == nil {
			fmt.Fprintln(d.log, "gateway completions:", err)
		}
		if took := time.Since(started); took > time.Second {
			fmt.Fprintln(d.log, "gateway completions: took", took)
		}
		timer := time.NewTimer(testwait.Period(syncEvery))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-f.completionsWake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// watchLoop runs fn once, then after a bus notice, with at least minEvery
// between runs. The one-minute ticker is the full-alignment fallback: a missed
// fsnotify event must not leave the store behind. gate delays the first run
// until the initial collection exists (nil means run now).
func (d *daemon) watchLoop(ctx context.Context, loops *sync.WaitGroup, name string, gate <-chan struct{}, minEvery time.Duration, fn func(context.Context) error) {
	loops.Add(1)
	go func() {
		defer loops.Done()
		if gate != nil {
			select {
			case <-gate:
			case <-ctx.Done():
				return
			}
		}
		cursor, wake, stop := d.bus.Subscribe()
		defer stop()
		fallback := time.NewTicker(time.Minute)
		defer fallback.Stop()
		var last time.Time
		run := func() {
			// Take the revision before fn reads, and acknowledge only what it
			// could have seen. A write that lands while fn runs gets its own
			// pass now; a write that lands during that pass keeps the cursor
			// where it is and wakes the loop again.
			for pass := 0; ; pass++ {
				before := d.bus.ChangesSince(cursor).Next
				started := time.Now()
				if err := fn(ctx); err != nil && ctx.Err() == nil {
					fmt.Fprintln(d.log, name+":", err)
				}
				if took := time.Since(started); took > time.Second {
					fmt.Fprintln(d.log, name+": took", took)
				}
				last = time.Now()
				changes := d.bus.ChangesSince(before)
				if pass == 0 && (changes.List || changes.Overflow || len(changes.Keys) > 0) {
					continue
				}
				cursor = before
				return
			}
		}
		run()
		for {
			select {
			case <-ctx.Done():
				return
			case <-wake:
				changes := d.bus.ChangesSince(cursor)
				if !changes.List && !changes.Overflow && len(changes.Keys) == 0 {
					continue
				}
				cursor = changes.Next
				if wait := minEvery - time.Since(last); wait > 0 {
					timer := time.NewTimer(wait)
					select {
					case <-ctx.Done():
						timer.Stop()
						return
					case <-timer.C:
					}
					cursor = d.bus.ChangesSince(cursor).Next
				}
				run()
			case <-fallback.C:
				cursor = d.bus.ChangesSince(cursor).Next
				run()
			}
		}
	}()
}

// uploadLoop sends what a write notice left in the outbox instead of scanning
// it on a timer. Notices within uploadMerge become one pass; continuous writing
// still gets a pass at least every uploadMaxWait. uploadRetry is the fallback
// when no notice arrives, such as after the Sink failed and needs another try.
func (d *daemon) uploadLoop(ctx context.Context, loops *sync.WaitGroup) {
	loops.Add(1)
	go func() {
		defer loops.Done()
		cursor, wake, stop := d.bus.Subscribe()
		defer stop()
		d.uploadWake = wake
		retry := time.NewTicker(testwait.Period(uploadRetry))
		defer retry.Stop()
		run := func() {
			// Take the revision before reading, so a write that lands during
			// the pass gets its own wake instead of being marked as read.
			cursor = d.bus.ChangesSince(cursor).Next
			started := time.Now()
			if err := d.upload(ctx); err != nil && ctx.Err() == nil {
				fmt.Fprintln(d.log, "upload:", err)
			}
			if took := time.Since(started); took > time.Second {
				fmt.Fprintln(d.log, "upload: took", took)
			}
		}
		run()
		for {
			select {
			case <-ctx.Done():
				return
			case <-retry.C:
				run()
			case <-wake:
				if !waitUploadBurst(ctx, wake, testwait.Period(uploadMerge), testwait.Period(uploadMaxWait)) {
					return
				}
				run()
			}
		}
	}()
}

// waitUploadBurst waits for a quiet gap of quiet after the first notice, but no
// longer than max, and reports false when ctx ends first.
func waitUploadBurst(ctx context.Context, wake <-chan struct{}, quiet, max time.Duration) bool {
	first := time.Now()
	timer := time.NewTimer(quiet)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return true
		case <-wake:
			left := max - time.Since(first)
			if left <= 0 {
				return true
			}
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(min(quiet, left))
		}
	}
}

type cliFile struct {
	path     string
	size     int64
	modified time.Time
}

func cliFiles() map[string]cliFile {
	files := make(map[string]cliFile)
	for _, d := range engine.All() {
		path, err := engine.Binary(d, "")
		if err != nil {
			continue
		}
		if stat, err := os.Stat(path); err == nil {
			files[d.ID()] = cliFile{path, stat.Size(), stat.ModTime()}
		}
	}
	return files
}

// A cold desktop may start the daemon and immediately ask it for its
// catalog. Serialize those two probes and only launch each CLI once.
func (d *daemon) probeAtStartup(ctx context.Context) error {
	d.machineInfoMu.Lock()
	defer d.machineInfoMu.Unlock()
	current := cliFiles()
	if d.startupCLIs != nil && maps.Equal(current, d.startupCLIs) {
		return nil
	}
	if err := d.refreshMachineLocked(ctx); err != nil {
		return err
	}
	d.startupCLIs = current
	return nil
}

// refreshMachine lists the CLIs, their models and this machine's workspaces into
// the local store, which uploads them if they changed. The workspaces are part
// of the report so the server knows a registry even before a session runs in it.
func (d *daemon) refreshMachine(ctx context.Context) error {
	d.machineInfoMu.Lock()
	defer d.machineInfoMu.Unlock()
	return d.refreshMachineLocked(ctx)
}

func (d *daemon) refreshMachineLocked(ctx context.Context) error {
	previous, found, err := d.db.MachineInfo(ctx)
	if err != nil {
		return err
	}
	lastCheck, err := d.db.LastModelCheck(ctx)
	if err != nil {
		return err
	}
	now := time.Now()
	checkModels := !found || lastCheck.After(now) || now.Sub(lastCheck) >= modelEvery
	info, err := clis.Machine(ctx, clis.MachineParams{
		Skills: true, SkipModels: !checkModels, RetryModels: checkModels,
	})
	if err != nil {
		return err
	}
	for _, cli := range info.CLIs {
		if !checkModels {
			// A new installation should not wait for the daily model refresh.
			var unchanged bool
			for _, old := range previous.CLIs {
				if old.CLI == cli.CLI && old.Path == cli.Path && old.Version == cli.Version {
					unchanged = true
					break
				}
			}
			if !unchanged || needsCodexFastCatalog(cli.CLI, previous) {
				list, err := clis.Models(ctx, clis.ModelsParams{Name: cli.CLI, Bin: cli.Path})
				if err == nil {
					info.Models[cli.CLI] = list.Catalog
				}
			}
		}
		if len(info.Models[cli.CLI].Models) > 0 {
			continue
		}
		if old, ok := previous.Models[cli.CLI]; ok {
			info.Models[cli.CLI] = old
		}
	}
	d.readWorkspaces(&info)
	info.CommandVersion = store.CommandVersion
	var checked time.Time
	if checkModels {
		checked = now
	}
	return d.db.SetInfoWithModelCheck(ctx, info, checked)
}

func needsCodexFastCatalog(cli string, previous store.MachineInfo) bool {
	if cli != "codex" {
		return false
	}
	if previous.CommandVersion < store.CommandServiceTierVersion {
		return true
	}
	prev := previous.Models[cli]
	return prev.Default == "" && slices.ContainsFunc(prev.Models, func(m engine.Model) bool { return m.Fast })
}

func (d *daemon) readWorkspaces(info *store.MachineInfo) {
	if registry, err := workspace.Open(d.root); err == nil {
		list := registry.List()
		info.Workspaces = make([]store.WorkspaceRef, 0, len(list))
		for _, w := range list {
			dirs := w.Directories()
			paths := make([]string, 0, len(dirs))
			for _, dir := range dirs {
				if dir.Path != "" {
					paths = append(paths, dir.Path)
				}
			}
			info.Workspaces = append(info.Workspaces, store.WorkspaceRef{Key: w.ID, Name: w.Name, Path: w.Path, Paths: paths})
		}
	}
}

// syncAgentModels updates one installed CLI without advancing the machine's
// daily model-check schedule. An unavailable catalog leaves the saved one intact.
func (d *daemon) syncAgentModels(ctx context.Context, agent string) (bool, error) {
	d.machineInfoMu.Lock()
	defer d.machineInfoMu.Unlock()
	info, _, err := d.db.MachineInfo(ctx)
	if err != nil {
		return false, err
	}
	for _, cli := range info.CLIs {
		if cli.CLI != agent || !cli.Installed {
			continue
		}
		list, err := clis.Models(ctx, clis.ModelsParams{Name: agent, Retry: true})
		if err != nil {
			return false, err
		}
		if err := ctx.Err(); err != nil || len(list.Models) == 0 {
			return false, err
		}
		if info.Models == nil {
			info.Models = make(map[string]engine.Catalog)
		}
		info.Models[agent] = list.Catalog
		err = d.db.SetInfo(ctx, info)
		return err == nil, err
	}
	return false, fmt.Errorf("本机未安装 Agent CLI %q", agent)
}
