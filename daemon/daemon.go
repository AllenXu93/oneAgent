//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/AllenXu93/oneAgent/collect"
	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/engine"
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

// Backend is where a daemon sends its data. store/postgres is one implementation. A
// host with its own server, such as Senate, can implement this instead of giving every
// machine database access. Claim and Finish are used only with accept_commands.
type Backend interface {
	Heartbeat(ctx context.Context, machine string) error
	WriteBatch(ctx context.Context, row store.Session, events []store.Event) error
	DeleteSession(ctx context.Context, ref store.Ref) error
	SetManaged(ctx context.Context, ref store.Ref, managedID, status string) error
	Claim(ctx context.Context, machine string) (int64, []byte, error)
	Finish(ctx context.Context, id int64, output, failure string) error
}

type daemon struct {
	cfg    config.Config
	root   string
	store  Backend
	stderr io.Writer
	path   string
	files  map[string]*fileState
}

// Store is everything the standalone tool needs from its shared database.
type Store interface {
	Backend
	ListSessions(ctx context.Context, machine string, limit int) ([]store.Session, error)
	GetSession(ctx context.Context, ref store.Ref) (store.Session, error)
	ReadEvents(ctx context.Context, ref store.Ref, after int64, tail int) ([]engine.Event, int64, error)
	Online(ctx context.Context, machine string) (bool, error)
	Enqueue(ctx context.Context, machine string, payload any) (int64, error)
	Result(ctx context.Context, id int64) (output, failure string, done bool, err error)
	Close()
}

// OpenStore connects to the shared database for the daemon, --remote and --machine.
// The oneagent command sets it to Postgres. Keeping this a variable means a host that
// embeds this package does not link a database driver.
var OpenStore func(ctx context.Context, url string) (Store, error)

func daemonCommand(args []string, opts *options, stderr io.Writer) error {
	fs := newFlags("daemon", opts)
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	db, cfg, err := openStore(ctx, opts)
	if err != nil {
		return err
	}
	defer db.Close()
	return RunDaemon(ctx, cfg, opts.state, db, stderr)
}

// RunDaemon collects this machine's sessions into backend and serves its commands
// until ctx ends. An empty stateDirectory means the default one. A host embedding
// oneagent calls this from its own long-running process.
func RunDaemon(ctx context.Context, cfg config.Config, stateDirectory string, backend Backend, stderr io.Writer) error {
	root, err := stateDir(stateDirectory)
	if err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(root, "daemon.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("这个状态目录已有 daemon 在运行")
	}
	d, err := newDaemon(cfg, root, backend, stderr)
	if err != nil {
		return err
	}
	fmt.Fprintf(stderr, "oneagent daemon: machine=%s accept_commands=%v\n", cfg.Machine, cfg.Remote.AcceptCommands)
	d.run(ctx)
	return nil
}

func newDaemon(cfg config.Config, root string, db Backend, stderr io.Writer) (*daemon, error) {
	d := &daemon{cfg: cfg, root: root, store: db, stderr: stderr, path: filepath.Join(root, "collect.json"), files: map[string]*fileState{}}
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
				fmt.Fprintln(d.stderr, "同步:", err)
			}
			sync.Reset(syncEvery)
		case <-commands.C:
			if !d.cfg.Remote.AcceptCommands {
				continue
			}
			if err := d.commandsOnce(ctx); err != nil && ctx.Err() == nil {
				fmt.Fprintln(d.stderr, "跨机器命令:", err)
			}
		}
	}
}

func (d *daemon) syncOnce(ctx context.Context) error {
	if err := d.store.Heartbeat(ctx, d.cfg.Machine); err != nil {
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
		if err = d.store.DeleteSession(ctx, ref); err != nil {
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
			if err = d.store.DeleteSession(ctx, ref); err != nil {
				return err
			}
			*state = fileState{Excluded: true, Meta: collect.Meta{CWD: meta.CWD}}
			break
		}
		events := make([]store.Event, len(records))
		for i, record := range records {
			events[i] = store.Event{Offset: record.Offset, Index: record.Index, Event: record.Event}
		}
		row := store.Session{Ref: ref, CWD: meta.CWD, Title: meta.Title, Updated: info.ModTime().UTC()}
		if !meta.Started.IsZero() {
			started := meta.Started
			row.Started = &started
		}
		if err = d.store.WriteBatch(ctx, row, events); err != nil {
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
	sessions, err := allSessions(d.root)
	if err != nil {
		return err
	}
	for _, session := range sessions {
		if session.NativeID == "" {
			continue
		}
		ref := store.Ref{Machine: d.cfg.Machine, Engine: session.Engine, NativeID: session.NativeID}
		if err = d.store.SetManaged(ctx, ref, session.ID, session.Status); err != nil {
			return err
		}
	}
	return nil
}

// remoteCommand is what a daemon accepts. It deliberately has no binary path or free
// arguments: database access must not mean running an arbitrary program.
type remoteCommand struct {
	Kind   string `json:"kind"` // run, send, stop
	Engine string `json:"engine,omitempty"`
	CWD    string `json:"cwd,omitempty"`
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
	Resume string `json:"resume,omitempty"`
	Force  bool   `json:"force,omitempty"`
	Name   string `json:"name,omitempty"`
	Prompt string `json:"prompt,omitempty"`
	ID     string `json:"id,omitempty"`
	Text   string `json:"text,omitempty"`
}

func (c remoteCommand) args(root string) ([]string, error) {
	base := func(words ...string) []string { return append(words, "--state-dir", root, "--json") }
	switch c.Kind {
	case "run":
		if c.CWD == "" {
			return nil, errors.New("跨机器 run 需要 --cwd")
		}
		args := append(base("run"), "--engine", c.Engine, "--cwd", c.CWD)
		if c.Model != "" {
			args = append(args, "--model", c.Model)
		}
		if c.Effort != "" {
			args = append(args, "--effort", c.Effort)
		}
		if c.Resume != "" {
			args = append(args, "--resume", c.Resume)
		}
		if c.Force {
			args = append(args, "--force")
		}
		if c.Name != "" {
			args = append(args, "--name", c.Name)
		}
		return append(args, "--", c.Prompt), nil
	case "send":
		return append(base("session", "send"), "--", c.ID, c.Text), nil
	case "stop":
		return append(base("session", "stop"), "--", c.ID), nil
	}
	return nil, fmt.Errorf("不支持的跨机器命令: %q", c.Kind)
}

// commandsOnce runs pending commands through this same binary, so a remote command
// behaves exactly like a local one.
func (d *daemon) commandsOnce(ctx context.Context) error {
	for {
		id, payload, err := d.store.Claim(ctx, d.cfg.Machine)
		if err != nil {
			return err
		}
		if id == 0 {
			return nil
		}
		output, failure := d.execute(ctx, payload)
		if err = d.store.Finish(ctx, id, output, failure); err != nil {
			return err
		}
	}
}

func (d *daemon) execute(ctx context.Context, payload []byte) (output, failure string) {
	var command remoteCommand
	if err := json.Unmarshal(payload, &command); err != nil {
		return "", err.Error()
	}
	args, err := command.args(d.root)
	if err != nil {
		return "", err.Error()
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err.Error()
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, selfArgs(args...)...)
	cmd.Env = append(os.Environ(), "ONEAGENT_MACHINE="+d.cfg.Machine)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err = cmd.Run(); err != nil {
		var report struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(stderr.Bytes(), &report) == nil && report.Error != "" {
			return "", report.Error
		}
		return "", fmt.Sprintf("%v: %s", err, stderr.String())
	}
	return stdout.String(), ""
}

func openStore(ctx context.Context, opts *options) (Store, config.Config, error) {
	cfg, err := config.Load(opts.config)
	if err != nil {
		return nil, cfg, err
	}
	if OpenStore == nil {
		return nil, cfg, errors.New("这个程序没有接入共享数据库")
	}
	db, err := OpenStore(ctx, cfg.Database.URL)
	return db, cfg, err
}

// dispatch sends a command to another machine's daemon and waits for its result.
func dispatch(machine string, command remoteCommand, opts *options, stdout io.Writer) error {
	ctx, cancel := context.WithTimeout(context.Background(), remoteWait)
	defer cancel()
	db, _, err := openStore(ctx, opts)
	if err != nil {
		return err
	}
	defer db.Close()
	online, err := db.Online(ctx, machine)
	if err != nil {
		return err
	}
	if !online {
		return fmt.Errorf("机器 %s 不在线：它的 daemon 超过 %v 没有心跳", machine, store.OfflineAfter)
	}
	id, err := db.Enqueue(ctx, machine, command)
	if err != nil {
		return err
	}
	for {
		output, failure, done, err := db.Result(ctx, id)
		if errors.Is(err, context.DeadlineExceeded) || (err == nil && !done && ctx.Err() != nil) {
			break
		}
		if err != nil {
			return err
		}
		if done {
			if failure != "" {
				return errors.New(failure)
			}
			_, err = io.WriteString(stdout, output)
			return err
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("命令 %d 在 %v 内没有结果，可能仍会执行；对方需要开启 [remote] accept_commands", id, remoteWait)
}

func remoteTranscript(ctx context.Context, db Store, ref store.Ref, after int64, tail int) (transcript, error) {
	session, err := db.GetSession(ctx, ref)
	if err != nil {
		return transcript{}, err
	}
	events, next, err := db.ReadEvents(ctx, ref, after, tail)
	if err != nil {
		return transcript{}, err
	}
	return transcript{Session: session.Address, Status: session.Status, Events: events, Next: next}, nil
}

func printTranscript(got transcript, opts *options, stdout io.Writer) error {
	if opts.json {
		return output(got, opts, stdout)
	}
	for _, event := range got.Events {
		fmt.Fprintf(stdout, "[%s] %s\n", event.Type, eventText(event))
	}
	fmt.Fprintf(stdout, "-- status=%s next_cursor=%d\n", got.Status, got.Next)
	return nil
}

func eventText(event engine.Event) string {
	switch event.Type {
	case "tool_use":
		return event.Tool + " " + string(event.Input)
	case "tool_result":
		return event.Output
	}
	return event.Text
}
