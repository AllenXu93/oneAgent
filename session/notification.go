//go:build darwin || linux

package session

import (
	"context"
	"crypto/sha256"
	"fmt"
)

// SendNotification queues a message with a stable turn ID. Retrying a delivery
// after a daemon restart cannot run the same notification twice.
func (m *Manager) SendNotification(ctx context.Context, id, key, text string) (SendResult, error) {
	turn := TurnSpec{Prompt: text}
	if err := validateTurn(turn); err != nil {
		return SendResult{}, err
	}
	sum := sha256.Sum256([]byte(key))
	return m.enqueue(id, Job{TurnID: fmt.Sprintf("turn_%x", sum[:12]), Kind: JobMessage, TurnSpec: turn}, true)
}

const (
	SessionIDEnv = "ONEAGENT_SESSION_ID"
	StateDirEnv  = "ONEAGENT_STATE_DIR"
)
