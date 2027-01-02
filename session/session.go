//go:build darwin || linux

package session

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

// Session statuses, the same vocabulary as the protocol.
const (
	StatusInProgress = "in_progress"
	StatusCompleted  = "completed"
	StatusFailed     = "failed"
	StatusIncomplete = "incomplete" // a turn stopped short; the reason says why
	StatusCancelled  = "cancelled"
	// StatusHeld is a turn whose result is out while its CLI waits for the host's
	// finalizer. It ends when the host finishes or the finalizer's TTL runs out.
	StatusHeld = "held"
)

// PhaseStarting marks a session whose worker has not taken the first turn yet. It
// is an implementation detail of the local manager, not a status: the session is
// in_progress either way.
const PhaseStarting = "starting"

// sessionVersion is the format of metadata.json. A reader refuses a higher one.
const sessionVersion = 1

const (
	originManaged = "managed"

	startingGrace = 15 * time.Second
)

// Job is one queued message and what its turn runs with. Env overrides the session's
// Env for this turn, and Images, Labels, Deadline and Finalizer are this turn's only.
type Job struct {
	// TurnID is assigned when the job is queued, so the sender can return it before the
	// turn starts. A job saved before this field existed gets one when it runs.
	TurnID string `json:"turn_id,omitempty"`
	// Kind says what the job is: JobMessage, JobCompact, or empty for a message.
	Kind string `json:"kind,omitempty"`
	// SeparateTurn keeps a message that switches session settings out of the
	// already-running process, even when the queue is read by another client.
	SeparateTurn bool `json:"separate_turn,omitempty"`
	TurnSpec
}

func (j Job) steerable(active *ActiveTurn, imageSteer bool) bool {
	return j.TurnID != "" && j.Kind != JobCompact && !j.SeparateTurn && j.TurnSpec.steerableWith(active.serviceTier(), imageSteer)
}

// UnmarshalJSON also accepts the older form of a queue entry, a bare prompt string.
func (j *Job) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		var prompt string
		if err := json.Unmarshal(data, &prompt); err != nil {
			return err
		}
		*j = Job{TurnSpec: TurnSpec{Prompt: prompt}}
		return nil
	}
	type job Job
	var value job
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	*j = Job(value)
	return nil
}

// hasQueuedTurn reports whether the queue already holds the turn.
func hasQueuedTurn(queue []Job, turnID string) bool {
	for _, job := range queue {
		if job.TurnID == turnID {
			return true
		}
	}
	return false
}

// What a queued job is.
const (
	// JobMessage runs the job's prompt.
	JobMessage = "message"
	// JobCompact compacts the session without a message.
	JobCompact = "compact"
	// compactJob is how a compaction was written before jobs had a kind. A job saved by
	// an older manager still runs as one.
	compactJob = "\x00compact"
)

// ActiveTurn is a turn that a worker has taken from the queue.
type ActiveTurn struct {
	// Only request IDs and kinds belong in list metadata, never action payloads.
	PendingActions map[string]string `json:"pending_actions,omitempty"`
	N              int               `json:"n"`
	ID             string            `json:"id,omitempty"`
	// Kind is the job's kind, saved so a takeover worker knows whether this turn runs a
	// message or compacts the session.
	Kind string `json:"kind,omitempty"`
	TurnSpec
	// Held says the turn's CLI is kept alive for its finalizer, and HeldUntil is when
	// the hold ends if the host has not finished by then.
	Held      bool      `json:"held,omitempty"`
	HeldUntil time.Time `json:"held_until,omitzero"`
	// Send is what the CLI receives instead of Prompt, when the turn opens with an
	// imported conversation. The transcript records only Prompt.
	Send string `json:"send,omitempty"`
	// SendImages are already present in the imported journal. Only the CLI needs
	// them again, ahead of the attachments belonging to this turn.
	SendImages []string `json:"send_images,omitempty"`
	// Started is when the worker took the turn, for the result it leaves behind.
	Started time.Time   `json:"started_at,omitzero"`
	Proc    engine.Proc `json:"proc"`
	// WaitingForWriter records that Codex rejected resume before the message ran.
	WaitingForWriter bool `json:"waiting_for_writer,omitempty"`
	// CodexQueue records a native submission attempt that must only be read back.
	CodexQueue *engine.CodexQueueAttempt `json:"codex_queue,omitempty"`
}

func (a *ActiveTurn) externalWriter() bool {
	return a != nil && (a.WaitingForWriter || a.CodexQueue != nil)
}

func (a *ActiveTurn) serviceTier() string {
	if a == nil || a.externalWriter() {
		return ""
	}
	return a.ServiceTier
}

// Session is one conversation. The worker process exists only while turns run, so
// a session between turns costs nothing and survives anything but its files being removed.
type Session struct {
	ID      string `json:"id"`
	Machine string `json:"machine"`
	Origin  string `json:"origin"`
	Name    string `json:"name,omitempty"`
	Title   string `json:"title,omitempty"`
	Engine  string `json:"engine"`
	CWD     string `json:"cwd"`
	// Workspace is the named workspace this session was started in, if any.
	Workspace  string `json:"workspace,omitempty"`
	ReviewBase string `json:"review_base,omitempty"`
	// Archived keeps the session out of lists until --archived asks for it. The driver may
	// also move the native transcript into its archive.
	Archived bool   `json:"archived,omitempty"`
	Binary   string `json:"binary"`
	// EnvNames are the variable names the session's worker and CLIs may inherit from
	// the process that starts them, fixed when the session was created. Only names are
	// kept, never values. Nil is a session from before this field: its workers use
	// engine.AgentEnv. An empty list is a session that inherits nothing.
	EnvNames []string `json:"env_names"`
	// SessionSettings are what every turn of this session asks for: the model, effort,
	// system prompt, tools, environment and labels. run, set and send change them.
	SessionSettings
	// ModelUsed and EffortUsed are what the last successful turn ran with: the model
	// the CLI reported, and the effort after mapping to the CLI's scale.
	ModelUsed   string `json:"model_used,omitempty"`
	EffortUsed  string `json:"effort_used,omitempty"`
	NativeID    string `json:"native_id,omitempty"`
	ResumedFrom string `json:"resumed_from,omitempty"`
	// ForkedFrom names the native session this one branched from. Unlike ResumedFrom,
	// the original is left untouched. The first turn forks; later turns resume the
	// new native session normally.
	ForkedFrom string `json:"forked_from,omitempty"`
	// ForkAt is the native message the fork starts at. Later turns keep branching from
	// ForkedFrom until the CLI reports a new ID, and they must branch at the same point:
	// a different one would lose the messages the first turn built on.
	ForkAt string `json:"fork_at,omitempty"`
	// ImportedFrom names the session whose conversation this one opened with. The
	// copied messages are marked imported in the transcript.
	ImportedFrom string `json:"imported_from,omitempty"`
	// ImportPrompt is the first queued task with the imported conversation rendered
	// ahead of it. The first turn takes it as ActiveTurn.Send.
	ImportPrompt string   `json:"import_prompt,omitempty"`
	ImportImages []string `json:"import_images,omitempty"`
	Status       string   `json:"status"`
	// Phase is PhaseStarting while a worker has not taken the first turn yet.
	Phase string `json:"phase,omitempty"`
	// IncompleteReason says why an incomplete turn stopped short: input_required,
	// timeout, budget or interrupted.
	IncompleteReason string `json:"incomplete_reason,omitempty"`
	Error            string `json:"error,omitempty"`
	Queue            []Job  `json:"queue,omitempty"`
	// NotificationSteers tracks a watch delivery from just before submission
	// until confirmation. Its key is the notification's deterministic turn ID.
	NotificationSteers map[string]notificationSteer `json:"notification_steers,omitempty"`
	Turns              int                          `json:"turns,omitempty"`
	// Version is the metadata format. Older files have none and are version 1.
	Version int `json:"version,omitempty"`
	// TurnID is the most recent turn, running or finished. Events carry the same ID,
	// so a turn can be read on its own.
	TurnID string `json:"turn_id,omitempty"`
	// Active is the turn in progress, saved so a new worker can take over from a
	// killed one. Proc is empty until the CLI has started.
	Active    *ActiveTurn `json:"active,omitempty"`
	WorkerPID int         `json:"worker_pid,omitempty"`
	Created   time.Time   `json:"created_at"`
	Updated   time.Time   `json:"updated_at"`
}

// noteUsed records what a turn ran with and returns a line for the transcript when it
// differs from the turn before. A CLI that reports no model ran the one asked for.
func (s *Session) noteUsed(askedModel, askedEffort string, result engine.Result) string {
	model := result.Model
	if model == "" {
		model = askedModel
	}
	if model == s.ModelUsed && result.Effort == s.EffortUsed {
		return ""
	}
	s.ModelUsed, s.EffortUsed = model, result.Effort
	var parts []string
	if model != "" {
		parts = append(parts, "model: "+model)
	}
	if result.Effort != "" {
		part := "effort: " + result.Effort
		if askedEffort != result.Effort {
			part += " (requested " + askedEffort + ")"
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, ", ")
}

// cancel puts the session in its final cancelled state, with nothing left to run.
func (s *Session) cancel() {
	s.Status, s.Error, s.Queue, s.ImportPrompt, s.Active, s.Phase = StatusCancelled, "", nil, "", nil, ""
	s.ImportImages = nil
}

func droppedNotice(n int) string {
	return fmt.Sprintf("stopped; %d queued message(s) dropped", n)
}

// setNativeID records the ID the CLI reported. A fork never takes its source's ID: that
// would make later turns resume the original instead of branching from it.
func (s *Session) setNativeID(id string) {
	if id != "" && id != s.ForkedFrom {
		s.NativeID = id
	}
}

func createSession(root string, session *Session) error {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	session.ID = hex.EncodeToString(b)
	session.Created = time.Now().UTC()
	session.Updated = session.Created
	if err := os.Mkdir(filepath.Join(root, session.ID), 0700); err != nil {
		return err
	}
	return writeSession(root, *session)
}

func writeSession(root string, session Session) error {
	dir, err := sessionDir(root, session.ID)
	if err != nil {
		return err
	}
	if session.Version == 0 {
		session.Version = sessionVersion
	}
	data, err := json.MarshalIndent(session, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".metadata-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(append(data, '\n')); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, "metadata.json"))
}

func readSession(root, id string) (Session, error) {
	var session Session
	dir, err := sessionDir(root, id)
	if err != nil {
		return session, err
	}
	data, err := os.ReadFile(filepath.Join(dir, "metadata.json"))
	if errors.Is(err, os.ErrNotExist) {
		return session, kindError{err, ErrNotFound}
	}
	if err != nil {
		return session, err
	}
	if err = json.Unmarshal(data, &session); err != nil {
		return session, err
	}
	if session.ID != id {
		return session, errors.New("session metadata ID does not match")
	}
	if session.Version > sessionVersion {
		return session, fmt.Errorf("session metadata version %d is newer than this oneagent supports (%d)", session.Version, sessionVersion)
	}
	if session.Version == 0 {
		session.Version = sessionVersion
	}
	session.Status = store.NormalizeStatus(session.Status)
	return session, nil
}

// update serializes read-modify-write between the CLI and the worker.
func update(root, id string, change func(*Session) error) (Session, error) {
	return writeMetadata(root, id, func(s *Session) (bool, error) {
		if err := change(s); err != nil {
			return false, err
		}
		s.Updated = time.Now().UTC()
		return true, nil
	})
}

// writeMetadata coordinates every metadata mutation, including preferences that
// do not advance the session's conversation activity time.
func writeMetadata(root, id string, change func(*Session) (bool, error)) (Session, error) {
	var session Session
	dir, err := sessionDir(root, id)
	if err != nil {
		return session, err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "metadata.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return session, err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return session, err
	}
	if session, err = readSession(root, id); err != nil {
		return session, err
	}
	changed, err := change(&session)
	if err != nil || !changed {
		return session, err
	}
	return session, writeSession(root, session)
}

type message struct {
	Type          string              `json:"type"` // input, stop, cancel
	DraftSnapshot bool                `json:"draft_snapshot,omitempty"`
	ActionID      string              `json:"action_id,omitempty"`
	ActionReply   *engine.ActionReply `json:"action_reply,omitempty"`
	// Queue says the input must not join the running turn: it asks for another model
	// or effort, or brings something only a later turn can have.
	Queue        bool `json:"queue,omitempty"`
	SeparateTurn bool `json:"separate_turn,omitempty"`
	FromQueue    bool `json:"from_queue,omitempty"`
	Notification bool `json:"notification,omitempty"`
	// TurnID is what the sender calls this input's turn, and what cancel names.
	TurnID string `json:"turn_id,omitempty"`
	// Kind is what the input asks for, the same as a job's kind.
	Kind string `json:"kind,omitempty"`
	TurnSpec
}

type reply struct {
	Mode    string      `json:"mode,omitempty"` // steered, queued, done
	Retry   bool        `json:"retry,omitempty"`
	Error   string      `json:"error,omitempty"`
	Session *Session    `json:"session,omitempty"`
	TurnID  string      `json:"turn_id,omitempty"`
	Turn    *TurnResult `json:"turn,omitempty"`
	// Boundary and Compact answer a held turn's questions.
	Boundary *engine.Boundary       `json:"boundary,omitempty"`
	Compact  *engine.CompactOutcome `json:"compact,omitempty"`
}

func request(root, id string, req message) (reply, error) {
	var resp reply
	conn, err := connect(root, id)
	if err != nil {
		return resp, err
	}
	defer conn.Close()
	return exchange(conn, req)
}

// requestWait bounds how long a control request waits for its answer. An input that is
// queued is answered before a running compaction finishes, and enqueue recognises a
// turn it already has, so this can be short without losing or repeating a turn.
var requestWait = 20 * time.Second

func exchange(conn net.Conn, req message) (reply, error) {
	var resp reply
	_ = conn.SetDeadline(time.Now().Add(requestWait))
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return resp, err
	}
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return resp, err
	}
	if resp.Error != "" {
		return resp, errors.New(resp.Error)
	}
	return resp, nil
}

// readEvents returns complete events after a byte cursor. Only one worker writes the
// log at a time, so a line without its newline is an append still in progress.
func readEvents(path string, after int64, tail int) ([]engine.Event, int64, error) {
	reader, closeLog, err := workerLogReader(path, after)
	if err != nil {
		return nil, 0, err
	}
	defer closeLog()
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, 0, err
	}
	end := bytes.LastIndexByte(data, '\n') + 1
	events := []engine.Event{}
	for _, line := range bytes.Split(data[:end], []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var event engine.Event
		if err = json.Unmarshal(line, &event); err != nil {
			return nil, 0, err
		}
		event.Type = engine.NormalizeType(event.Type)
		events = append(events, event)
	}
	if tail > 0 && len(events) > tail {
		events = events[len(events)-tail:]
	}
	return events, after + int64(end), nil
}
