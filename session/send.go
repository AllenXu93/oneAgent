//go:build darwin || linux

package session

import (
	"context"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/workspace"
	"github.com/AllenXu93/oneAgent/store"
	"golang.org/x/sys/unix"
)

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

// Set changes what the next turn and every one after it asks for. It sends no message.
// Another engine cannot take over a native session, so there is no way to change that.
// A name is display metadata, so it may change even after the session stopped.
func (m *Manager) Set(ctx context.Context, p SetParams) (Session, error) {
	if p.Name == "" && p.Model == "" && p.Effort == "" && p.Approval == "" && p.Labels == nil {
		return Session{}, fail(ErrInvalid, "need --name, --model, --effort, --approval or --label")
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
	changed, err := m.applySwitch(p.ID, name, p.Model, p.Effort, p.Approval)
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

// Rename updates display metadata without advancing the conversation's activity.
func (m *Manager) Rename(id, name string) (Session, error) {
	return writeMetadata(m.root, id, func(s *Session) (bool, error) {
		name = engine.Title(name)
		if s.Name == name {
			return false, nil
		}
		s.Name = name
		return true, nil
	})
}

func (m *Manager) applySwitch(id, name, model, effort, approval string) (Session, error) {
	current, err := readSession(m.root, id)
	if err != nil {
		return Session{}, err
	}
	if err = checkSwitchFor(current, model, effort); err != nil {
		return Session{}, err
	}
	return update(m.root, id, func(s *Session) error {
		if s.Status == StatusCancelled && (model != "" || effort != "" || approval != "") {
			return fail(ErrStopped, "session is cancelled; start a new one with new --resume to continue this conversation")
		}
		if approval != "" {
			if s.Active != nil || len(s.Queue) != 0 || s.Status == StatusInProgress || s.Status == StatusHeld {
				return engine.ErrSessionBusy
			}
			if err := s.SessionSettings.SetApproval(s.Engine, approval); err != nil {
				return err
			}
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
		Resume: session.NativeID, Images: p.Turn.Images, Hold: p.Turn.Finalizer != "", ServiceTier: p.Turn.ServiceTier,
	})
	if err = engine.Check(driver, req); err != nil {
		return SendResult{}, kindError{err, ErrInvalid}
	}
	if switching {
		if _, err = m.applySwitch(p.ID, "", valueOf(p.Change.Model), valueOf(p.Change.Effort), ""); err != nil {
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
	queueOnly := p.QueueOnly || switching
	return m.enqueue(p.ID, Job{
		TurnID: newTurnID(), Kind: JobMessage, SeparateTurn: switching, TurnSpec: withFinalizerTTL(p.Turn),
	}, queueOnly)
}

// Queued reads the waiting messages in execution order without waking a worker.
func (m *Manager) Queued(id string) ([]store.QueuedMessage, error) {
	snap, err := m.QueueSnapshot(id)
	return snap.Items, err
}

// QueueSnapshot reads the turn target and pending messages under the same revision.
func (m *Manager) QueueSnapshot(id string) (out store.QueueSnapshot, err error) {
	s, err := readSession(m.root, id)
	if err != nil {
		return out, err
	}
	out.Approval = s.ApprovalMode()
	if s.Active != nil && !s.Active.externalWriter() {
		out.ActiveTurn = s.Active.ID
	}
	driver, err := engine.Lookup(s.Engine)
	if err != nil {
		return out, err
	}
	caps := driver.Capabilities()
	canSteer := caps.Steer == engine.SteerNative && s.Active != nil && !s.Active.externalWriter() &&
		s.Active.Kind != JobCompact && !s.Active.Held
	items := make([]store.QueuedMessage, 0, len(s.Queue))
	for _, job := range s.Queue {
		if job.Kind == JobCompact {
			continue
		}
		items = append(items, store.QueuedMessage{
			TurnID: job.TurnID, Text: job.Prompt, Steerable: canSteer && job.steerable(s.Active, caps.SteerImages),
			ExternalWriter: s.Active.externalWriter(), HasImages: len(job.Images) > 0,
			SeparateTurn: job.SeparateTurn || !job.TurnSpec.steerableWith(s.Active.serviceTier(), caps.SteerImages),
		})
	}
	out.Items = items
	return out, nil
}

const codexSpeedSteerError = "switching Codex speed needs a turn of its own"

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
	if session.Active.externalWriter() {
		return SendResult{ID: id, Mode: "queued", TurnID: turnID}, nil
	}
	if !queued.steerable(session.Active, engine.CapabilitiesOf(session.Engine).SteerImages) {
		if session.Active != nil && queued.ServiceTier != session.Active.serviceTier() {
			return SendResult{}, fail(ErrInvalid, codexSpeedSteerError)
		}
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

func (m *Manager) enqueue(id string, job Job, queueOnly bool) (SendResult, error) {
	return m.enqueueInput(id, message{
		TurnID: job.TurnID, Kind: job.Kind, Queue: queueOnly, SeparateTurn: job.SeparateTurn, TurnSpec: job.TurnSpec,
	})
}

// enqueueInput sends input to a running worker. With no worker, it queues the input
// and starts one. The caller assigns TurnID so Send can return it before the turn starts.
func (m *Manager) enqueueInput(id string, input message) (SendResult, error) {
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
		session, err = readSession(m.root, id)
		if err != nil {
			return SendResult{}, err
		}
	}
	if session.Archived {
		return SendResult{}, fail(ErrInvalid, "请先恢复已归档的会话")
	}
	mode := ""
	turnID := input.TurnID
	input.Type = "input"
	if resp, err := request(m.root, id, input); err == nil {
		mode = resp.Mode
		if mode == "steered" && resp.TurnID != "" {
			// The message joined a turn that already had an ID.
			turnID = resp.TurnID
		}
	} else if input.Notification && resp.Error != "" {
		return SendResult{}, err
	}
	if mode == "" {
		// The worker may have queued the message and died, or sent it on without us
		// hearing the answer. Its turn ID says whether this message is already somewhere:
		// appending it again would run it twice.
		if hasTurnResult(m.root, id, turnID) {
			return SendResult{ID: id, Mode: "done", TurnID: turnID}, nil
		}
		queued := false
		// No worker is running, or the one we reached is exiting. A new worker
		// waits for the old one's lock, then drains the queue.
		if _, err = writeMetadata(m.root, id, func(s *Session) (bool, error) {
			if s.Status == StatusCancelled {
				return false, fail(ErrStopped, "session is cancelled")
			}
			if input.Notification {
				if steer, ok := s.NotificationSteers[turnID]; ok {
					if !steer.Confirmed {
						return false, errNotificationUnconfirmed
					}
					mode, turnID = "steered", steer.TurnID
					return false, nil
				}
				// The worker may have finished while acquiring the metadata lock.
				if hasTurnResult(m.root, id, turnID) {
					mode = "done"
					return false, nil
				}
			}
			if s.Active != nil && s.Active.ID == turnID || hasQueuedTurn(s.Queue, turnID) {
				queued = true
				return false, nil
			}
			s.Queue = append(s.Queue, Job{
				TurnID: turnID, Kind: input.Kind, SeparateTurn: input.SeparateTurn, TurnSpec: input.TurnSpec,
			})
			s.Status = StatusInProgress
			s.Phase = PhaseStarting
			s.Error = ""
			s.Updated = time.Now().UTC()
			return true, nil
		}); err != nil {
			return SendResult{}, err
		}
		if mode != "" {
			return SendResult{ID: id, Mode: mode, TurnID: turnID}, nil
		}
		if err = m.spawnWorker(id); err != nil {
			return SendResult{}, err
		}
		mode = "started"
		if queued {
			mode = "queued"
		}
	}
	return SendResult{ID: id, Mode: mode, TurnID: turnID}, nil
}
