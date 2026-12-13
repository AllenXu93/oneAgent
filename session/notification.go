//go:build darwin || linux

package session

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

// SendNotification joins a running turn when possible. The stable ID identifies
// both a steer attempt and the fallback turn across daemon restarts.
func (m *Manager) SendNotification(ctx context.Context, id, key, text string) (SendResult, error) {
	if err := ctx.Err(); err != nil {
		return SendResult{}, err
	}
	turn := TurnSpec{Prompt: text}
	if err := validateTurn(turn); err != nil {
		return SendResult{}, err
	}
	sum := sha256.Sum256([]byte(key))
	// An older worker ignores Notification and uses its original queue path.
	return m.enqueueInput(id, message{
		TurnID: fmt.Sprintf("turn_%x", sum[:12]), Kind: JobMessage, TurnSpec: turn, Queue: true, Notification: true,
	})
}

type notificationSteer struct {
	TurnID    string `json:"turn_id"`
	Confirmed bool   `json:"confirmed,omitempty"`
}

var errNotificationUnconfirmed = errors.New("监听通知的插入结果待确认")

// steerNotification is called with queueSteer held. A nil reply hands the
// input to the ordinary queue path under the same lock.
func (w *worker) steerNotification(req message) *reply {
	w.mu.Lock()
	turn, activeID := w.active, w.activeID
	closing, stopping := w.closing, w.stopping
	w.mu.Unlock()
	if closing {
		return &reply{Retry: true}
	}
	if stopping {
		return &reply{Error: "session is stopping"}
	}

	var existing *reply
	var attempt notificationSteer
	_, err := writeMetadata(w.root, w.id, func(s *Session) (bool, error) {
		if s.Status == StatusCancelled {
			return false, fail(ErrStopped, "session is cancelled")
		}
		if receipt, ok := s.NotificationSteers[req.TurnID]; ok {
			if !receipt.Confirmed {
				return false, errNotificationUnconfirmed
			}
			existing = &reply{Mode: "steered", TurnID: receipt.TurnID}
			return false, nil
		}
		if w.savedTurn(req.TurnID) != nil {
			existing = &reply{Mode: "done", TurnID: req.TurnID}
			return false, nil
		}
		if s.Active != nil && s.Active.ID == req.TurnID || hasQueuedTurn(s.Queue, req.TurnID) {
			existing = &reply{Mode: "queued", TurnID: req.TurnID}
			return false, nil
		}
		if turn == nil || turn.Steer == nil || s.Active == nil || s.Active.ID != activeID {
			return false, nil
		}
		attempt.TurnID = activeID
		if s.NotificationSteers == nil {
			s.NotificationSteers = make(map[string]notificationSteer)
		}
		s.NotificationSteers[req.TurnID] = attempt
		return true, nil
	})
	if err != nil {
		return &reply{Error: err.Error()}
	}
	if attempt.TurnID == "" {
		return existing
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	clientID := ""
	if turn.SteerWithID != nil {
		clientID = engine.CodexClientMessageID(req.TurnID)
		err = turn.SteerWithID(ctx, req.Prompt, clientID)
	} else {
		err = turn.Steer(ctx, req.Prompt)
	}
	rejected := errors.Is(err, engine.ErrSteerRejected)
	if err != nil && !rejected {
		return &reply{Error: fmt.Errorf("%w: %w", errNotificationUnconfirmed, err).Error()}
	}
	if _, err = writeMetadata(w.root, w.id, func(s *Session) (bool, error) {
		if rejected {
			delete(s.NotificationSteers, req.TurnID)
		} else {
			attempt.Confirmed = true
			s.NotificationSteers[req.TurnID] = attempt
			s.Updated = time.Now().UTC()
		}
		return true, nil
	}); err != nil {
		return &reply{Error: err.Error()}
	}
	if rejected {
		return nil
	}
	w.event(engine.Event{Type: engine.TypeUser, Text: req.Prompt, ClientMessageID: clientID})
	return &reply{Mode: "steered", TurnID: activeID}
}

const (
	SessionIDEnv = "ONEAGENT_SESSION_ID"
	StateDirEnv  = "ONEAGENT_STATE_DIR"
)
