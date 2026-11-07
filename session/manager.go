//go:build darwin || linux

// Package session runs managed sessions: a conversation with an agent CLI that keeps
// going between turns. A session is a directory of files under the state directory,
// served by a short-lived worker process. Nothing here prints, reads os.Args or exits,
// so an entry point such as cli, an API or a dashboard can all call it.
package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/collect"
	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

const (
	// MaxText is the longest prompt or message, in bytes.
	MaxText = 1 << 20
	// startWait is how long Run waits for the worker to start the first turn.
	startWait = 8 * time.Second
	// resumeQuietPeriod is how long a session file must be still before we assume
	// no other process is writing to it.
	resumeQuietPeriod = 2 * time.Minute
)

// Options configures a Manager.
type Options struct {
	// StateDir holds the sessions. Empty means ~/.local/state/oneagent.
	StateDir string
	// WorkerArgs is what comes after the program name when a worker is started. The
	// manager adds "--state-dir <dir> <id>" and the program must pass those to
	// ServeWorker. The entry point provides it, since only it knows its own commands.
	WorkerArgs []string
	// Config supplies the machine name and the collect settings that Run uses.
	Config config.Config
}

// Manager creates, finds and drives managed sessions.
type Manager struct {
	root string
	opts Options
}

// NewManager prepares the state directory.
func NewManager(opts Options) (*Manager, error) {
	root, err := stateDir(opts.StateDir)
	if err != nil {
		return nil, err
	}
	return &Manager{root: root, opts: opts}, nil
}

// Root is the resolved state directory.
func (m *Manager) Root() string { return m.root }

// RunParams describes a new session. Resume continues a native session as a new
// managed one. Bin is empty to use the CLI on PATH.
type RunParams struct {
	Engine string
	CWD    string
	Model  string
	Effort string
	Resume string
	// Fork branches Resume into a new native session instead of continuing it. The
	// original stays untouched. It needs Resume and an engine whose Capabilities.Fork
	// is true.
	Fork   bool
	Name   string
	Bin    string
	Prompt string
	// Workspace starts the session in a named workspace, using its path as cwd.
	Workspace string
	// CreateWorkspace registers a new workspace at CWD (or the current directory)
	// and starts the session in it.
	CreateWorkspace string
	// Worktree creates a git worktree of the workspace and starts the session there.
	Worktree string
	// Force resumes even if the native session file was just written.
	Force bool
	// Env is the environment every turn of the session starts with. A later send can
	// override entries for its own turn.
	Env map[string]string
	// Import opens the new session with another session's conversation. It cannot
	// be combined with Resume: importing starts a new native session.
	Import *ImportSpec
}

// Validate checks what does not depend on this machine's files.
func (p RunParams) Validate() error {
	driver, err := engine.Lookup(p.Engine)
	if err != nil {
		return kindError{err, ErrInvalid}
	}
	if !engine.ValidEffort(p.Effort) {
		return fail(ErrInvalid, "unsupported effort %q; choose one of %s", p.Effort, strings.Join(engine.Efforts, ", "))
	}
	if _, err = engine.MapEffort(driver, p.Effort); err != nil {
		return kindError{err, ErrInvalid}
	}
	if strings.HasPrefix(p.Resume, "-") || strings.HasPrefix(p.Model, "-") {
		return fail(ErrInvalid, "--resume and --model cannot start with -")
	}
	if p.Import != nil && p.Resume != "" {
		return fail(ErrInvalid, "importing a conversation cannot be combined with resume")
	}
	if p.Fork && p.Resume == "" {
		return fail(ErrInvalid, "forking needs --resume: name the native session to branch from")
	}
	if p.Fork && !driver.Capabilities().Fork {
		return fail(ErrInvalid, "%s cannot fork a session; use --from to copy its conversation instead", p.Engine)
	}
	if p.Workspace != "" && p.CreateWorkspace != "" {
		return fail(ErrInvalid, "--workspace and --create-workspace cannot be combined")
	}
	if p.Workspace != "" && p.CWD != "" {
		return fail(ErrInvalid, "--cwd cannot be combined with --workspace: the workspace supplies the directory")
	}
	if p.Worktree != "" && p.Workspace == "" && p.CreateWorkspace == "" {
		return fail(ErrInvalid, "--worktree needs --workspace or --create-workspace")
	}
	if err = engine.CheckEnv(p.Env); err != nil {
		return fail(ErrInvalid, "%v", err)
	}
	return CheckText(p.Prompt)
}

// CheckText refuses an empty or oversized prompt or message.
func CheckText(text string) error {
	if strings.TrimSpace(text) == "" {
		return fail(ErrInvalid, "text cannot be empty")
	}
	if len(text) > MaxText || strings.ContainsRune(text, 0) {
		return fail(ErrInvalid, "text exceeds 1 MiB or contains NUL")
	}
	return nil
}

// Run creates a session and waits until its worker has started the first turn.
func (m *Manager) Run(ctx context.Context, p RunParams) (Session, error) {
	if err := p.Validate(); err != nil {
		return Session{}, err
	}
	driver, err := engine.Lookup(p.Engine)
	if err != nil {
		return Session{}, err
	}
	binary, err := engine.Binary(driver, p.Bin)
	if err != nil {
		return Session{}, err
	}
	// A fork reads the native session instead of writing into it, but a file that is
	// being written can still be copied half-finished, so it gets the same checks.
	if p.Resume != "" {
		if err = m.refuseLiveResume(p.Engine, p.Resume, p.Force); err != nil {
			return Session{}, err
		}
	}
	var opening []engine.Event
	importedFrom, importPrompt := "", ""
	if p.Import != nil {
		rendered, events, notice := prepareImport(*p.Import, p.Prompt)
		opening = events
		if len(opening) > 0 {
			importedFrom, importPrompt = p.Import.From, rendered
		}
		if notice != "" {
			opening = append(opening, engine.Event{
				Time: time.Now().UTC(), Turn: 0, Type: engine.TypeNotice, Text: notice, Imported: true,
			})
		}
		if err = CheckText(rendered); err != nil {
			return Session{}, err
		}
	}
	// Registering a workspace or creating a worktree has side effects, so it comes after
	// every check that can still refuse the run.
	dir, workspaceName, err := m.runDir(p)
	if err != nil {
		return Session{}, err
	}
	// A fork has no native ID of its own until its CLI reports one. Until then the
	// session must not look like the original: merging, resume checks and compaction
	// all go by NativeID.
	resumedFrom, forkedFrom, nativeID := p.Resume, "", p.Resume
	if p.Fork {
		resumedFrom, forkedFrom, nativeID = "", p.Resume, ""
	}
	session := Session{
		Machine: m.opts.Config.Machine, Origin: originManaged, Name: engine.Title(p.Name), Title: engine.Title(p.Prompt), Engine: p.Engine,
		CWD: dir, Workspace: workspaceName, Binary: binary, Model: p.Model, Effort: p.Effort, NativeID: nativeID,
		ResumedFrom: resumedFrom, ForkedFrom: forkedFrom, ForkForced: p.Fork && p.Force,
		ImportedFrom: importedFrom, ImportPrompt: importPrompt, Status: StatusInProgress, Phase: PhaseStarting,
		Env: p.Env, Queue: []Job{{Prompt: p.Prompt}},
	}
	if err = createSession(m.root, &session); err != nil {
		return Session{}, err
	}
	if err = m.launch(session.ID, opening); err != nil {
		return Session{}, err
	}
	deadline := time.Now().Add(startWait)
	for time.Now().Before(deadline) {
		current, err := readSession(m.root, session.ID)
		if err != nil {
			return Session{}, err
		}
		if current.Status != StatusInProgress || current.Phase != PhaseStarting {
			return current, nil
		}
		select {
		case <-ctx.Done():
			return Session{}, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
	return Session{}, fmt.Errorf("session %s was not ready within 8 seconds; see show and worker.log", session.ID)
}

// launch writes a new session's opening events and starts its worker. On failure the
// session is marked failed with its queue emptied: the caller reports the error, so a
// later look at the session must not start the task after all.
func (m *Manager) launch(id string, opening []engine.Event) error {
	err := writeImported(m.root, id, opening)
	if err == nil {
		err = m.spawnWorker(id)
	}
	if err != nil {
		_, _ = update(m.root, id, func(s *Session) error {
			s.Status, s.Error, s.Queue, s.ImportPrompt, s.Phase = StatusFailed, err.Error(), nil, "", ""
			return nil
		})
	}
	return err
}

func resolveDir(path string) (string, error) {
	if path == "" {
		var err error
		if path, err = os.Getwd(); err != nil {
			return "", err
		}
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fail(ErrInvalid, "cwd must be a directory")
	}
	return path, nil
}

// refuseLiveResume stops a second process from writing into a conversation that is
// still running. One of our workers is certain and cannot be overridden. A session
// started by hand can only be guessed at from how recently its file changed.
func (m *Manager) refuseLiveResume(engineName, native string, force bool) error {
	sessions, err := m.list()
	if err != nil {
		return err
	}
	ours := false
	for _, s := range sessions {
		if s.Engine != engineName || s.NativeID != native {
			continue
		}
		if s.Status == StatusInProgress || (s.Active != nil && s.Active.Proc.Alive()) {
			if native == "" {
				return fail(ErrBusy, "session %s is already running; wait for it to finish or use send to add a task", s.ID)
			}
			return fail(ErrBusy, "native session %s is already running in %s; wait for it to finish or use send to add a task", native, s.ID)
		}
		ours = true
	}
	// All of ours have finished, so a recent write means nothing.
	if ours || force {
		return nil
	}
	sources, err := collect.Discover(m.opts.Config)
	if err != nil {
		return err
	}
	for _, source := range sources {
		if source.Engine != engineName || source.NativeID != native {
			continue
		}
		info, err := os.Stat(source.Path)
		if err == nil && time.Since(info.ModTime()) < resumeQuietPeriod {
			return fail(ErrBusy, "native session %s was written within %v and may still run elsewhere; add --force to continue", native, resumeQuietPeriod)
		}
	}
	return nil
}

// NativeInUse refuses a second writer for engine:native while oneagent is using it: a
// running session, or a finished one whose CLI is still alive. Unlike resume it does
// not guess from a recent file write, since attach is the intended way to take over an
// idle conversation.
func (m *Manager) NativeInUse(engineName, native string) error {
	return m.refuseLiveResume(engineName, native, true)
}

// List returns every managed session, oldest first. Like Get, it recovers any session
// whose worker has died.
func (m *Manager) List(ctx context.Context) ([]Session, error) { return m.list() }

func (m *Manager) list() ([]Session, error) {
	entries, err := os.ReadDir(m.root)
	if err != nil {
		return nil, err
	}
	sessions := []Session{}
	for _, entry := range entries {
		if !validID.MatchString(entry.Name()) {
			continue
		}
		session, err := m.inspect(entry.Name())
		if err != nil {
			return nil, fmt.Errorf("read session %s: %w", entry.Name(), err)
		}
		sessions = append(sessions, session)
	}
	sort.Slice(sessions, func(i, j int) bool { return sessions[i].Created.Before(sessions[j].Created) })
	return sessions, nil
}

// Get returns one session.
func (m *Manager) Get(ctx context.Context, id string) (Session, error) { return m.inspect(id) }

// ReadParams selects events: those after a cursor, or only the last Tail of them in the
// view, so a Tail of a chat is that many lines of chat. After and Tail cannot be combined:
// the cursor returned moves past everything, so what Tail cut could never be read.
type ReadParams struct {
	ID    string
	After int64
	Tail  int
	View  View
	// Raw skips the view and returns the stored events as they are.
	Raw bool
	// Pending is the previous page's Transcript.Pending, so a tool result on this
	// page joins its call from an earlier one.
	Pending []engine.Event
}

// Read returns a page of the session's transcript and the cursor to continue from.
func (m *Manager) Read(ctx context.Context, p ReadParams) (store.Transcript, error) {
	if p.After > 0 && p.Tail > 0 {
		return store.Transcript{}, fail(ErrInvalid, "a tail cannot be combined with a cursor")
	}
	session, err := m.inspect(p.ID)
	if err != nil {
		return store.Transcript{}, err
	}
	dir, err := sessionDir(m.root, p.ID)
	if err != nil {
		return store.Transcript{}, err
	}
	events, next, err := readEvents(filepath.Join(dir, "events.jsonl"), p.After, 0)
	if err != nil {
		return store.Transcript{}, err
	}
	var pending []engine.Event
	if !p.Raw {
		events, pending = ProjectWith(events, p.View, p.Pending)
	}
	if p.Tail > 0 && len(events) > p.Tail {
		events = events[len(events)-p.Tail:]
	}
	return store.Transcript{Session: p.ID, Status: session.Status, TurnID: session.TurnID, Events: events, Next: next, Pending: pending}, nil
}

// SendParams is a message for a session. A Model or Effort changes the session from
// this message on, as Set does, and then the message cannot join a running turn.
type SendParams struct {
	ID     string
	Text   string
	Model  string
	Effort string
	// Env overrides the session's environment for the turn this message starts. A
	// message steered into the running turn ignores it: that process is already up.
	Env map[string]string
}

// Validate checks the message and what it switches.
func (p SendParams) Validate() error {
	if err := checkSwitch(p.Model, p.Effort); err != nil {
		return err
	}
	if err := engine.CheckEnv(p.Env); err != nil {
		return fail(ErrInvalid, "%v", err)
	}
	return CheckText(p.Text)
}

// checkSwitch checks a model and effort without looking at the session's engine.
func checkSwitch(model, effort string) error {
	if strings.HasPrefix(model, "-") {
		return fail(ErrInvalid, "--model cannot start with -")
	}
	if !engine.ValidEffort(effort) {
		return fail(ErrInvalid, "unsupported effort %q; choose one of %s", effort, strings.Join(engine.Efforts, ", "))
	}
	return nil
}

// checkSwitchFor checks that the session's engine can take the change.
func checkSwitchFor(session Session, model, effort string) error {
	driver, err := engine.Lookup(session.Engine)
	if err != nil {
		return err
	}
	if model != "" && !driver.Capabilities().ModelSwitch {
		return fail(ErrInvalid, "%s cannot change models within a session", session.Engine)
	}
	if _, err = engine.MapEffort(driver, effort); err != nil {
		return kindError{err, ErrInvalid}
	}
	return nil
}

// SetParams changes the name, model or effort of the session's later turns. The
// unified effort scale is engine.Efforts.
type SetParams struct {
	ID     string
	Name   string
	Model  string
	Effort string
}

// Set changes what the next turn and every one after it asks for. It sends no message.
// Another engine cannot take over a native session, so there is no way to change that.
// A name is display metadata, so it may change even after the session stopped.
func (m *Manager) Set(ctx context.Context, p SetParams) (Session, error) {
	if p.Name == "" && p.Model == "" && p.Effort == "" {
		return Session{}, fail(ErrInvalid, "need --name, --model or --effort")
	}
	if err := checkSwitch(p.Model, p.Effort); err != nil {
		return Session{}, err
	}
	name := ""
	if p.Name != "" {
		name = engine.Title(p.Name)
		if name == "" {
			return Session{}, fail(ErrInvalid, "the name is empty")
		}
	}
	return m.applySwitch(p.ID, name, p.Model, p.Effort)
}

func (m *Manager) applySwitch(id, name, model, effort string) (Session, error) {
	current, err := readSession(m.root, id)
	if err != nil {
		return Session{}, err
	}
	if err = checkSwitchFor(current, model, effort); err != nil {
		return Session{}, err
	}
	return update(m.root, id, func(s *Session) error {
		if s.Status == StatusCancelled && (model != "" || effort != "") {
			return fail(ErrStopped, "session is cancelled; start a new one with new --resume to continue this conversation")
		}
		if name != "" {
			s.Name = name
		}
		if model != "" {
			s.Model = model
		}
		if effort != "" {
			s.Effort = effort
		}
		return nil
	})
}

// SendResult says what became of a message: steered into the running turn, queued as
// the next one, or started because no worker was running.
type SendResult struct {
	ID   string `json:"id"`
	Mode string `json:"mode"`
}

// Send adds a message to the session, starting a worker if none is running.
func (m *Manager) Send(ctx context.Context, p SendParams) (SendResult, error) {
	if err := p.Validate(); err != nil {
		return SendResult{}, err
	}
	session, err := readSession(m.root, p.ID)
	if err != nil {
		return SendResult{}, err
	}
	// A fork without a native ID branches from its source on every turn, whether the
	// message is queued or starts a worker, so the source is checked here rather than
	// only in enqueue. It comes before the switch so a refused send changes nothing.
	if session.NativeID == "" && session.ForkedFrom != "" {
		if err = m.checkForkSource(session); err != nil {
			return SendResult{}, err
		}
	}
	switching := p.Model != "" || p.Effort != ""
	if switching {
		if _, err = m.applySwitch(p.ID, "", p.Model, p.Effort); err != nil {
			return SendResult{}, err
		}
	}
	return m.enqueue(p.ID, p.Text, switching, p.Env)
}

// checkForkSource refuses a turn that would branch from a native session another
// oneagent session is writing.
func (m *Manager) checkForkSource(s Session) error {
	err := m.refuseLiveResume(s.Engine, s.ForkedFrom, s.ForkForced)
	if errors.Is(err, ErrBusy) {
		return fail(ErrBusy, "cannot branch from native session %s again while it is in use; try again later", s.ForkedFrom)
	}
	return err
}

// compactJob is the queue entry that stands for a compaction. A message cannot hold a
// NUL, so it can never be one.
const compactJob = "\x00compact"

// Compact compacts the session's context through its CLI. It is a job in the queue like
// a message: when a turn is running it waits for that turn, and never runs beside it.
// The result is a status event in the transcript, with the token counts where the CLI
// reports them.
func (m *Manager) Compact(ctx context.Context, id string) (SendResult, error) {
	session, err := readSession(m.root, id)
	if err != nil {
		return SendResult{}, err
	}
	driver, err := engine.Lookup(session.Engine)
	if err != nil {
		return SendResult{}, err
	}
	if !driver.Capabilities().Compact {
		return SendResult{}, fail(ErrInvalid, "%s does not support compaction", session.Engine)
	}
	if session.NativeID == "" {
		return SendResult{}, fail(ErrInvalid, "the session has no native ID yet; start the first turn before compacting")
	}
	return m.enqueue(id, compactJob, true, nil)
}

// enqueue adds a job to the session's queue. A running worker takes it; text joins the
// running turn unless queueOnly. With no worker, a new one starts.
func (m *Manager) enqueue(id, text string, queueOnly bool, env map[string]string) (SendResult, error) {
	session, err := readSession(m.root, id)
	if err != nil {
		return SendResult{}, err
	}
	if session.Status == StatusCancelled {
		return SendResult{}, fail(ErrStopped, "session is cancelled; start a new one with new --resume to continue this conversation")
	}
	mode := ""
	if resp, err := request(m.root, id, message{Type: "input", Text: text, Queue: queueOnly, Env: env}); err == nil {
		mode = resp.Mode
	}
	if mode == "" {
		// A fork without a native ID branches again on this turn, so its source gets the
		// same check as when the fork was made.
		if session.NativeID == "" && session.ForkedFrom != "" {
			if err = m.checkForkSource(session); err != nil {
				return SendResult{}, err
			}
		}
		// No worker is running, or the one we reached is exiting. A new worker
		// waits for the old one's lock, then drains the queue.
		if _, err = update(m.root, id, func(s *Session) error {
			if s.Status == StatusCancelled {
				return fail(ErrStopped, "session is cancelled")
			}
			s.Queue = append(s.Queue, Job{Prompt: text, Env: env})
			s.Status = StatusInProgress
			s.Phase = PhaseStarting
			s.Error = ""
			return nil
		}); err != nil {
			return SendResult{}, err
		}
		if err = m.spawnWorker(id); err != nil {
			return SendResult{}, err
		}
		mode = "started"
	}
	return SendResult{ID: id, Mode: mode}, nil
}

// Archive puts a session away, or brings it back: an archived session stays out of the
// lists until --archived asks for it, but nothing is stopped or deleted.
func (m *Manager) Archive(ctx context.Context, id string, archived bool) (Session, error) {
	session, err := readSession(m.root, id)
	if err != nil {
		return Session{}, err
	}
	if session.Archived != archived {
		session.Archived = archived
		if err = writeSession(m.root, session); err != nil {
			return Session{}, err
		}
	}
	return session, nil
}

// Terminal reports whether a status is the end of a turn: it never changes again.
func Terminal(status string) bool {
	switch status {
	case StatusCompleted, StatusFailed, StatusIncomplete, StatusCancelled:
		return true
	}
	return false
}

// Stop ends the session's running turn and its CLI. A session at a terminal state with
// nothing left to run is returned unchanged: cancel is a request, and an ended turn stays
// ended. A failed session can still hold a live CLI, since a worker that fails leaves
// Active for the next one to adopt, so that one is stopped like any other.
func (m *Manager) Stop(ctx context.Context, id string) (Session, error) {
	session, err := readSession(m.root, id)
	if err != nil {
		return Session{}, err
	}
	if Terminal(session.Status) && session.Active == nil && len(session.Queue) == 0 {
		return session, nil
	}
	resp, err := request(m.root, id, message{Type: "stop"})
	if err == nil && resp.Session != nil && Terminal(resp.Session.Status) {
		return *resp.Session, nil
	}
	dir, dirErr := sessionDir(m.root, id)
	if dirErr != nil {
		return Session{}, dirErr
	}
	if workerLive(dir) {
		if err == nil {
			err = errors.New("the worker returned no status")
		}
		return Session{}, fmt.Errorf("cannot reach the running worker: %w", err)
	}
	// No worker is alive, but its CLI may be.
	if session, err = readSession(m.root, id); err != nil {
		return Session{}, err
	}
	if session.Active != nil {
		session.Active.Proc.Kill()
	}
	return update(m.root, id, func(s *Session) error {
		// Written before the status is saved: a reader that sees the session cancelled
		// and then reads the transcript must find this.
		if dropped := len(s.Queue); dropped > 0 {
			appendNotice(m.root, id, droppedNotice(dropped))
		}
		s.cancel()
		return nil
	})
}

// appendNotice adds a transcript entry when no worker is running to write it.
func appendNotice(root, id, text string) {
	dir, err := sessionDir(root, id)
	if err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, "events.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return
	}
	defer f.Close()
	data, err := json.Marshal(engine.Event{Time: time.Now().UTC(), Type: engine.TypeNotice, Text: text})
	if err != nil {
		return
	}
	_, _ = f.Write(append(data, '\n'))
}
