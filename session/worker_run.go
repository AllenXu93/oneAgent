//go:build darwin || linux

package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/testwait"
	"github.com/AllenXu93/oneAgent/memory"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/turnreview"
)

// resting says how a session with nothing queued reports the turn that last ran.
// A deadline or a start another process refused (it owns the conversation) is not
// a failure of the session; only an error after the turn began is.
func (w *worker) resting() (status, errText, reason string) {
	switch {
	case w.lastTimeout:
		// The deadline ended the turn; the session itself is still usable.
		return StatusIncomplete, "", store.ReasonTimeout
	case w.lastBusy:
		// Another process held the conversation, so this send never ran.
		return StatusIncomplete, "", store.ReasonBusy
	case errors.Is(w.lastErr, engine.ErrInterrupted):
		return StatusIncomplete, w.lastErr.Error(), store.ReasonInterrupted
	case w.lastErr != nil:
		return StatusFailed, w.lastErr.Error(), ""
	default:
		return StatusCompleted, "", ""
	}
}

// next returns the turn to run: one a dead worker left behind, or the next in the
// queue. With nothing left it writes the resting state. It holds queueSteer and w.mu
// so that input either queues before this check or is told to retry after it.
func (w *worker) next() (active *ActiveTurn, current Session, err error) {
	w.queueSteer.Lock()
	defer w.queueSteer.Unlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err = update(w.root, w.id, func(s *Session) error {
		switch {
		case w.stopping || s.Status == StatusCancelled:
			w.stopping = true
			// Written before the status is saved: a reader that sees the session
			// cancelled and then reads the transcript must find this.
			if dropped := len(s.Queue); dropped > 0 {
				w.event(engine.Event{Type: engine.TypeNotice, Text: droppedNotice(dropped)})
			}
			s.cancel()
		case s.Active != nil:
			if s.Active.ID == "" {
				// A turn saved before turns had IDs.
				s.Active.ID = newTurnID()
			}
			s.TurnID = s.Active.ID
			turn := *s.Active
			active = &turn
		case len(s.Queue) > 0:
			s.Turns++
			job := s.Queue[0]
			turnID := job.TurnID
			if turnID == "" {
				// A job queued before turns had IDs, or by an older manager.
				turnID = newTurnID()
			}
			turn := ActiveTurn{
				N: s.Turns, ID: turnID, Kind: job.Kind, TurnSpec: job.TurnSpec,
				Send: s.ImportPrompt, SendImages: s.ImportImages, Started: time.Now().UTC(),
			}
			s.Queue, s.ImportPrompt, s.ImportImages = s.Queue[1:], "", nil
			s.Active = &turn
			s.TurnID = turn.ID
			copied := turn
			active = &copied
		case w.ran || s.Status == StatusInProgress:
			s.Status, s.Error, s.IncompleteReason = w.resting()
		}
		if active != nil {
			s.Status, s.Error, s.Phase, s.IncompleteReason = StatusInProgress, "", "", ""
			s.WorkerPID = os.Getpid()
		}
		// The turn runs with what the session says now, so a switch between turns applies.
		current = *s
		return nil
	})
	if err != nil {
		return nil, current, err
	}
	if active == nil {
		w.closing = true
	}
	return active, current, nil
}

func (w *worker) runTurn(ctx context.Context, session Session, active ActiveTurn) {
	memoryReview := session.Labels[MemoryReviewLabel] != "" && session.ForkedFrom != ""
	dir := filepath.Join(w.dir, "turns", fmt.Sprint(active.N))
	// The worker process was started with the session's filtered environment, so its
	// own is the base. Settings and the turn add to it; nothing else does.
	env := engine.MergeEnv(os.Environ(), session.Env, active.Env, map[string]string{
		SessionIDEnv: session.ID, StateDirEnv: w.root, "ONEAGENT_TURN_ID": active.ID, "ONEAGENT_PROJECT_DIR": session.CWD,
	})
	additionalDirs := additionalWorkspaceDirs(w.root, session.Workspace, session.CWD)
	runtimeCtx := appendAdditionalDirsContext(active.RuntimeContext, additionalDirs)
	bin := session.Binary
	// Existing sessions remember the absolute path used on their first turn.
	if filepath.Base(bin) == w.engine.Command() {
		if _, err := os.Stat(bin); os.IsNotExist(err) {
			bin = ""
		}
	}
	req := session.SessionSettings.request(engine.Request{
		Bin: bin, CWD: session.CWD,
		Resume: session.NativeID, Prompt: active.Prompt, Images: active.Images, Env: env, Dir: dir, Name: session.Name,
		RuntimeContext: runtimeCtx, ServiceTier: active.ServiceTier,
		AdditionalDirs: additionalDirs,
		// Managed turns always ask for deltas; the worker publishes them to
		// followers and never writes them into the transcript.
		Deltas: true,
	})
	if active.WorkspaceRules != nil {
		req.WorkspaceRules = *active.WorkspaceRules
	}
	// A job queued before jobs had a kind still says so with its prompt.
	compact := active.Kind == JobCompact || active.Prompt == compactJob
	switch {
	case compact:
		req.Prompt = ""
		req.CompactPrompt = active.CompactPrompt
	case active.Send != "":
		req.Prompt = active.Send
		if len(active.SendImages) > 0 {
			req.Images = slices.Concat(active.SendImages, req.Images)
			req.RequireImageContent = true
		}
	}
	// A fork's session has no native ID until its CLI reports the new one, so every
	// turn until then branches from ForkedFrom, at the same message. A failed first turn
	// therefore forks again instead of resuming, and can never write into the original
	// session or lose the point the branch was chosen for.
	if !compact && session.NativeID == "" && session.ForkedFrom != "" {
		req.Resume, req.Fork, req.ForkAt = session.ForkedFrom, true, session.ForkAt
		if session.Labels[BTWParentLabel] == session.ForkedFrom {
			req.Prompt = engine.WrapTaskContext(req.Prompt, asideContext)
		}
	}
	skip := 0
	var err error
	if active.Proc.PID != 0 {
		proc := active.Proc
		req.Adopt = &proc
	}
	if req.Adopt != nil || active.CodexQueue != nil {
		skip, err = lastSeq(w.log.Name(), active.N)
	}
	// A turn with a finalizer keeps its CLI alive after the result. The TTL starts when
	// the result is out; a takeover worker keeps what is left of it and adopts the CLI
	// only if it is still there to be held.
	holdWanted := false
	if active.Finalizer != "" && !compact {
		// A fresh CLI can be held; an adopted one only while it is still running and
		// its TTL has not passed.
		holdWanted = req.Adopt == nil ||
			active.Proc.Alive() && (active.HeldUntil.IsZero() || time.Until(active.HeldUntil) > 0)
	}
	req.Hold = holdWanted
	req.PromptSuggestions = active.PromptSuggestions && !compact && !memoryReview &&
		!req.NoTools && !req.Fork && req.Adopt == nil && active.Finalizer == "" &&
		active.CodexQueue == nil && w.engine.Capabilities().PromptSuggestions
	w.logMu.Lock()
	w.turn, w.turnID, w.seq, w.skip = active.N, active.ID, 0, skip
	w.lastParsedError = ""
	w.logMu.Unlock()
	// A turn gets its own context so cancel can end it without ending the worker.
	turnCtx, cancelTurn := context.WithCancel(ctx)
	defer cancelTurn()
	done := make(chan struct{})
	w.mu.Lock()
	w.activeID, w.turnCancel, w.turnDone, w.cancelled = active.ID, cancelTurn, done, ""
	w.mu.Unlock()
	// The deadline ends the turn even when no host is watching. It is saved with the
	// turn, so a takeover worker honors the same time.
	if !active.Deadline.IsZero() {
		timer := time.AfterFunc(time.Until(active.Deadline), func() {
			w.mu.Lock()
			if w.activeID == active.ID {
				w.timedOut = active.ID
			}
			cancel := w.turnCancel
			w.mu.Unlock()
			if cancel != nil {
				cancel()
			}
		})
		defer timer.Stop()
	}
	if req.Adopt == nil && !compact && !active.WaitingForWriter && active.CodexQueue == nil {
		event := engine.Event{Type: engine.TypeUser, Text: engine.MessageWithImages(active.Prompt, active.Images)}
		if session.Engine == "codex" && canUseCodexQueue(req) {
			event.ClientMessageID = engine.CodexClientMessageID(active.ID)
		}
		w.event(event)
	}
	if err == nil {
		err = os.MkdirAll(dir, 0700)
	}
	var review *turnreview.Capture
	beginReview := func() {
		var reviewErr error
		review, reviewErr = turnreview.Begin(turnCtx, w.root, w.id, active.ID, session.CWD, req.Adopt != nil)
		if reviewErr != nil {
			fmt.Fprintln(w.stderr, "begin turn review:", reviewErr)
		}
	}
	var result engine.Result
	var live *engine.Turn
	if err != nil {
		result.Err = err
	} else {
		// The existing Codex writer can still edit files while resume waits.
		// Capture after resume succeeds and before the new turn starts.
		reviewAfterResume := !compact && session.Engine == "codex" && req.Resume != "" && !req.Fork && req.Adopt == nil
		if !compact && !reviewAfterResume && active.CodexQueue == nil {
			beginReview()
		}
		sink := engine.Sink{
			Event: w.parsedEvent,
			NativeID: func(id string) {
				w.save("save native ID", func(s *Session) { s.setNativeID(id) })
				if reviewAfterResume {
					beginReview()
				}
			},
			Proc: func(proc engine.Proc) {
				w.save("save process", func(s *Session) {
					if s.Active != nil {
						s.Active.Proc = proc
					}
				})
			},
		}
		var memoryContext string
		if !memoryReview && !compact && req.Adopt == nil && active.CodexQueue == nil {
			extra, savedKey, memoryErr := memory.ForSession(turnCtx, w.root, session.CWD, session.Workspace, active.Prompt, req.NoTools, active.N == 1 || req.Fork)
			if memoryErr != nil {
				fmt.Fprintln(w.stderr, "project memory:", memoryErr)
				w.event(engine.Event{Type: engine.TypeNotice, Text: "本轮项目记忆不可用，请检查 worker.log。"})
			} else {
				memoryContext = extra
				if savedKey != "" {
					w.event(engine.Event{Type: engine.TypeNotice, Text: "已保存项目记忆「" + savedKey + "」。"})
				}
			}
		}
		turn, err := w.start(turnCtx, active, compact, req, memoryContext, sink)
		if err != nil {
			result.Err = err
		} else {
			w.mu.Lock()
			w.active, live, w.activeTier = turn, turn, req.ServiceTier
			w.mu.Unlock()
			result = <-turn.Done
		}
	}
	// Finish committing any in-flight steer before publishing this turn's result.
	w.queueSteer.Lock()
	w.mu.Lock()
	cancelled := w.cancelled == active.ID
	timedOut := w.timedOut == active.ID
	w.active, w.activeID, w.activeTier, w.turnCancel = nil, "", "", nil
	w.timedOut = ""
	w.ran = true
	stopping := w.stopping
	// A cancelled turn is not a failure of the session: the next message continues it.
	// Neither is one that reached its deadline, or one another process refused to let
	// start because it owns the conversation.
	busy := errors.Is(result.Err, engine.ErrSessionBusy)
	w.lastErr = result.Err
	w.lastTimeout = timedOut
	w.lastBusy = busy
	if cancelled || timedOut || busy {
		w.lastErr = nil
	}
	w.mu.Unlock()
	w.queueSteer.Unlock()
	// A finalizer keeps the turn pending with its CLI alive. When the CLI could not be
	// kept, the record says expired so the host can still compact it as a new turn.
	status, kind := turnStatus(active, result, cancelled, timedOut, stopping)
	holdFor, holdUntil := time.Duration(0), time.Time{}
	willHold := holdWanted && result.Err == nil && !cancelled && !timedOut && !stopping &&
		live != nil && live.Held != nil
	if willHold {
		// A takeover keeps the deadline the first worker set; a fresh turn starts its
		// TTL now that the result is out.
		holdUntil = active.HeldUntil
		if holdUntil.IsZero() {
			ttl := active.FinalizerTTL
			if ttl == 0 {
				ttl = DefaultFinalizerTTL
			}
			holdUntil = time.Now().Add(ttl)
		}
		holdFor = time.Until(holdUntil)
		willHold = holdFor > 0
	}
	var finalizer *FinalizerRecord
	if active.Finalizer != "" && result.Err == nil && !cancelled && !timedOut && !stopping &&
		(status == StatusCompleted || status == StatusIncomplete) {
		state := FinalizerStateExpired
		if willHold {
			state = FinalizerStateHeld
		}
		finalizer = &FinalizerRecord{Name: active.Finalizer, State: state}
	}
	if active.N == 1 && session.autoArchiveReview() {
		// Archiving is separate from inference. A native sync failure must not
		// launch another review or throw away an already verified result.
		if err := archiveReview(ctx, session, firstOf(result.NativeID, session.NativeID), engine.AgentEnv()); err != nil {
			fmt.Fprintln(w.stderr, "archive review:", err)
			w.event(engine.Event{Type: engine.TypeNotice, Text: "原生复盘分支归档失败，可用 oneagent session archive " + session.ID + " 重试。"})
		}
	}
	// Saved before the session says the turn ended: a host that sees it resting can
	// read the result. Closing done tells a waiting cancel that it is there.
	saved := turnResultOf(active, result, status, kind, finalizer)
	var receipt *CompletionReceipt
	if !compact && (status == StatusCompleted || status == StatusFailed) {
		receipt = &CompletionReceipt{ManagedID: w.id, Engine: session.Engine,
			NativeID: firstOf(result.NativeID, session.NativeID), Title: firstOf(session.Name, session.Title),
			TurnID: saved.ID, Status: saved.Status, FinishedAt: saved.Finished}
	}
	if err := appendWorkerResult(w.root, w.id, saved, receipt); err != nil {
		fmt.Fprintln(w.stderr, "save turn result:", err)
	} else if !memoryReview && !compact && status == StatusCompleted {
		// The worker may exit immediately. Only publish the job here, never run
		// inference or hold the live CLI on behalf of memory maintenance.
		if err := memory.EnqueueSession(w.root, session.CWD, session.Workspace, memory.TurnInput{Session: w.id, ID: saved.ID, Number: saved.N, Prompt: active.Prompt, Answer: saved.Output, Started: saved.Started, Finished: saved.Finished}); err != nil {
			fmt.Fprintln(w.stderr, "queue project memory:", err)
		}
	}
	var hold *heldTurn
	if willHold {
		hold = &heldTurn{turnID: active.ID, cli: live.Held, holdUntil: holdUntil, done: make(chan struct{}), release: make(chan struct{})}
		w.mu.Lock()
		w.held = hold
		w.mu.Unlock()
		w.save("hold this turn", func(s *Session) {
			s.Status = StatusHeld
			if s.Active != nil {
				s.Active.Held = true
				s.Active.HeldUntil = holdUntil
			}
		})
	}
	w.mu.Lock()
	w.turnDone = nil
	w.mu.Unlock()
	close(done)
	// Capture a cancelled turn's endpoint before taking more work, but let the
	// cancellation reply through and abandon this snapshot when the session stops.
	if review != nil {
		if err := review.Finish(ctx); err != nil {
			fmt.Fprintln(w.stderr, "finish turn review:", err)
		}
	}
	if result.Err != nil && !stopping && !cancelled && !timedOut {
		w.logMu.Lock()
		if message := result.Err.Error(); message != w.lastParsedError {
			w.writeLocked(engine.Event{Type: engine.TypeError, Text: message, ErrorKind: engine.ErrorKindOf(result.Err)})
		}
		w.logMu.Unlock()
	}
	if hold != nil {
		w.waitHold(ctx, hold, holdFor)
	}
	var reader *suggestionReader
	if req.PromptSuggestions && live != nil && live.Held != nil {
		if status == StatusCompleted {
			w.mu.Lock()
			reader = w.suggestions[active.ID]
			if reader != nil {
				w.stopSuggestion = reader.cancel
			}
			w.mu.Unlock()
		}
	}
	var used string
	w.save("end this turn", func(s *Session) {
		queuedByCodex := s.Active != nil && s.Active.CodexQueue != nil
		s.Active = nil
		if reader != nil {
			if len(s.Queue) > 0 || queuedByCodex || s.Status == StatusCancelled {
				reader.cancel()
			} else {
				// Publish the normal resting status before waiting for a draft.
				s.Status, s.Error, s.IncompleteReason = StatusCompleted, "", ""
			}
		}
		if result.Err == nil && !compact && !queuedByCodex {
			used = s.noteUsed(session.Model, session.Effort, result)
		}
	})
	if used != "" {
		w.event(engine.Event{Type: engine.TypeNotice, Text: used})
	}
	if reader != nil {
		reader.offer(ctx, live.Held, active.Prompt)
		w.mu.Lock()
		w.stopSuggestion = nil
		w.mu.Unlock()
	}
	if req.PromptSuggestions && live != nil && live.Held != nil {
		live.Held.Close()
	}
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintln(w.stderr, "clean up this turn's files:", err)
	}
}

func canUseCodexQueue(req engine.Request) bool {
	return req.Resume != "" && !req.NoTools && !req.Hold && req.SystemPrompt == "" && req.ServiceTier == ""
}

func (w *worker) start(ctx context.Context, active ActiveTurn, compact bool, req engine.Request, memoryContext string, sink engine.Sink) (*engine.Turn, error) {
	if compact {
		compactor, ok := w.engine.(engine.Compactor)
		if !ok {
			return nil, fmt.Errorf("%s does not support compaction", w.engine.ID())
		}
		return compactor.Compact(ctx, req, sink)
	}
	// Codex native queue serializes RuntimeContext into the user's message.
	// Only a direct launch can take memory instructions and save acknowledgements.
	// Keep the original request for both queue submission and queue recovery.
	direct := req
	// Only the direct CLI can offer a draft. A busy native writer must still
	// be able to take the original request through its queue.
	direct.Hold = req.Hold || req.PromptSuggestions
	if memoryContext != "" {
		if direct.RuntimeContext != "" {
			direct.RuntimeContext += "\n\n"
		}
		direct.RuntimeContext += memoryContext
	}
	if w.engine.ID() != "codex" || req.Adopt != nil {
		return w.engine.Start(ctx, direct, sink)
	}

	saveQueue := func(attempt *engine.CodexQueueAttempt) error {
		_, err := update(w.root, w.id, func(s *Session) error {
			if s.Active == nil || s.Active.ID != active.ID {
				return context.Canceled
			}
			s.Active.Proc = engine.Proc{}
			s.Active.CodexQueue = attempt
			return nil
		})
		return err
	}
	if active.CodexQueue != nil {
		return engine.StartCodexQueue(ctx, req, sink, active.ID, active.CodexQueue, func(attempt engine.CodexQueueAttempt) error {
			return saveQueue(&attempt)
		})
	}
	// An external writer cannot honor a managed system prompt, a tool-less
	// sandbox, or a finalizer that needs control of its CLI.
	tryQueue := canUseCodexQueue(req)

	const retryWindow = time.Minute
	started := active.Started
	if started.IsZero() {
		started = time.Now()
	}
	retryUntil := started.Add(retryWindow)
	// Codex usually lets go within a turn's length, so the first retry is soon;
	// the backoff then keeps a still-busy session from starting a process a second.
	retryDelay := 200 * time.Millisecond
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if active.WaitingForWriter && !time.Now().Before(retryUntil) {
			return nil, fmt.Errorf("等待 Codex 释放写入权超时，消息未发送: %w", engine.ErrSessionBusy)
		}
		turn, err := w.engine.Start(ctx, direct, sink)
		if err == nil && active.WaitingForWriter {
			w.save("clear native writer wait", func(s *Session) {
				if s.Active != nil && s.Active.ID == active.ID {
					s.Active.WaitingForWriter = false
				}
			})
			w.event(engine.Event{Type: engine.TypeNotice, Text: "Codex 已释放写入权，消息已自动发送。"})
		}
		// Codex returns this only for a rejected thread/resume, before turn/start.
		if !errors.Is(err, engine.ErrSessionBusy) || ctx.Err() != nil {
			return turn, err
		}
		if tryQueue {
			tryQueue = false
			if err := saveQueue(nil); err != nil {
				return nil, fmt.Errorf("clear rejected Codex process: %w", err)
			}
			queued, queueErr := engine.StartCodexQueue(ctx, req, sink, active.ID, nil, func(attempt engine.CodexQueueAttempt) error {
				return saveQueue(&attempt)
			})
			if !errors.Is(queueErr, engine.ErrUnsupported) {
				return queued, queueErr
			}
			if err := saveQueue(nil); err != nil {
				return nil, fmt.Errorf("clear unsupported Codex queue attempt: %w", err)
			}
		}
		if !active.WaitingForWriter {
			w.event(engine.Event{
				Type: engine.TypeNotice, Kind: engine.NoticeWriterBusy,
				Text: fmt.Sprintf("Codex 持有此会话的写入权，正在重试（最多 %d 秒）。", int(retryWindow/time.Second)),
			})
		}
		// The rejected app-server has exited. A replacement worker can safely
		// retry with no process to adopt until the next app-server starts.
		_, err = update(w.root, w.id, func(s *Session) error {
			if s.Active == nil || s.Active.ID != active.ID {
				return context.Canceled
			}
			s.Active.Proc = engine.Proc{}
			s.Active.WaitingForWriter = true
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("save turn waiting for Codex: %w", err)
		}
		active.WaitingForWriter = true
		timer := time.NewTimer(min(testwait.Period(retryDelay), time.Until(retryUntil)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		retryDelay = min(2*retryDelay, 5*time.Second)
	}
}
