//go:build darwin || linux

// Package daemon is the background task of a machine: it collects the sessions of every
// agent CLI into a sink and runs the commands other machines send. Nothing here prints,
// reads os.Args or exits.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/AllenXu93/oneAgent/collect"
	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

const (
	syncEvery    = 5 * time.Second
	commandEvery = 2 * time.Second
	batchLines   = 2000
)

// fileState is how far one session file has reached the database. It advances only
// after a commit, so a network failure can repeat a write but never skip one.
type fileState struct {
	Offset   int64        `json:"offset"`
	Size     int64        `json:"size"`
	ModTime  time.Time    `json:"mtime"`
	Path     string       `json:"path"`
	Meta     collect.Meta `json:"meta"`
	Excluded bool         `json:"excluded,omitempty"`
}

// Options configures a daemon.
type Options struct {
	Config config.Config
	// StateDir is the state directory. Empty means the default one.
	StateDir string
	// WorkerArgs is passed to session.Options for the sessions this daemon starts.
	WorkerArgs []string
	// Sink receives the collected sessions. If it is also a store.CommandSource,
	// accept_commands can use it.
	Sink store.Sink
	// Log receives progress and failures.
	Log io.Writer
}

type daemon struct {
	cfg      config.Config
	root     string
	sink     store.Sink
	commands store.CommandSource
	sessions *session.Manager
	log      io.Writer
	path     string
	files    map[string]*fileState
}

// Run collects this machine's sessions into the sink and serves its commands until ctx
// ends. A host embedding oneagent calls this from its own long-running process.
func Run(ctx context.Context, opts Options) error {
	sessions, err := session.NewManager(session.Options{StateDir: opts.StateDir, WorkerArgs: opts.WorkerArgs, Config: opts.Config})
	if err != nil {
		return err
	}
	root := sessions.Root()
	lock, err := os.OpenFile(filepath.Join(root, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("这个状态目录已有 daemon 在运行")
	}
	d, err := newDaemon(opts, sessions)
	if err != nil {
		return err
	}
	fmt.Fprintf(d.log, "oneagent daemon: machine=%s accept_commands=%v\n", d.cfg.Machine, d.cfg.Remote.AcceptCommands)
	d.run(ctx)
	return nil
}

func newDaemon(opts Options, sessions *session.Manager) (*daemon, error) {
	d := &daemon{cfg: opts.Config, root: sessions.Root(), sink: opts.Sink, sessions: sessions, log: opts.Log, files: map[string]*fileState{}}
	if d.log == nil {
		d.log = io.Discard
	}
	d.path = filepath.Join(d.root, "collect.json")
	if opts.Config.Remote.AcceptCommands {
		source, ok := opts.Sink.(store.CommandSource)
		if !ok {
			return nil, errors.New("accept_commands 需要一个能队列命令的后端")
		}
		d.commands = source
	}
	data, err := os.ReadFile(d.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		if err = json.Unmarshal(data, &d.files); err != nil {
			return nil, fmt.Errorf("读取 %s: %w", d.path, err)
		}
	}
	return d, nil
}

// run syncs and takes commands until ctx ends. Every failure, such as the database
// being down, is logged and retried on the next tick.
func (d *daemon) run(ctx context.Context) {
	sync := time.NewTimer(0)
	defer sync.Stop()
	commands := time.NewTicker(commandEvery)
	defer commands.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-sync.C:
			if err := d.syncOnce(ctx); err != nil && ctx.Err() == nil {
				fmt.Fprintln(d.log, "同步:", err)
			}
			sync.Reset(syncEvery)
		case <-commands.C:
			if d.commands == nil {
				continue
			}
			if err := d.commandsOnce(ctx); err != nil && ctx.Err() == nil {
				fmt.Fprintln(d.log, "跨机器命令:", err)
			}
		}
	}
}

func (d *daemon) syncOnce(ctx context.Context) error {
	if err := d.sink.Heartbeat(ctx, d.cfg.Machine); err != nil {
		return err
	}
	sources, err := collect.Discover(d.cfg)
	if err != nil {
		return err
	}
	var failures []error
	for _, source := range sources {
		if err = d.syncFile(ctx, source); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			failures = append(failures, fmt.Errorf("%s: %w", source.Path, err))
		}
	}
	if err = d.syncManaged(ctx); err != nil {
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

func (d *daemon) syncFile(ctx context.Context, source collect.Source) error {
	key := source.Engine + "/" + source.NativeID
	state := d.files[key]
	if state == nil {
		state = &fileState{}
		d.files[key] = state
	}
	info, err := os.Stat(source.Path)
	if err != nil {
		return err
	}
	unchanged := info.Size() == state.Size && info.ModTime().Equal(state.ModTime) && source.Path == state.Path
	if unchanged {
		return nil
	}
	ref := store.Ref{Machine: d.cfg.Machine, Engine: source.Engine, NativeID: source.NativeID}
	// A plain file shorter than our offset was replaced, so start over. Compressed
	// sizes say nothing about the offset, and compression keeps the same bytes.
	if source.Path == state.Path && info.Size() < state.Offset && !source.Compressed {
		if err = d.sink.DeleteSession(ctx, ref); err != nil {
			return err
		}
		*state = fileState{}
	}
	for {
		meta := state.Meta
		records, next, err := collect.Read(source, state.Offset, batchLines, &meta)
		if err != nil {
			return err
		}
		if meta.CWD == "" {
			// Unknown directory: it may be excluded, so nothing goes out yet.
			if next == state.Offset {
				break
			}
			if records == nil && next-state.Offset > 0 {
				state.Offset, state.Meta = next, meta
				continue
			}
			return nil
		}
		if d.cfg.Excluded(meta.CWD) {
			if err = d.sink.DeleteSession(ctx, ref); err != nil {
				return err
			}
			*state = fileState{Excluded: true, Meta: collect.Meta{CWD: meta.CWD}}
			break
		}
		events := make([]store.Event, len(records))
		for i, record := range records {
			events[i] = store.Event{Offset: record.Offset, Index: record.Index, Event: record.Event}
		}
		row := store.Session{Ref: ref, CWD: meta.CWD, Title: meta.Title, State: meta.State, Updated: info.ModTime().UTC()}
		if !meta.Started.IsZero() {
			started := meta.Started
			row.Started = &started
		}
		if err = d.sink.WriteBatch(ctx, row, events); err != nil {
			return err
		}
		done := next == state.Offset
		state.Offset, state.Meta, state.Excluded = next, meta, false
		if err = d.saveFiles(); err != nil {
			return err
		}
		if done {
			break
		}
	}
	state.Size, state.ModTime, state.Path = info.Size(), info.ModTime(), source.Path
	return d.saveFiles()
}

func (d *daemon) saveFiles() error {
	data, err := json.Marshal(d.files)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(d.root, ".collect-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), d.path)
}

// syncManaged adds what only oneagent knows: which sessions it runs, and their exact
// status. allSessions also recovers any session whose worker has died.
func (d *daemon) syncManaged(ctx context.Context) error {
	sessions, err := d.sessions.List(ctx)
	if err != nil {
		return err
	}
	for _, session := range sessions {
		if session.NativeID == "" {
			continue
		}
		ref := store.Ref{Machine: d.cfg.Machine, Engine: session.Engine, NativeID: session.NativeID}
		if err = d.sink.SetManaged(ctx, ref, session.ID, session.Status); err != nil {
			return err
		}
	}
	return nil
}

// commandsOnce runs pending commands through the same session manager that the local
// commands use, so a remote command behaves exactly like a local one.
func (d *daemon) commandsOnce(ctx context.Context) error {
	for {
		id, payload, err := d.commands.Claim(ctx, d.cfg.Machine)
		if err != nil {
			return err
		}
		if id == 0 {
			return nil
		}
		output, failure := d.execute(ctx, payload)
		if err = d.commands.Finish(ctx, id, output, failure); err != nil {
			return err
		}
	}
}

// execute returns the command's result as the JSON the matching local command prints.
func (d *daemon) execute(ctx context.Context, payload []byte) (output, failure string) {
	var command store.Command
	if err := json.Unmarshal(payload, &command); err != nil {
		return "", err.Error()
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var result any
	var err error
	switch command.Kind {
	case "run":
		if command.CWD == "" {
			err = errors.New("跨机器 run 需要 --cwd")
			break
		}
		result, err = d.sessions.Run(ctx, session.RunParams{
			Engine: command.Engine, CWD: command.CWD, Model: command.Model, Effort: command.Effort,
			Resume: command.Resume, Force: command.Force, Name: command.Name, Prompt: command.Prompt,
		})
	case "send":
		result, err = d.sessions.Send(ctx, session.SendParams{ID: command.ID, Text: command.Text, Model: command.Model, Effort: command.Effort})
	case "compact":
		result, err = d.sessions.Compact(ctx, command.ID)
	case "stop":
		result, err = d.sessions.Stop(ctx, command.ID)
	default:
		err = fmt.Errorf("不支持的跨机器命令: %q", command.Kind)
	}
	if err != nil {
		return "", err.Error()
	}
	var out bytes.Buffer
	if err = json.NewEncoder(&out).Encode(result); err != nil {
		return "", err.Error()
	}
	return out.String(), ""
}
