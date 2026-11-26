//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/AllenXu93/oneAgent/session"
)

type SessionListen struct {
	Target   string `json:"target"`
	Listener string `json:"listener"`
}

// SessionWatch tracks the last queued turn at registration, or the current
// turn if none is queued. Later unrelated turns do not delay its notification.
type SessionWatch struct {
	SessionListen
	TurnID string `json:"turn_id,omitempty"`
}

func (d *daemon) readSessionWatches() ([]SessionWatch, error) {
	data, err := os.ReadFile(filepath.Join(d.root, "session-watches.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var watches []SessionWatch
	err = json.Unmarshal(data, &watches)
	return watches, err
}

func (d *daemon) saveSessionWatches(watches []SessionWatch) error {
	data, err := json.Marshal(watches)
	if err != nil {
		return err
	}
	path := filepath.Join(d.root, "session-watches.json")
	if err = os.WriteFile(path+".tmp", data, 0600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func (d *daemon) listenSession(ctx context.Context, p SessionListen) (SessionWatch, error) {
	if p.Target == p.Listener {
		return SessionWatch{}, errors.New("a session cannot listen to itself")
	}
	listener, err := d.sessions.Get(ctx, p.Listener)
	if err != nil {
		return SessionWatch{}, fmt.Errorf("listener: %w", err)
	}
	if listener.Status == session.StatusCancelled {
		return SessionWatch{}, errors.New("the listener session is cancelled")
	}
	target, err := d.sessions.Get(ctx, p.Target)
	if err != nil {
		return SessionWatch{}, fmt.Errorf("target: %w", err)
	}
	watch := SessionWatch{SessionListen: p, TurnID: target.TurnID}
	if target.Active != nil {
		watch.TurnID = target.Active.ID
	}
	if n := len(target.Queue); n > 0 {
		watch.TurnID = target.Queue[n-1].TurnID
	}
	d.watchMu.Lock()
	defer d.watchMu.Unlock()
	watches, err := d.readSessionWatches()
	if err != nil {
		return watch, err
	}
	for _, existing := range watches {
		if existing == watch {
			return watch, nil
		}
	}
	if err = d.saveSessionWatches(append(watches, watch)); err != nil {
		return watch, err
	}
	// syncSessionWatches is bus-driven now; without this notice the new watch
	// would wait for the one-minute fallback.
	d.bus.PublishConversation(watch.Target)
	return watch, nil
}

func watchFinished(status string) bool {
	switch status {
	case session.StatusCompleted, session.StatusFailed, session.StatusIncomplete, session.StatusCancelled:
		return true
	}
	return false
}

func (d *daemon) syncSessionWatches(ctx context.Context) error {
	d.watchMu.Lock()
	defer d.watchMu.Unlock()
	watches, err := d.readSessionWatches()
	if err != nil {
		return err
	}
	pending := make([]SessionWatch, 0, len(watches))
	var failures []error
	for _, watch := range watches {
		status, failure := "", ""
		target, err := d.sessions.Get(ctx, watch.Target)
		if err == nil {
			status, failure = target.Status, target.Error
			if watch.TurnID != "" {
				result, turnErr := d.sessions.Turn(ctx, watch.Target, watch.TurnID)
				if turnErr == nil {
					// A failed worker can leave a turn marked queued/running.
					// Its session's terminal state still completes the watch.
					if watchFinished(result.Status) || !watchFinished(status) {
						status, failure = result.Status, result.Error
					}
				} else if !errors.Is(turnErr, session.ErrNotFound) ||
					!(target.Status == session.StatusCancelled || target.TurnID == watch.TurnID && watchFinished(status)) {
					// A pruned result must not borrow a later turn's outcome.
					err = turnErr
				}
			}
		}
		if err == nil && watchFinished(status) {
			text := fmt.Sprintf("[oneAgent session notification]\nsession: %s\nturn: %s\nstatus: %s", watch.Target, watch.TurnID, status)
			if failure != "" {
				text += "\nerror: " + failure
			}
			key := "session-watch/" + watch.Target + "/" + watch.Listener + "/" + watch.TurnID
			_, err = d.sessions.SendNotification(ctx, watch.Listener, key, text)
			if err == nil {
				continue
			}
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("%s -> %s: %w", watch.Target, watch.Listener, err))
		}
		pending = append(pending, watch)
	}
	if len(pending) != len(watches) {
		failures = append(failures, d.saveSessionWatches(pending))
	}
	return errors.Join(failures...)
}
