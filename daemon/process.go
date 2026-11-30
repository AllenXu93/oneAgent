//go:build darwin || linux

package daemon

// Stopping a daemon from outside. The socket is the only handle: a daemon that
// another process spawned is not this process's child.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/AllenXu93/oneAgent/session"
)

// Stop asks the daemon serving stateDir to exit and waits until it releases the
// state directory. A machine with no daemon is not an error. Workers are not
// stopped: they are detached, so work in progress continues and the next daemon
// adopts it.
func Stop(ctx context.Context, stateDir string) error {
	root, err := session.StateRoot(stateDir)
	if err != nil {
		return err
	}
	held, err := stateLockHeld(root)
	if err != nil || !held {
		return err
	}
	m, err := session.NewManager(session.Options{StateDir: stateDir})
	if err != nil {
		return err
	}
	path, err := m.DaemonSocket()
	if err != nil {
		return err
	}
	dialer := &net.Dialer{Timeout: time.Second}
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", path)
		},
	}}
	defer client.CloseIdleConnections()

	// A socket that is briefly gone may belong to a restarting daemon. The lock
	// is the fact that decides whether anything is still running, so a failed
	// request only explains a timeout.
	var requestErr error
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://oneagent/shutdown", nil)
	if err != nil {
		return err
	}
	if resp, err := client.Do(req); err != nil {
		requestErr = err
	} else {
		resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			requestErr = fmt.Errorf("daemon refused to stop: %s", resp.Status)
		}
	}

	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		if held, err = stateLockHeld(root); err != nil {
			return err
		}
		if !held {
			return nil
		}
		select {
		case <-ctx.Done():
			if requestErr != nil {
				return fmt.Errorf("daemon is still running (%v): %w", requestErr, ctx.Err())
			}
			return fmt.Errorf("daemon is still running: %w", ctx.Err())
		case <-tick.C:
		}
	}
}

// stateLockHeld reports whether a daemon or a one-shot sync holds root.
func stateLockHeld(root string) (bool, error) {
	lock, err := lockState(root)
	if err == nil {
		_ = lock.Close()
		return false, nil
	}
	if errors.Is(err, errStateLocked) {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}
