//go:build darwin || linux

// Package session runs managed sessions: a conversation with an agent CLI that keeps
// going between turns. A session is a directory of files under the state directory,
// served by a short-lived worker process. Nothing here prints, reads os.Args or exits,
// so an entry point such as cli, an API or a dashboard can all call it.
package session

import (
	"context"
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
	Name   string
	Bin    string
	Prompt string
	// Force resumes even if the native session file was just written.
	Force bool
}

// Validate checks what does not depend on this machine's files.
func (p RunParams) Validate() error {
	driver, err := engine.Lookup(p.Engine)
	if err != nil {
		return kindError{err, ErrInvalid}
	}
	if !engine.ValidEffort(p.Effort) {
		return fail(ErrInvalid, "不支持的思考强度 %q，可选 %s", p.Effort, strings.Join(engine.Efforts, "、"))
	}
	if _, err = engine.MapEffort(driver, p.Effort); err != nil {
		return kindError{err, ErrInvalid}
	}
	if strings.HasPrefix(p.Resume, "-") || strings.HasPrefix(p.Model, "-") {
		return fail(ErrInvalid, "--resume 和 --model 不能以 - 开头")
	}
	return CheckText(p.Prompt)
}

// CheckText refuses an empty or oversized prompt or message.
func CheckText(text string) error {
	if strings.TrimSpace(text) == "" {
		return fail(ErrInvalid, "文本不能为空")
	}
	if len(text) > MaxText || strings.ContainsRune(text, 0) {
		return fail(ErrInvalid, "文本超过 1 MiB 或包含 NUL")
	}
	return nil
}

// Run creates a session and waits until its worker has started the first turn.
func (m *Manager) Run(ctx context.Context, p RunParams) (Session, error) {
	if err := p.Validate(); err != nil {
		return Session{}, err
	}
	dir, err := resolveDir(p.CWD)
	if err != nil {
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
	if p.Resume != "" {
		if err = m.refuseLiveResume(p.Engine, p.Resume, p.Force); err != nil {
			return Session{}, err
		}
	}
	session := Session{
		Machine: m.opts.Config.Machine, Origin: originManaged, Name: p.Name, Engine: p.Engine,
		CWD: dir, Binary: binary, Model: p.Model, Effort: p.Effort, NativeID: p.Resume, ResumedFrom: p.Resume,
		Status: StatusStarting, Queue: []string{p.Prompt},
	}
	if err = createSession(m.root, &session); err != nil {
		return Session{}, err
	}
	if err = m.spawnWorker(session.ID); err != nil {
		_, _ = update(m.root, session.ID, func(s *Session) error {
			s.Status, s.Error, s.Queue = StatusFailed, err.Error(), nil
			return nil
		})
		return Session{}, err
	}
	deadline := time.Now().Add(startWait)
	for time.Now().Before(deadline) {
		current, err := readSession(m.root, session.ID)
		if err != nil {
			return Session{}, err
		}
		if current.Status != StatusStarting {
			return current, nil
		}
		select {
		case <-ctx.Done():
			return Session{}, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
	return Session{}, fmt.Errorf("Session %s 未在 8 秒内就绪，请查看 show 和 worker.log", session.ID)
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
		return "", fail(ErrInvalid, "cwd 必须是目录")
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
	for _, s := range sessions {
		if s.Engine != engineName || s.NativeID != native {
			continue
		}
		if s.Status == StatusWorking || s.Status == StatusStarting {
			return fail(ErrBusy, "原生 Session %s 正在 %s 中运行；用 send 追加任务", native, s.ID)
		}
		// Our own session has finished, so a recent write means nothing.
		return nil
	}
	if force {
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
			return fail(ErrBusy, "原生 Session %s 在 %v 内有写入，可能仍在别处运行；确认后加 --force", native, resumeQuietPeriod)
		}
	}
	return nil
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
			return nil, fmt.Errorf("读取 Session %s: %w", entry.Name(), err)
		}
		sessions = append(sessions, session)
	}
	sort.Slice(sessions, func(i, j int) bool { return sessions[i].Created.Before(sessions[j].Created) })
	return sessions, nil
}

// Get returns one session.
func (m *Manager) Get(ctx context.Context, id string) (Session, error) { return m.inspect(id) }

// ReadParams selects events: those after a cursor, or only the last Tail of them in the
// view, so a Tail of a chat is that many lines of chat.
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
	return store.Transcript{Session: p.ID, Status: session.Status, Events: events, Next: next, Pending: pending}, nil
}

// SendParams is a message for a session. A Model or Effort changes the session from
// this message on, as Set does, and then the message cannot join a running turn.
type SendParams struct {
	ID     string
	Text   string
	Model  string
	Effort string
}

// Validate checks the message and what it switches.
func (p SendParams) Validate() error {
	if err := checkSwitch(p.Model, p.Effort); err != nil {
		return err
	}
	return CheckText(p.Text)
}

// checkSwitch checks a model and effort without looking at the session's engine.
func checkSwitch(model, effort string) error {
	if strings.HasPrefix(model, "-") {
		return fail(ErrInvalid, "--model 不能以 - 开头")
	}
	if !engine.ValidEffort(effort) {
		return fail(ErrInvalid, "不支持的思考强度 %q，可选 %s", effort, strings.Join(engine.Efforts, "、"))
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
		return fail(ErrInvalid, "%s 不能在同一个 Session 里换模型", session.Engine)
	}
	if _, err = engine.MapEffort(driver, effort); err != nil {
		return kindError{err, ErrInvalid}
	}
	return nil
}

// SetParams changes the model or effort of the session's later turns. The unified
// effort scale is engine.Efforts.
type SetParams struct {
	ID     string
	Model  string
	Effort string
}

// Set changes what the next turn and every one after it asks for. It sends no message.
// Another engine cannot take over a native session, so there is no way to change that.
func (m *Manager) Set(ctx context.Context, p SetParams) (Session, error) {
	if p.Model == "" && p.Effort == "" {
		return Session{}, fail(ErrInvalid, "需要 --model 或 --effort")
	}
	if err := checkSwitch(p.Model, p.Effort); err != nil {
		return Session{}, err
	}
	return m.applySwitch(p.ID, p.Model, p.Effort)
}

func (m *Manager) applySwitch(id, model, effort string) (Session, error) {
	current, err := readSession(m.root, id)
	if err != nil {
		return Session{}, err
	}
	if err = checkSwitchFor(current, model, effort); err != nil {
		return Session{}, err
	}
	return update(m.root, id, func(s *Session) error {
		if s.Status == StatusStopped {
			return fail(ErrStopped, "Session 已停止；用 run --resume 开新 Session 继续这段对话")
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
	switching := p.Model != "" || p.Effort != ""
	if switching {
		if _, err := m.applySwitch(p.ID, p.Model, p.Effort); err != nil {
			return SendResult{}, err
		}
	}
	return m.enqueue(p.ID, p.Text, switching)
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
		return SendResult{}, fail(ErrInvalid, "%s 不支持压缩", session.Engine)
	}
	if session.NativeID == "" {
		return SendResult{}, fail(ErrInvalid, "Session 还没有原生 ID，无法压缩；等第一轮开始后再试")
	}
	return m.enqueue(id, compactJob, true)
}

// enqueue adds a job to the session's queue. A running worker takes it; text joins the
// running turn unless queueOnly. With no worker, a new one starts.
func (m *Manager) enqueue(id, text string, queueOnly bool) (SendResult, error) {
	session, err := readSession(m.root, id)
	if err != nil {
		return SendResult{}, err
	}
	if session.Status == StatusStopped {
		return SendResult{}, fail(ErrStopped, "Session 已停止；用 run --resume 开新 Session 继续这段对话")
	}
	mode := ""
	if resp, err := request(m.root, id, message{Type: "input", Text: text, Queue: queueOnly}); err == nil {
		mode = resp.Mode
	}
	if mode == "" {
		// No worker is running, or the one we reached is exiting. A new worker
		// waits for the old one's lock, then drains the queue.
		if _, err = update(m.root, id, func(s *Session) error {
			if s.Status == StatusStopped {
				return fail(ErrStopped, "Session 已停止")
			}
			s.Queue = append(s.Queue, text)
			s.Status = StatusStarting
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

// Stop ends the session's running turn and its CLI. A stopped session cannot be sent to.
func (m *Manager) Stop(ctx context.Context, id string) (Session, error) {
	session, err := readSession(m.root, id)
	if err != nil {
		return Session{}, err
	}
	if session.Status == StatusStopped {
		return session, nil
	}
	resp, err := request(m.root, id, message{Type: "stop"})
	if err == nil && resp.Session != nil && resp.Session.Status == StatusStopped {
		return *resp.Session, nil
	}
	dir, dirErr := sessionDir(m.root, id)
	if dirErr != nil {
		return Session{}, dirErr
	}
	if workerLive(dir) {
		if err == nil {
			err = errors.New("worker 未返回状态")
		}
		return Session{}, fmt.Errorf("无法联系运行中的 worker: %w", err)
	}
	// No worker is alive, but its CLI may be.
	if session, err = readSession(m.root, id); err != nil {
		return Session{}, err
	}
	if session.Active != nil {
		session.Active.Proc.Kill()
	}
	return update(m.root, id, func(s *Session) error {
		s.Status, s.Error, s.Queue, s.Active = StatusStopped, "", nil, nil
		return nil
	})
}
