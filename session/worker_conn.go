//go:build darwin || linux

package session

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

func (w *worker) handle(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	var req message
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		return
	}
	var resp reply
	switch req.Type {
	case "input":
		resp = w.input(req)
	case "cancel":
		resp = w.cancelTurn(req.TurnID)
	case "reply_action":
		resp = w.replyAction(req)
	case "boundary":
		resp = w.boundaryTurn(req.TurnID)
	case "compact":
		resp = w.compactTurn(req.TurnID)
	case "release":
		resp = w.releaseTurn(req.TurnID)
	case "suggestion":
		w.followSuggestion(conn, req.TurnID)
		return
	case "follow":
		// The connection stays open: the reply, then one event per line until the
		// worker or the host closes it.
		w.follow(conn, req)
		return
	case "stop":
		w.stop()
		select {
		case <-w.done:
		case <-time.After(stopWait):
			resp.Error = "stop has not finished; run show later"
		}
		if session, err := readSession(w.root, w.id); err == nil {
			resp.Session = &session
		}
	default:
		resp.Error = "unsupported control message"
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_ = json.NewEncoder(conn).Encode(resp)
}

// follow streams this worker's live delta events to one host. The subscription starts
// with the reply, so a host that missed the reply still gets every event after it. A
// turn ID narrows it to that turn; an empty one follows every turn until the worker
// exits.
func (w *worker) follow(conn net.Conn, req message) {
	sub := &deltaSub{turnID: req.TurnID, ch: make(chan engine.Event, 256)}
	w.subMu.Lock()
	if w.subs == nil {
		w.subs = map[*deltaSub]struct{}{}
	}
	w.subs[sub] = struct{}{}
	if req.DraftSnapshot {
		for _, event := range w.drafts {
			if req.TurnID == "" || event.TurnID == req.TurnID {
				sub.ch <- event
			}
		}
	}
	w.subMu.Unlock()
	defer func() {
		w.subMu.Lock()
		delete(w.subs, sub)
		w.subMu.Unlock()
	}()
	_ = conn.SetDeadline(time.Time{})
	encode := json.NewEncoder(conn)
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if err := encode.Encode(reply{Mode: "follow"}); err != nil {
		return
	}
	disconnected := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, conn)
		close(disconnected)
	}()
	for {
		select {
		case <-w.done:
			return
		case <-disconnected:
			return
		case event := <-sub.ch:
			_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := encode.Encode(event); err != nil {
				return
			}
		}
	}
}

func (w *worker) input(req message) reply {
	// Serialize the attempt and its fallback with next(), including direct sends.
	w.queueSteer.Lock()
	defer w.queueSteer.Unlock()
	turnID := req.TurnID
	if req.FromQueue {
		s, err := readSession(w.root, w.id)
		if err != nil {
			return reply{Error: err.Error()}
		}
		var job *Job
		for i := range s.Queue {
			if s.Queue[i].TurnID == turnID {
				job = &s.Queue[i]
				break
			}
		}
		if job == nil {
			return reply{Error: "this message is no longer queued"}
		}
		if s.Active.externalWriter() {
			return reply{Mode: "queued", TurnID: turnID}
		}
		if !job.steerable(s.Active, w.engine.Capabilities().SteerImages) {
			if s.Active != nil && job.ServiceTier != s.Active.serviceTier() {
				return reply{Error: codexSpeedSteerError}
			}
			return reply{Error: "this message needs a turn of its own"}
		}
		req.Kind, req.TurnSpec = job.Kind, job.TurnSpec
	}
	if turnID == "" {
		turnID = newTurnID()
	}
	if req.Notification && !req.FromQueue {
		req.TurnID, req.Queue = turnID, true
		if resp := w.steerNotification(req); resp != nil {
			return *resp
		}
	}
	w.mu.Lock()
	if w.closing {
		w.mu.Unlock()
		return reply{Retry: true}
	}
	turn, activeID, activeTier := w.active, w.activeID, w.activeTier
	w.mu.Unlock()
	// A steered message joins the process already running, so anything that belongs to
	// its turn alone cannot take effect; such a message waits for a turn of its own.
	// A message cannot join the turn it already is: that is a steer of a queued
	// message that has since started, and joining it would run the prompt twice.
	if turn != nil && turn.Steer != nil && !req.Queue && req.Kind != JobCompact &&
		!req.SeparateTurn && req.TurnSpec.steerableWith(activeTier, turn.SteerImages != nil) && turnID != activeID {
		if w.trySteer(turn, req.TurnSpec) {
			// The message now belongs to the running turn; its own queue entry,
			// if it was queued, must not run a second time.
			_, _ = update(w.root, w.id, func(s *Session) error {
				for i, job := range s.Queue {
					if job.TurnID == turnID {
						s.Queue = append(s.Queue[:i], s.Queue[i+1:]...)
						break
					}
				}
				return nil
			})
			return reply{Mode: "steered", TurnID: activeID}
		}
	}
	// Steering failed or is unsupported: this becomes the next turn. A turn ID that
	// already has its result is a retry of a message whose answer was lost; queueing it
	// again would run it twice.
	if w.savedTurn(turnID) != nil {
		return reply{Mode: "done", TurnID: turnID}
	}
	w.mu.Lock()
	if w.closing {
		w.mu.Unlock()
		return reply{Retry: true}
	}
	if w.stopSuggestion != nil {
		w.stopSuggestion()
	}
	hold := w.held
	w.mu.Unlock()
	if req.FromQueue {
		return reply{Mode: "queued", TurnID: turnID}
	}
	queued := false
	if _, err := update(w.root, w.id, func(s *Session) error {
		// A turn ID the session already runs or holds is the same message again, not a
		// second turn: the sender may have missed the earlier answer.
		if s.Active != nil && s.Active.ID == turnID || hasQueuedTurn(s.Queue, turnID) {
			queued = true
			return nil
		}
		s.Queue = append(s.Queue, Job{
			TurnID: turnID, Kind: req.Kind, SeparateTurn: req.SeparateTurn, TurnSpec: req.TurnSpec,
		})
		return nil
	}); err != nil {
		return reply{Error: err.Error()}
	}
	if queued {
		return reply{Mode: "queued", TurnID: turnID}
	}
	// A message for a held turn takes the session on: the CLI is let go, and this
	// message runs next. A compaction in progress finishes first, which can take
	// minutes, so the sender is answered now: the message is queued either way, and
	// Manager.enqueue recognises a turn ID it already has if the reply is lost.
	if hold != nil {
		go w.dropHold(hold)
	}
	return reply{Mode: "queued", TurnID: turnID}
}

// trySteer runs under queueSteer. A fast CLI can reply before it acknowledges
// the input. Stage its events without blocking the reader that handles the ack.
func (w *worker) trySteer(turn *engine.Turn, spec TurnSpec) bool {
	w.logMu.Lock()
	w.pendingSteer = []engine.Event{{Type: engine.TypeUser, Kind: engine.UserSteer,
		Text: engine.MessageWithImages(spec.Prompt, spec.Images)}}
	w.logMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var err error
	if len(spec.Images) > 0 {
		err = turn.SteerImages(ctx, spec.Prompt, spec.Images)
	} else {
		err = turn.Steer(ctx, spec.Prompt)
	}

	w.logMu.Lock()
	events := w.pendingSteer
	w.pendingSteer = nil
	if err != nil {
		events = events[1:]
	}
	for _, event := range events {
		w.writeLocked(event)
	}
	w.logMu.Unlock()
	return err == nil
}
