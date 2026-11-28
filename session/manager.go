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
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/AllenXu93/oneAgent/collect"
	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/handoff"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/workspace"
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

// DefaultFinalizerTTL bounds a turn's finalizer when the host does not say otherwise:
// the CLI waits this long for the host to finish before the worker releases it and
// records the finalizer as expired.
const DefaultFinalizerTTL = 10 * time.Minute

// Options configures a Manager.
type Options struct {
	// StateDir holds the sessions. Empty means ~/.local/state/oneagent.
	StateDir string
	// Config supplies the machine name and the collect settings that Run uses.
	Config config.Config
	// EnvFilter tightens what a session's worker and CLIs may inherit from the process
	// that starts them. It runs after engine.AgentEnv, which always drops SENATE_,
	// SENTA_, ONEAGENT_ and CLAUDECODE, so it can only remove more. The Manager applies
	// it once at creation and records the surviving variable names, not their values, so
	// a worker started later by another process applies the same rule. Settings.Env and
	// TurnSpec.Env are merged after it and are not filtered.
	EnvFilter      func([]string) []string
	WorkspaceRules func(context.Context, string, string) (string, error)
	TaskContext    func(ctx context.Context, machine, engine, nativeID, managedID, cwd string) string
}

// Manager creates, finds and drives managed sessions.
type Manager struct {
	root string
	opts Options
	// notifyMu guards the Notify watcher: notifyCh gets its signals, notifyRunning says
	// one is watching, and notifyEvery is how often it looks.
	notifyMu      sync.Mutex
	notifyCh      chan struct{}
	notifyRunning bool
	notifyEvery   time.Duration
	// resolver caches each directory's workspace across lists: resolving one
	// can run git for a worktree, which a list that runs every few seconds
	// cannot afford per row. resolverKey is the registry it was built from, so
	// adding, renaming or removing a workspace starts a fresh cache.
	resolverMu  sync.Mutex
	resolver    *workspace.Resolver
	resolverKey string
	// metaCache keeps the last read metadata of finished sessions. A list is
	// built on every daemon wake, and most sessions never change between
	// them; the file's stat says whether the parse is still current.
	metaMu        sync.Mutex
	metaCache     map[string]metaStamp
	taskContextMu sync.RWMutex
	taskContext   func(ctx context.Context, machine, engine, nativeID, managedID, cwd string) string
}

// metaStamp is a parsed session and the metadata file stat it came from. Only a
// session that inspect would return unchanged is kept: an active one may need
// its worker recovered, which a stat cannot tell.
type metaStamp struct {
	session  Session
	modified time.Time
	size     int64
}

// NewManager prepares the state directory. A config's [bin] table is applied to the
// engine here, so a host that builds config.Config itself gets the same paths as one
// that called config.Load. A host that uses the engine or clis packages without a
// manager calls engine.SetBinOverrides once instead.
//
// A Manager created without a config leaves the engine's paths alone: most commands
// create one only to reach the state directory, and must not undo what a host set.
func NewManager(opts Options) (*Manager, error) {
	root, err := stateDir(opts.StateDir)
	if err != nil {
		return nil, err
	}
	if opts.Config.Bin != nil {
		engine.SetBinOverrides(opts.Config.Bin)
	}
	return &Manager{root: root, opts: opts, taskContext: opts.TaskContext}, nil
}

// SetTaskContext installs a dynamic per-turn task-group context provider.
func (m *Manager) SetTaskContext(fn func(ctx context.Context, machine, engine, nativeID, managedID, cwd string) string) {
	m.taskContextMu.Lock()
	m.taskContext = fn
	m.taskContextMu.Unlock()
}

func (m *Manager) taskContextFor(ctx context.Context, machine, engineName, nativeID, managedID, cwd string) string {
	m.taskContextMu.RLock()
	fn := m.taskContext
	m.taskContextMu.RUnlock()
	if fn == nil {
		return ""
	}
	return strings.TrimSpace(fn(ctx, machine, engineName, nativeID, managedID, cwd))
}

// Root is the resolved state directory.
func (m *Manager) Root() string { return m.root }

// SessionSettings are what every turn of a session asks for. A change applies from the
// next turn on; a CLI process that is already running keeps what it has.
type SessionSettings struct {
	Model          string  `json:"model,omitempty"`
	Effort         string  `json:"effort,omitempty"`
	SystemPrompt   string  `json:"system_prompt,omitempty"`
	WorkspaceRules *string `json:"workspace_rules,omitempty"`
	NoTools        bool    `json:"no_tools,omitempty"`
	Interactive    bool    `json:"interactive,omitempty"`
	// ToolTimeout gives the CLI's own tools a default timeout, where its driver knows a
	// way to set one. Zero leaves the CLI's default alone.
	ToolTimeout time.Duration `json:"tool_timeout,omitempty"`
	// Degrade lets a driver without system prompts or images approximate them instead of
	// refusing: the system prompt becomes text at the front of the first prompt, and
	// images become a list of their paths at the end.
	Degrade bool `json:"degrade,omitempty"`
	// Env is the environment every turn of the session starts with. A turn can override
	// entries of its own.
	Env map[string]string `json:"env,omitempty"`
	// Labels are the host's own metadata about the session, such as its agent ID and the
	// session's purpose. They can be changed later and selected on in a list.
	Labels map[string]string `json:"labels,omitempty"`
}

// request is the engine request these settings ask for. The caller adds what belongs to
// the session or the turn rather than to the settings.
func (s SessionSettings) request(req engine.Request) engine.Request {
	req.Model, req.Effort = s.Model, s.Effort
	req.SystemPrompt, req.NoTools = s.SystemPrompt, s.NoTools
	req.Interactive = s.Interactive
	if s.WorkspaceRules != nil {
		req.WorkspaceRules = *s.WorkspaceRules
	}
	req.ToolTimeout, req.Degrade = s.ToolTimeout, s.Degrade
	return req
}

// TurnSpec is one message and what belongs to its turn alone.
type TurnSpec struct {
	Prompt string `json:"prompt"`
	// Images are for this turn only. The driver must declare the capability.
	Images []string `json:"images,omitempty"`
	// Env overrides the session's environment for this turn. A message steered into a
	// running turn ignores it: that process is already up.
	Env map[string]string `json:"env,omitempty"`
	// Labels belong to this turn, such as the host's dispatch ID. They are saved with
	// the turn and returned by Turn, so a host that restarts can tell which turn was
	// which.
	Labels map[string]string `json:"labels,omitempty"`
	// Deadline is when this turn must stop, in this machine's clock. The worker ends the
	// turn and reports it incomplete with kind timeout; the session stays usable. Zero
	// means no deadline.
	Deadline time.Time `json:"deadline,omitzero"`
	// Finalizer names what the host must do after this turn before its CLI is let go,
	// such as "senate/compact". The worker holds the CLI and Pending returns the turn
	// until the host calls Compact or Release. Empty means no finalizer.
	Finalizer string `json:"finalizer,omitempty"`
	// FinalizerTTL bounds the wait for the host. Zero uses DefaultFinalizerTTL.
	FinalizerTTL time.Duration `json:"finalizer_ttl,omitempty"`
	// CompactPrompt is the instruction a JobCompact runs with, where its CLI
	// accepts one. A message turn leaves it empty.
	CompactPrompt string `json:"compact_prompt,omitempty"`
	// RuntimeContext carries dynamic per-turn harness context (such as task-group
	// peer session IDs) generated right before a turn runs.
	RuntimeContext string `json:"runtime_context,omitempty"`
	// WorkspaceRules overrides the session's cached workspace rules for this turn
	// when refreshed from the gateway or local cache.
	WorkspaceRules *string `json:"workspace_rules,omitempty"`
}

// Steerable reports whether this message can join a turn that is already running.
// Anything that belongs to its turn alone cannot: the running process was started
// without it.
func (t TurnSpec) Steerable() bool {
	return len(t.Images) == 0 && len(t.Env) == 0 && len(t.Labels) == 0 && t.Deadline.IsZero() &&
		t.Finalizer == "" && t.CompactPrompt == ""
}

// withFinalizerTTL applies the default TTL to a turn that has a finalizer.
func withFinalizerTTL(t TurnSpec) TurnSpec {
	t.FinalizerTTL = finalizerTTL(t.Finalizer, t.FinalizerTTL)
	return t
}

// SettingsChange is what a message changes about its session from its turn on. A nil
// field is left alone; a pointer to an empty value clears it.
type SettingsChange struct {
	Model        *string
	Effort       *string
	SystemPrompt *string
	// ToolTimeout sets the session's tool timeout from this turn on. A different value
	// gives the message a turn of its own, so it runs with it.
	ToolTimeout *time.Duration
	// Degrade turns approximation on for the session from this turn on.
	Degrade *bool
}

// changed reports whether this change has anything to change.
func (c *SettingsChange) changed() bool {
	return c != nil && (c.Model != nil || c.Effort != nil || c.SystemPrompt != nil ||
		c.ToolTimeout != nil || c.Degrade != nil)
}

// RunParams describes a new session. Resume continues a native session as a new
// managed one. Bin is empty to use the CLI on PATH.
type RunParams struct {
	// AcceptOnLaunch returns when the first turn and its worker have been accepted.
	AcceptOnLaunch bool
	Engine         string
	CWD            string
	Resume         string
	// Fork branches Resume into a new native session instead of continuing it. The
	// original stays untouched. It needs Resume and an engine whose Capabilities.Fork
	// is true.
	Fork bool
	// ForkAt chooses where the branch starts: the conversation keeps its messages
	// through this one and drops the rest. It is a native message ID, or "N"/"turn:N"
	// for turn N of Resume, which this machine resolves from the transcript it recorded.
	// It needs Fork and an engine whose Capabilities.ForkAt is true.
	ForkAt string
	Name   string
	Bin    string
	// Workspace starts the session in a named workspace, using its path as cwd.
	Workspace string
	// CreateWorkspace registers a new workspace at CWD (or the current directory)
	// and starts the session in it.
	CreateWorkspace string
	// Worktree creates a git worktree of the workspace and starts the session there.
	Worktree string
	// Force resumes even if the native session file was just written.
	Force bool
	// Settings are what every turn of the session asks for.
	Settings SessionSettings
	// Turn is the first message and what belongs to its turn.
	Turn TurnSpec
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
	if !engine.ValidEffort(p.Settings.Effort) {
		return fail(ErrInvalid, "unsupported effort %q; choose one of %s", p.Settings.Effort, strings.Join(engine.Efforts, ", "))
	}
	if _, err = engine.MapEffort(driver, p.Settings.Effort); err != nil {
		return kindError{err, ErrInvalid}
	}
	if strings.HasPrefix(p.Resume, "-") || strings.HasPrefix(p.Settings.Model, "-") {
		return fail(ErrInvalid, "--resume and --model cannot start with -")
	}
	if p.Import != nil && p.Resume != "" {
		return fail(ErrInvalid, "importing a conversation cannot be combined with resume")
	}
	if p.Fork && p.Resume == "" {
		return fail(ErrInvalid, "forking needs --resume: name the native session to branch from")
	}
	if p.ForkAt != "" && !p.Fork {
		return fail(ErrInvalid, "forking at a message needs --fork")
	}
	if strings.HasPrefix(p.ForkAt, "-") || strings.ContainsRune(p.ForkAt, 0) {
		return fail(ErrInvalid, "the fork point cannot start with - or contain NUL")
	}
	if p.Workspace != "" && p.CreateWorkspace != "" {
		return fail(ErrInvalid, "--workspace and --create-workspace cannot be combined")
	}
	if p.Workspace != "" && p.CWD != "" {
		return fail(ErrInvalid, "--cwd cannot be combined with --workspace: the workspace supplies the directory")
	}
	if p.Worktree != "" && p.Workspace == "" && p.CreateWorkspace == "" && p.CWD == "" {
		return fail(ErrInvalid, "--worktree needs --workspace, --create-workspace, or --cwd")
	}
	if err = engine.CheckEnv(p.Settings.Env); err != nil {
		return fail(ErrInvalid, "%v", err)
	}
	if err = checkLabels(p.Settings.Labels); err != nil {
		return err
	}
	if p.Settings.ToolTimeout < 0 {
		return fail(ErrInvalid, "the tool timeout cannot be negative")
	}
	if err = validateTurn(p.Turn); err != nil {
		return err
	}
	// Refuse what the CLI cannot do now, not when the first turn starts: Run is where
	// the host can still choose another engine. The same check is what Start does, and
	// Degrade is part of the request, so a driver that can approximate is not refused.
	req := p.Settings.request(engine.Request{
		Resume: p.Resume, Fork: p.Fork, ForkAt: p.ForkAt, Images: p.Turn.Images, Hold: p.Turn.Finalizer != "",
	})
	if err = engine.Check(driver, req); err != nil {
		return kindError{err, ErrInvalid}
	}
	return nil
}

// validateTurn checks what belongs to a turn and needs no engine.
func validateTurn(t TurnSpec) error {
	if err := engine.CheckEnv(t.Env); err != nil {
		return fail(ErrInvalid, "%v", err)
	}
	for _, image := range t.Images {
		if strings.TrimSpace(image) == "" || strings.ContainsRune(image, 0) {
			return fail(ErrInvalid, "an image path is empty or contains NUL")
		}
	}
	if err := checkFinalizerName(t.Finalizer, t.FinalizerTTL); err != nil {
		return err
	}
	if err := checkLabels(t.Labels); err != nil {
		return err
	}
	return CheckText(t.Prompt)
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

// checkLabels refuses labels that could not be listed or selected on.
func checkLabels(labels map[string]string) error {
	for key, value := range labels {
		if key == "" {
			return fail(ErrInvalid, "a label needs a name")
		}
		if strings.ContainsAny(key, "=\x00") || strings.ContainsRune(value, 0) {
			return fail(ErrInvalid, "label %q cannot contain = or NUL", key)
		}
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
	// A CLI started with no environment cannot find PATH or HOME and fails in ways that
	// look like a broken engine, so an over-tight filter is refused here instead.
	names := envNames(m.sessionEnv())
	if len(names) == 0 {
		return Session{}, fail(ErrInvalid, "the environment filter kept no variables")
	}
	// A fork only reads the native session: the CLI copies it into a new one and never
	// writes to the original, so a source that is still running is fine. Resuming writes
	// into it, so that still refuses a live one.
	var terminalLock *os.File
	if p.Resume != "" && !p.Fork {
		terminalLock, err = m.lockNativeTerminal(p.Engine, p.Resume, unix.LOCK_SH)
		if err != nil {
			return Session{}, err
		}
		defer func() {
			if terminalLock != nil {
				terminalLock.Close()
			}
		}()
		if err = m.refuseLiveResume(p.Engine, p.Resume, p.Force); err != nil {
			return Session{}, err
		}
	}
	if p.ForkAt != "" {
		if p.ForkAt, err = m.resolveForkAt(p.Engine, p.Resume, p.ForkAt); err != nil {
			return Session{}, err
		}
	}
	var opening []engine.Event
	importedFrom, importPrompt := "", ""
	if p.Import != nil {
		rendered, events, notice := prepareImport(*p.Import, p.Turn.Prompt)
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
	if p.Settings.WorkspaceRules == nil && workspaceName != "" && m.opts.WorkspaceRules != nil && (p.Resume == "" || p.Fork) {
		registry, err := workspace.Open(m.root)
		if err != nil {
			return Session{}, err
		}
		entry, err := registry.Get(workspaceName)
		if err != nil {
			return Session{}, err
		}
		rules, err := m.opts.WorkspaceRules(ctx, entry.ID, p.Engine)
		if err != nil {
			opening = append(opening, engine.Event{
				Time: time.Now().UTC(), Turn: 0, Type: engine.TypeNotice,
				Text: "工作区规则读取失败，已降级继续运行: " + err.Error(),
			})
		} else if rules != "" {
			p.Settings.WorkspaceRules = &rules
		}
	}
	// A fork has no native ID of its own until its CLI reports one. Until then the
	// session must not look like the original: merging, resume checks and compaction
	// all go by NativeID.
	resumedFrom, forkedFrom, nativeID := p.Resume, "", p.Resume
	if p.Fork {
		resumedFrom, forkedFrom, nativeID = "", p.Resume, ""
	}
	if p.Turn.RuntimeContext == "" {
		p.Turn.RuntimeContext = m.taskContextFor(ctx, m.opts.Config.Machine, p.Engine, nativeID, "", dir)
	}
	if p.Engine == "codex" && m.opts.Config.Codex.Interactive {
		p.Settings.Interactive = true
	}
	session := Session{
		Machine: m.opts.Config.Machine, Origin: originManaged, Name: engine.Title(p.Name), Title: engine.Title(p.Turn.Prompt), Engine: p.Engine,
		CWD: dir, Workspace: workspaceName, Binary: binary, NativeID: nativeID,
		ResumedFrom: resumedFrom, ForkedFrom: forkedFrom, ForkAt: p.ForkAt,
		ImportedFrom: importedFrom, ImportPrompt: importPrompt, Status: StatusInProgress, Phase: PhaseStarting,
		SessionSettings: p.Settings,
		EnvNames:        names,
		Queue:           []Job{{TurnID: newTurnID(), Kind: JobMessage, TurnSpec: withFinalizerTTL(p.Turn)}},
	}
	if workspaceName != "" && p.Resume == "" {
		baselineCtx, cancel := context.WithTimeout(ctx, time.Second)
		session.ReviewBase = handoff.Baseline(baselineCtx, dir)
		cancel()
	}
	if err = createSession(m.root, &session); err != nil {
		return Session{}, err
	}
	if err = m.launch(session.ID, opening); err != nil {
		return Session{}, err
	}
	if terminalLock != nil {
		terminalLock.Close()
		terminalLock = nil
	}
	if p.AcceptOnLaunch {
		session.TurnID = session.Queue[0].TurnID
		return session, nil
	}
	deadline := time.Now().Add(startWait)
	for time.Now().Before(deadline) {
		current, err := readSession(m.root, session.ID)
		if err != nil {
			return Session{}, err
		}
		// A worker error before it takes the first turn is a startup failure.
		// Once the first turn starts, its outcome belongs to the session.
		if current.Phase == PhaseStarting && current.Status == StatusFailed {
			return Session{}, fmt.Errorf("session %s failed to start: %s", current.ID, current.Error)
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

// resolveForkAt returns the native message ID a fork starts at. A value that is already
// a message ID is used as it is. A number, or turn:N, names a turn of the native session,
// and the ID is the last message this machine recorded for that turn: forking there keeps
// that turn and drops what came after it.
func (m *Manager) resolveForkAt(engineName, native, at string) (string, error) {
	at = strings.TrimSpace(at)
	turn, isTurn := forkTurn(at)
	if !isTurn {
		return at, nil
	}
	if turn < 1 {
		return "", fail(ErrInvalid, "a fork turn starts at 1, got %d", turn)
	}
	sessions, err := m.list()
	if err != nil {
		return "", err
	}
	recorded := 0
	for _, s := range sessions {
		// Every session that resumes the same native session sees the same turns.
		if s.Engine != engineName || s.NativeID != native {
			continue
		}
		dir, err := sessionDir(m.root, s.ID)
		if err != nil {
			continue
		}
		events, _, err := readEvents(filepath.Join(dir, "events.jsonl"), 0, 0)
		if err != nil {
			continue
		}
		found := ""
		for _, event := range events {
			if event.NativeMessageID == "" {
				continue
			}
			if event.Turn > recorded {
				recorded = event.Turn
			}
			if event.Turn == turn {
				found = event.NativeMessageID
			}
		}
		if found != "" {
			return found, nil
		}
	}
	return "", fail(ErrInvalid, "no message is recorded for turn %d of native session %s (recorded through turn %d); pass the native message ID instead", turn, native, recorded)
}

// forkTurn reads a fork point that names a turn. A message ID is not one.
func forkTurn(at string) (int, bool) {
	digits := strings.TrimPrefix(at, "turn:")
	if digits == "" {
		return 0, false
	}
	turn, err := strconv.Atoi(digits)
	return turn, err == nil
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
		if s.Status == StatusInProgress || s.Status == StatusHeld || (s.Active != nil && s.Active.Proc.Alive()) {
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
	if native == "" {
		return m.refuseLiveResume(engineName, native, true)
	}
	lock, err := m.AcquireTerminal(engineName, native)
	if err != nil {
		return err
	}
	return lock.Close()
}

// List returns managed sessions, oldest first, keeping those that match opts. An empty
// opts returns all of them, archived ones included; unlike ListMerged there are no
// collected rows to merge, so it never guesses. Like Get, it recovers any session whose
// worker has died.
func (m *Manager) List(ctx context.Context, opts ListOptions) ([]Session, error) {
	sessions, err := m.list()
	if err != nil {
		return nil, err
	}
	sessions = slices.DeleteFunc(sessions, func(s Session) bool {
		return (opts.Active && !s.active()) ||
			(opts.Archived && !s.Archived) ||
			(opts.Engine != "" && s.Engine != opts.Engine) ||
			(opts.CWD != "" && !store.UnderDir(s.CWD, opts.CWD)) ||
			(opts.Workspace != "" && s.Workspace != opts.Workspace) ||
			!hasLabels(s.Labels, opts.Labels)
	})
	if opts.Limit > 0 && len(sessions) > opts.Limit {
		sessions = sessions[:opts.Limit]
	}
	return sessions, nil
}

// active reports whether a session is running or waiting for an answer, the same rule
// the merged list uses for collected rows.
func (s Session) active() bool {
	return s.Status == StatusInProgress || s.Status == StatusHeld ||
		s.Status == StatusIncomplete && s.IncompleteReason == store.ReasonInputRequired
}

// finalizerTTL applies the default TTL to a named finalizer. A zero TTL is the common
// case and means the default, not an immediate expiry.
func finalizerTTL(finalizer string, ttl time.Duration) time.Duration {
	if finalizer != "" && ttl == 0 {
		return DefaultFinalizerTTL
	}
	return ttl
}

// checkFinalizerName validates a finalizer and its TTL without looking at an engine.
func checkFinalizerName(finalizer string, ttl time.Duration) error {
	if ttl < 0 {
		return fail(ErrInvalid, "the finalizer TTL cannot be negative")
	}
	if finalizer == "" && ttl > 0 {
		return fail(ErrInvalid, "a finalizer TTL needs a finalizer name")
	}
	if strings.ContainsRune(finalizer, 0) {
		return fail(ErrInvalid, "a finalizer name cannot contain NUL")
	}
	return nil
}

// hasLabels reports whether every wanted label is on the session with that value.
func hasLabels(labels, wanted map[string]string) bool {
	for key, value := range wanted {
		if labels[key] != value {
			return false
		}
	}
	return true
}

func (m *Manager) list() ([]Session, error) {
	entries, err := os.ReadDir(m.root)
	if err != nil {
		return nil, err
	}
	sessions := []Session{}
	present := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if !validID.MatchString(entry.Name()) {
			continue
		}
		present[entry.Name()] = struct{}{}
		if session, ok := m.cachedSession(entry.Name()); ok {
			sessions = append(sessions, session)
			continue
		}
		session, err := m.inspect(entry.Name())
		if err != nil {
			return nil, fmt.Errorf("read session %s: %w", entry.Name(), err)
		}
		m.rememberSession(session)
		sessions = append(sessions, session)
	}
	m.forgetMissing(present)
	sort.Slice(sessions, func(i, j int) bool { return sessions[i].Created.Before(sessions[j].Created) })
	return sessions, nil
}

// forgetMissing drops cached metadata for sessions that no longer have a
// directory, so a deleted session does not stay in memory for the life of the
// daemon.
func (m *Manager) forgetMissing(present map[string]struct{}) {
	m.metaMu.Lock()
	defer m.metaMu.Unlock()
	for id := range m.metaCache {
		if _, ok := present[id]; !ok {
			delete(m.metaCache, id)
		}
	}
}

// cachedSession returns a finished session whose metadata file has not changed
// since it was parsed. An active session or one with a queue is never returned:
// inspect may need to recover its worker, which only running that check can tell.
func (m *Manager) cachedSession(id string) (Session, bool) {
	info, err := os.Stat(filepath.Join(m.root, id, "metadata.json"))
	if err != nil {
		return Session{}, false
	}
	m.metaMu.Lock()
	defer m.metaMu.Unlock()
	stamp, ok := m.metaCache[id]
	if !ok || !stamp.modified.Equal(info.ModTime()) || stamp.size != info.Size() {
		return Session{}, false
	}
	if stamp.session.Status == StatusInProgress || stamp.session.Status == StatusHeld || len(stamp.session.Queue) > 0 {
		return Session{}, false
	}
	return stamp.session, true
}

// rememberSession caches what inspect read, keyed by the metadata file's stat.
func (m *Manager) rememberSession(s Session) {
	if s.ID == "" || s.Status == StatusInProgress || s.Status == StatusHeld || len(s.Queue) > 0 {
		m.metaMu.Lock()
		delete(m.metaCache, s.ID)
		m.metaMu.Unlock()
		return
	}
	info, err := os.Stat(filepath.Join(m.root, s.ID, "metadata.json"))
	if err != nil {
		return
	}
	m.metaMu.Lock()
	if m.metaCache == nil {
		m.metaCache = map[string]metaStamp{}
	}
	m.metaCache[s.ID] = metaStamp{session: s, modified: info.ModTime(), size: info.Size()}
	m.metaMu.Unlock()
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

// SendParams is a message for a session. Change adjusts what the session asks for from
// this message on, as Set does, and then the message cannot join a running turn.
type SendParams struct {
	ID string
	// Turn is the message and what belongs to its turn.
	Turn TurnSpec
	// Change names what this message changes about the session. Nil leaves the session
	// as it is.
	Change *SettingsChange
	// QueueOnly asks for a turn of its own even when the message could join the
	// running one. A host that offers steering uses this to queue by default.
	QueueOnly bool
}

// Validate checks the message and what it changes. What the session's CLI can do is
// checked by Send, which knows which engine the session runs.
func (p SendParams) Validate() error {
	if p.Change != nil {
		if err := checkSwitch(valueOf(p.Change.Model), valueOf(p.Change.Effort)); err != nil {
			return err
		}
		if p.Change.ToolTimeout != nil && *p.Change.ToolTimeout < 0 {
			return fail(ErrInvalid, "the tool timeout cannot be negative")
		}
	}
	return validateTurn(p.Turn)
}

// valueOf returns a change's value, or the empty string when it is left alone.
func valueOf(field *string) string {
	if field == nil {
		return ""
	}
	return *field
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
	// Labels are merged into the session's: a value replaces the old one, and an empty
	// value removes the key. A nil map changes nothing.
	Labels map[string]string
}

// Set changes what the next turn and every one after it asks for. It sends no message.
// Another engine cannot take over a native session, so there is no way to change that.
// A name is display metadata, so it may change even after the session stopped.
func (m *Manager) Set(ctx context.Context, p SetParams) (Session, error) {
	if p.Name == "" && p.Model == "" && p.Effort == "" && p.Labels == nil {
		return Session{}, fail(ErrInvalid, "need --name, --model, --effort or --label")
	}
	if err := checkSwitch(p.Model, p.Effort); err != nil {
		return Session{}, err
	}
	if err := checkLabels(p.Labels); err != nil {
		return Session{}, err
	}
	name := ""
	if p.Name != "" {
		name = engine.Title(p.Name)
		if name == "" {
			return Session{}, fail(ErrInvalid, "the name is empty")
		}
	}
	changed, err := m.applySwitch(p.ID, name, p.Model, p.Effort)
	if err != nil || p.Labels == nil {
		return changed, err
	}
	return update(m.root, p.ID, func(s *Session) error {
		for key, value := range p.Labels {
			if value == "" {
				delete(s.Labels, key)
				continue
			}
			if s.Labels == nil {
				s.Labels = map[string]string{}
			}
			s.Labels[key] = value
		}
		return nil
	})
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
// the next one, or started because no worker was running. Done means the turn had
// already finished when a retried message arrived, so nothing was queued. TurnID is the
// turn the message belongs to, which Turn reads back.
type SendResult struct {
	ID     string `json:"id"`
	Mode   string `json:"mode"`
	TurnID string `json:"turn_id,omitempty"`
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
	driver, err := engine.Lookup(session.Engine)
	if err != nil {
		return SendResult{}, err
	}
	// What the session asks for from this message on, checked the way Start checks a
	// request, so a host learns now rather than from a failed turn.
	settings := session.SessionSettings
	switching := false
	if p.Change != nil {
		if p.Change.Model != nil {
			switching = true
			settings.Model = *p.Change.Model
		}
		if p.Change.Effort != nil {
			switching = true
			settings.Effort = *p.Change.Effort
		}
		if p.Change.SystemPrompt != nil {
			settings.SystemPrompt = *p.Change.SystemPrompt
			if *p.Change.SystemPrompt != session.SystemPrompt {
				switching = true
			}
		}
		if p.Change.ToolTimeout != nil {
			settings.ToolTimeout = *p.Change.ToolTimeout
			if *p.Change.ToolTimeout != session.ToolTimeout {
				switching = true
			}
		}
		if p.Change.Degrade != nil {
			settings.Degrade = *p.Change.Degrade
			if *p.Change.Degrade != session.Degrade {
				switching = true
			}
		}
	}
	req := settings.request(engine.Request{
		Resume: session.NativeID, Images: p.Turn.Images, Hold: p.Turn.Finalizer != "",
	})
	if err = engine.Check(driver, req); err != nil {
		return SendResult{}, kindError{err, ErrInvalid}
	}
	if switching {
		if _, err = m.applySwitch(p.ID, "", valueOf(p.Change.Model), valueOf(p.Change.Effort)); err != nil {
			return SendResult{}, err
		}
		if p.Change.SystemPrompt != nil && *p.Change.SystemPrompt != session.SystemPrompt ||
			p.Change.ToolTimeout != nil && *p.Change.ToolTimeout != session.ToolTimeout ||
			p.Change.Degrade != nil && *p.Change.Degrade != session.Degrade {
			if _, err = update(m.root, p.ID, func(s *Session) error {
				if p.Change.SystemPrompt != nil {
					s.SystemPrompt = *p.Change.SystemPrompt
				}
				if p.Change.ToolTimeout != nil {
					s.ToolTimeout = *p.Change.ToolTimeout
				}
				if p.Change.Degrade != nil {
					s.Degrade = *p.Change.Degrade
				}
				return nil
			}); err != nil {
				return SendResult{}, err
			}
		}
	}
	if p.Turn.RuntimeContext == "" {
		p.Turn.RuntimeContext = m.taskContextFor(ctx, session.Machine, session.Engine, session.NativeID, session.ID, session.CWD)
	}
	if p.Turn.WorkspaceRules == nil && session.Workspace != "" && m.opts.WorkspaceRules != nil {
		if registry, regErr := workspace.Open(m.root); regErr == nil {
			if entry, getErr := registry.Get(session.Workspace); getErr == nil {
				if rules, rulesErr := m.opts.WorkspaceRules(ctx, entry.ID, session.Engine); rulesErr == nil {
					p.Turn.WorkspaceRules = &rules
				}
			}
		}
	}
	// A message that cannot join a running turn gets one of its own, and so does one
	// that changes the session: the running process was started with the old settings.
	queueOnly := p.QueueOnly || switching || !p.Turn.Steerable()
	return m.enqueue(p.ID, Job{
		TurnID: newTurnID(), Kind: JobMessage, SeparateTurn: switching, TurnSpec: withFinalizerTTL(p.Turn),
	}, queueOnly)
}

// Queued reads the waiting messages in execution order without waking a worker.
func (m *Manager) Queued(id string) ([]store.QueuedMessage, error) {
	s, err := readSession(m.root, id)
	if err != nil {
		return nil, err
	}
	driver, err := engine.Lookup(s.Engine)
	if err != nil {
		return nil, err
	}
	canSteer := driver.Capabilities().Steer == engine.SteerNative && s.Active != nil
	items := make([]store.QueuedMessage, 0, len(s.Queue))
	for _, job := range s.Queue {
		if job.Kind == JobCompact {
			continue
		}
		items = append(items, store.QueuedMessage{
			TurnID: job.TurnID, Text: job.Prompt, Steerable: canSteer && job.steerable(),
			SeparateTurn: job.SeparateTurn || !job.TurnSpec.Steerable(),
		})
	}
	return items, nil
}

// Steer moves a queued message into the turn that is running, when the session's CLI
// can take it there. The message keeps its place in the queue until the worker
// answers that it joined, so a failed steer leaves it queued for its own turn.
func (m *Manager) Steer(ctx context.Context, id, turnID string) (SendResult, error) {
	if id == "" || turnID == "" {
		return SendResult{}, fail(ErrInvalid, "a session and a queued turn are needed")
	}
	session, err := readSession(m.root, id)
	if err != nil {
		return SendResult{}, err
	}
	var queued *Job
	for i := range session.Queue {
		if session.Queue[i].TurnID == turnID {
			queued = &session.Queue[i]
			break
		}
	}
	if queued == nil {
		return SendResult{}, fail(ErrInvalid, "turn %s is not queued", turnID)
	}
	if !queued.steerable() {
		return SendResult{}, fail(ErrInvalid, "this message needs a turn of its own")
	}
	resp, err := requestCtx(ctx, m.root, id, message{
		Type: "input", FromQueue: true, TurnID: queued.TurnID, Kind: queued.Kind, TurnSpec: queued.TurnSpec,
	})
	if err != nil {
		return SendResult{}, err
	}
	if resp.Mode != "steered" {
		// There is no turn to join: it finished first, and the message keeps its
		// own turn, or already ran.
		return SendResult{ID: id, Mode: resp.Mode, TurnID: turnID}, nil
	}
	return SendResult{ID: id, Mode: "steered", TurnID: resp.TurnID}, nil
}

// RemoveQueued removes a message still waiting in the session's queue, as the
// window does when the user edits or deletes it before it runs. A message the
// worker has already taken is active rather than queued, so the edit reports
// that it may have started instead of pretending it was removed.
func (m *Manager) RemoveQueued(_ context.Context, id, turnID string) error {
	if id == "" || turnID == "" {
		return fail(ErrInvalid, "a session and a queued turn are needed")
	}
	removed := false
	if _, err := update(m.root, id, func(s *Session) error {
		for i, job := range s.Queue {
			if job.TurnID != turnID {
				continue
			}
			s.Queue = append(s.Queue[:i], s.Queue[i+1:]...)
			removed = true
			// A worker that is still awake settles the state when it finds the
			// queue empty. With no worker left, the row would stay in progress
			// forever, so put it back to rest here.
			if len(s.Queue) == 0 && s.Active == nil && s.Status == StatusInProgress {
				s.Status, s.Phase = StatusCompleted, ""
			}
			return nil
		}
		return nil
	}); err != nil {
		return err
	}
	if !removed {
		return fail(ErrInvalid, "turn %s is no longer queued; it may have started", turnID)
	}
	return nil
}

// Compact compacts the session's context through its CLI. It is a job in the queue like
// a message: when a turn is running it waits for that turn, and never runs beside it.
// The result is a status event in the transcript, with the token counts where the CLI
// reports them.
func (m *Manager) Compact(ctx context.Context, id string) (SendResult, error) {
	return m.compact(ctx, id, newTurnID(), "")
}

// CompactWith is Compact with an instruction for the CLI to follow, such as
// what to keep in the summary. It is refused when the driver does not accept one.
func (m *Manager) CompactWith(ctx context.Context, id, prompt string) (SendResult, error) {
	return m.compact(ctx, id, newTurnID(), strings.TrimSpace(prompt))
}

// compact schedules a compaction with the given turn ID, which a host reconciling an
// expired finalizer saves first so every host waits for the same turn.
func (m *Manager) compact(ctx context.Context, id, turnID, prompt string) (SendResult, error) {
	session, err := readSession(m.root, id)
	if err != nil {
		return SendResult{}, err
	}
	driver, err := engine.Lookup(session.Engine)
	if err != nil {
		return SendResult{}, err
	}
	caps := driver.Capabilities()
	if !caps.Compact {
		return SendResult{}, fail(ErrInvalid, "%s does not support compaction", session.Engine)
	}
	if prompt != "" && !caps.CompactPrompt {
		return SendResult{}, fail(ErrInvalid, "%s does not accept compaction instructions", session.Engine)
	}
	if session.NativeID == "" {
		return SendResult{}, fail(ErrInvalid, "the session has no native ID yet; start the first turn before compacting")
	}
	return m.enqueue(id, Job{TurnID: turnID, Kind: JobCompact, TurnSpec: TurnSpec{CompactPrompt: prompt}}, true)
}

// enqueue adds a job to the session's queue. A running worker takes it; a message joins
// the running turn unless queueOnly. With no worker, a new one starts. The job's TurnID
// is assigned by the caller so Send can return it before the turn starts.
func (m *Manager) enqueue(id string, job Job, queueOnly bool) (SendResult, error) {
	session, err := readSession(m.root, id)
	if err != nil {
		return SendResult{}, err
	}
	if session.Status == StatusCancelled {
		return SendResult{}, fail(ErrStopped, "session is cancelled; start a new one with new --resume to continue this conversation")
	}
	if session.NativeID != "" {
		lock, err := m.lockNativeTerminal(session.Engine, session.NativeID, unix.LOCK_SH)
		if err != nil {
			return SendResult{}, err
		}
		defer lock.Close()
	}
	mode := ""
	if resp, err := request(m.root, id, message{
		Type: "input", Queue: queueOnly, SeparateTurn: job.SeparateTurn,
		TurnID: job.TurnID, Kind: job.Kind, TurnSpec: job.TurnSpec,
	}); err == nil {
		mode = resp.Mode
		if mode == "steered" && resp.TurnID != "" {
			// The message joined a turn that already had an ID.
			job.TurnID = resp.TurnID
		}
	}
	if mode == "" {
		// The worker may have queued the message and died, or sent it on without us
		// hearing the answer. Its turn ID says whether this message is already somewhere:
		// appending it again would run it twice.
		if hasTurnResult(m.root, id, job.TurnID) {
			return SendResult{ID: id, Mode: "done", TurnID: job.TurnID}, nil
		}
		queued := false
		// No worker is running, or the one we reached is exiting. A new worker
		// waits for the old one's lock, then drains the queue.
		if _, err = update(m.root, id, func(s *Session) error {
			if s.Status == StatusCancelled {
				return fail(ErrStopped, "session is cancelled")
			}
			if s.Active != nil && s.Active.ID == job.TurnID || hasQueuedTurn(s.Queue, job.TurnID) {
				queued = true
				return nil
			}
			s.Queue = append(s.Queue, job)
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
		if queued {
			mode = "queued"
		}
	}
	return SendResult{ID: id, Mode: mode, TurnID: job.TurnID}, nil
}

// Archive puts a session away, or brings it back: an archived session stays out of the
// lists until --archived asks for it, but nothing is stopped or deleted.
func (m *Manager) Archive(ctx context.Context, id string, archived bool) (Session, error) {
	if err := ctx.Err(); err != nil {
		return Session{}, err
	}
	return writeMetadata(m.root, id, func(s *Session) (bool, error) {
		if s.Archived == archived {
			return false, nil
		}
		s.Archived = archived
		return true, nil
	})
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
	var cancelled *ActiveTurn
	if session.Active != nil {
		session.Active.Proc.Kill()
		if session.Active.ID != "" {
			active := *session.Active
			cancelled = &active
		}
	}
	// A held turn published its result before its worker died; stopping after that does
	// not rewrite what the turn did.
	if cancelled != nil && !hasTurnResult(m.root, id, cancelled.ID) {
		// The turn's process is gone, and no worker is left to report it.
		_ = appendTurnResult(m.root, id, TurnResult{
			ID: cancelled.ID, N: cancelled.N, Status: StatusCancelled,
			Started: cancelled.Started, Finished: time.Now().UTC(),
		})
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

// Cancel ends one turn and leaves the session usable: turns queued behind it still run,
// and a later message continues the same conversation. The turn's result is saved, so it
// can be read after a restart too. A turn that has already finished is returned as it
// ended; a turn that never existed is ErrNotFound.
func (m *Manager) Cancel(ctx context.Context, id, turnID string) (TurnResult, error) {
	if turnID == "" {
		return TurnResult{}, fail(ErrInvalid, "a turn ID is required")
	}
	if resp, err := request(m.root, id, message{Type: "cancel", TurnID: turnID}); err == nil {
		if resp.Turn != nil {
			return *resp.Turn, nil
		}
		return TurnResult{}, errors.New("the worker returned no turn result")
	} else {
		dir, dirErr := sessionDir(m.root, id)
		if dirErr != nil {
			return TurnResult{}, dirErr
		}
		if workerLive(dir) {
			return TurnResult{}, fmt.Errorf("cannot reach the running worker: %w", err)
		}
	}
	// No worker is alive, but the turn's CLI may be, and a queued turn is still queued.
	session, err := readSession(m.root, id)
	if err != nil {
		return TurnResult{}, err
	}
	if session.Active != nil && session.Active.ID == turnID {
		if saved, ok := savedTurnResult(m.root, id, turnID); ok {
			// A held turn published its result before its worker died; the turn is over
			// even though the CLI may not be.
			session.Active.Proc.Kill()
			return saved, nil
		}
		session.Active.Proc.Kill()
		result := TurnResult{
			ID: turnID, N: session.Active.N, Status: StatusCancelled,
			Started: session.Active.Started, Finished: time.Now().UTC(),
		}
		if err = appendTurnResult(m.root, id, result); err != nil {
			return TurnResult{}, err
		}
		status := StatusCompleted
		if len(session.Queue) > 0 {
			status = StatusInProgress
		}
		if _, err = update(m.root, id, func(s *Session) error {
			s.Active, s.Phase = nil, ""
			if s.Status != StatusCancelled {
				s.Status, s.Error = status, ""
			}
			return nil
		}); err != nil {
			return TurnResult{}, err
		}
		if status == StatusInProgress {
			if err = m.spawnWorker(id); err != nil {
				return TurnResult{}, err
			}
		}
		return result, nil
	}
	for i, job := range session.Queue {
		if job.TurnID != turnID {
			continue
		}
		result := TurnResult{ID: turnID, Status: StatusCancelled, Finished: time.Now().UTC(), Labels: job.Labels}
		if err = appendTurnResult(m.root, id, result); err != nil {
			return TurnResult{}, err
		}
		_, err = update(m.root, id, func(s *Session) error {
			s.Queue = append(s.Queue[:i], s.Queue[i+1:]...)
			if s.Status == StatusInProgress && s.Active == nil && len(s.Queue) == 0 {
				s.Status = StatusCompleted
			}
			return nil
		})
		return result, err
	}
	return TurnResult{}, fail(ErrNotFound, "session %s has no turn %s", id, turnID)
}

// appendNotice adds a transcript entry when no worker is running to write it.
func appendNotice(root, id, text string) {
	dir, err := sessionDir(root, id)
	if err != nil {
		return
	}
	lock, err := lockLogAppend(dir)
	if err != nil {
		return
	}
	defer lock.Close()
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
