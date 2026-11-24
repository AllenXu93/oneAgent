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
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/AllenXu93/oneAgent/clis"
	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/gatewayclient"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
	"github.com/AllenXu93/oneAgent/workspace"
)

const (
	syncEvery    = 5 * time.Second
	commandEvery = 2 * time.Second
	// machineEvery is how often the CLIs and their models are listed again.
	machineEvery = 10 * time.Minute
	// Opening the Sink again after a failure waits retryMin, doubling up to retryMax.
	retryMin = 2 * time.Second
	retryMax = time.Minute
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

type daemon struct {
	watchMu       sync.Mutex
	cfg           config.Config
	cfgPath       string
	root          string
	db            *local.Store
	sessions      *session.Manager
	conversations *Conversations
	open          func(ctx context.Context) (store.Sink, error)
	log           io.Writer
	reparse       bool

	// The managed sessions as last recorded, so only a change writes.
	managed map[local.Key][2]string

	mu       sync.Mutex
	sink     store.Sink // nil until opened
	lastBeat time.Time
	wait     time.Duration
	retryAt  time.Time
	// retryMin and retryMax are fields so that a test can shorten them.
	retryMin, retryMax time.Duration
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
	fmt.Fprintf(d.log, "oneagent daemon: machine=%s accept_commands=%v upload=%v (store %s)\n", d.cfg.Machine, d.cfg.Remote.AcceptCommands, d.open != nil, time.Since(begin))
	firstCollect := make(chan struct{})
	service := newConversations(d.sessions, d.db)
	d.conversations = service
	fleetService := newFleet(d.cfg, d.cfgPath, d.sessions, d.db, service)
	fleetService.refresh = func(ctx context.Context) error {
		before, _, _ := d.db.MachineInfo(ctx)
		if err := d.refreshMachine(ctx); err != nil {
			return err
		}
		after, _, _ := d.db.MachineInfo(ctx)
		fleetService.notifyInventoryChange(before, after)
		return nil
	}
	closeSocket, err := d.serveConversations(ctx, service, fleetService, firstCollect)
	if err != nil {
		return err
	}
	defer closeSocket()
	var loops sync.WaitGroup
	loops.Go(func() { newCollectorWatch(d).run(ctx, firstCollect, collectionFallback) })
	d.every(ctx, &loops, "managed sessions", syncEvery, func(ctx context.Context) error {
		select {
		case <-firstCollect:
			return errors.Join(d.recordManaged(ctx), service.reclaimSettled(ctx))
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	d.every(ctx, &loops, "turn completions", time.Second, fleetService.collectCompletions)
	d.every(ctx, &loops, "gateway completions", syncEvery, fleetService.syncRemoteCompletions)
	d.every(ctx, &loops, "session watches", time.Second, d.syncSessionWatches)
	// The windows listen to this daemon; this daemon listens to the gateway.
	loops.Add(1)
	go func() {
		defer loops.Done()
		fleetService.watchGateway(ctx)
	}()
	if d.open != nil {
		d.every(ctx, &loops, "upload", syncEvery, d.upload)
	}
	d.every(ctx, &loops, "machine info", machineEvery, fleetService.refresh)
	d.every(ctx, &loops, "remote inventory", remoteRefreshEvery, fleetService.refreshInventory)
	if route := d.cfg.DraftIngest(); route.URL != "" {
		loops.Go(func() {
			if err := d.relayDrafts(ctx, service, route); err != nil && ctx.Err() == nil {
				fmt.Fprintln(d.log, "live drafts:", err)
			}
		})
	}
	if d.cfg.Remote.AcceptCommands {
		d.every(ctx, &loops, "commands", commandEvery, d.commandsOnce)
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
		open: opts.Open, log: opts.Log,
		reparse: opts.Reparse, managed: map[local.Key][2]string{}, retryMin: retryMin, retryMax: retryMax,
	}
	if d.log == nil {
		d.log = io.Discard
	}
	return d
}

// start takes the state directory's lock, which one daemon or sync holds at a time, and
// opens what it works on.
func start(opts Options) (*daemon, func(), error) {
	sessions, err := session.NewManager(session.Options{StateDir: opts.StateDir, Config: opts.Config, WorkspaceRules: gatewayclient.WorkspaceRulesLookup(opts.Config)})
	if err != nil {
		return nil, nil, err
	}
	lock, err := lockState(sessions.Root())
	if err != nil {
		return nil, nil, err
	}
	db, err := local.Open(sessions.Root(), opts.Config.Machine)
	if err != nil {
		_ = lock.Close()
		return nil, nil, err
	}
	// The progress file of the version that had no local store: the local store
	// replaces it, and what it knew is not worth keeping.
	_ = os.Remove(filepath.Join(sessions.Root(), "collect.json"))
	d := newDaemon(opts, sessions, db)
	return d, func() {
		d.drop(false)
		db.Close()
		_ = lock.Close()
	}, nil
}

// errStateLocked says another daemon or sync holds the state directory.
var errStateLocked = errors.New("a daemon is already running in this state directory")

func lockState(root string) (*os.File, error) {
	lock, err := os.OpenFile(filepath.Join(root, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lock.Close()
		return nil, errStateLocked
	}
	return lock, nil
}

// every runs fn now and then every period, until ctx ends. A failure is logged and
// tried again on the next tick.
func (d *daemon) every(ctx context.Context, loops *sync.WaitGroup, name string, period time.Duration, fn func(context.Context) error) {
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
				started := time.Now()
				if err := fn(ctx); err != nil && ctx.Err() == nil {
					fmt.Fprintln(d.log, name+":", err)
				}
				if took := time.Since(started); took > time.Second {
					fmt.Fprintln(d.log, name+": took", took)
				}
				timer.Reset(period)
			}
		}
	}()
}

// refreshMachine lists the CLIs, their models and this machine's workspaces into
// the local store, which uploads them if they changed. The workspaces are part
// of the report so the server knows a registry even before a session runs in it.
func (d *daemon) refreshMachine(ctx context.Context) error {
	info, err := clis.Machine(ctx, clis.MachineParams{Skills: true})
	if err != nil {
		return err
	}
	if registry, err := workspace.Open(d.root); err == nil {
		list := registry.List()
		info.Workspaces = make([]store.WorkspaceRef, 0, len(list))
		for _, w := range list {
			info.Workspaces = append(info.Workspaces, store.WorkspaceRef{Key: w.ID, Name: w.Name, Path: w.Path})
		}
	}
	info.CommandVersion = store.CommandVersion
	return d.db.SetInfo(ctx, info)
}
