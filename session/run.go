//go:build darwin || linux

package session

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/collect"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/AllenXu93/oneAgent/pkg/workspace"
	"golang.org/x/sys/unix"
)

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

// request is the engine request these settings ask for. The caller adds what belongs to
// the session or the turn rather than to the settings.
func (s SessionSettings) request(req engine.Request) engine.Request {
	req.Model, req.Effort = s.Model, s.Effort
	req.SystemPrompt, req.NoTools = s.SystemPrompt, s.NoTools
	req.Interactive = s.Interactive
	req.UnsafeBypass = s.UnsafeBypass
	if s.WorkspaceRules != nil {
		req.WorkspaceRules = *s.WorkspaceRules
	}
	req.ToolTimeout, req.Degrade = s.ToolTimeout, s.Degrade
	return req
}

// Steerable checks the default tier without assuming driver support for image steering.
// Anything that belongs to its turn alone cannot: the running process was started
// without it.
func (t TurnSpec) Steerable() bool { return t.steerableWith("", false) }

func (t TurnSpec) steerableWith(activeTier string, imageSteer bool) bool {
	return (len(t.Images) == 0 || imageSteer) && len(t.Env) == 0 && len(t.Labels) == 0 && t.Deadline.IsZero() &&
		t.Finalizer == "" && t.CompactPrompt == "" && t.ServiceTier == activeTier
}

// withFinalizerTTL applies the default TTL to a turn that has a finalizer.
func withFinalizerTTL(t TurnSpec) TurnSpec {
	t.FinalizerTTL = finalizerTTL(t.Finalizer, t.FinalizerTTL)
	return t
}

// changed reports whether this change has anything to change.
func (c *SettingsChange) changed() bool {
	return c != nil && (c.Model != nil || c.Effort != nil || c.SystemPrompt != nil ||
		c.ToolTimeout != nil || c.Degrade != nil)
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
		Resume: p.Resume, Fork: p.Fork, ForkAt: p.ForkAt, Images: p.Turn.Images, Hold: p.Turn.Finalizer != "", ServiceTier: p.Turn.ServiceTier,
	})
	if p.Import != nil && p.Import.AgyBranch && len(p.Import.Images) > 0 {
		req.Images = append(append([]string{}, p.Import.Images...), req.Images...)
		req.RequireImageContent = true
	}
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
	var importImages []string
	if p.Import != nil && p.Import.AgyBranch {
		rendered, events, err := prepareAgyBranch(*p.Import, p.Turn.Prompt)
		if err != nil {
			return Session{}, err
		}
		opening, importedFrom, importPrompt, importImages = events, p.Import.From, rendered, p.Import.Images
	} else if p.Import != nil {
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
	// Apply the host default only to new sessions, including new forks.
	// A resumed native thread already has its own permission profile.
	if p.Engine == "codex" && resumedFrom == "" && !p.Settings.UnsafeBypass && m.opts.Config.Codex.Interactive {
		p.Settings.Interactive = true
	}
	title := engine.PromptTitle(p.Engine, p.Turn.Prompt)
	session := Session{
		Machine: m.opts.Config.Machine, Origin: originManaged, Name: engine.Title(p.Name), Title: title, Engine: p.Engine,
		CWD: dir, Workspace: workspaceName, Binary: binary, NativeID: nativeID,
		ResumedFrom: resumedFrom, ForkedFrom: forkedFrom, ForkAt: p.ForkAt,
		ImportedFrom: importedFrom, ImportPrompt: importPrompt, ImportImages: importImages, Status: StatusInProgress, Phase: PhaseStarting,
		SessionSettings: p.Settings,
		EnvNames:        names,
		Queue:           []Job{{TurnID: newTurnID(), Kind: JobMessage, TurnSpec: withFinalizerTTL(p.Turn)}},
	}
	// Keep automatic reviews off the active list from creation, including
	// while the original engine is still generating their result.
	session.Archived = session.autoArchiveReview()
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
			s.Status, s.Error, s.Queue, s.ImportPrompt, s.ImportImages, s.Phase = StatusFailed, err.Error(), nil, "", nil, ""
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
