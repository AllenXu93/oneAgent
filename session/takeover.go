//go:build darwin || linux

package session

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// spawnWorker starts a detached worker for the session. The worker is this program
// run again with WorkerArg, which ServeWorkerIfRequested handles in the host's main.
func (m *Manager) spawnWorker(id string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dir, err := sessionDir(m.root, id)
	if err != nil {
		return err
	}
	diagnostics, err := os.OpenFile(filepath.Join(dir, "worker.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer diagnostics.Close()
	args := []string{WorkerArg, "--state-dir", m.root, id}
	cmd := exec.Command(exe, args...)
	// A worker must not inherit the host's credentials. The session records which
	// variable names it may inherit, so every process that starts its worker agrees.
	session, err := readSession(m.root, id)
	if err != nil {
		return err
	}
	cmd.Env = m.workerEnv(session)
	cmd.Stdout = diagnostics
	cmd.Stderr = diagnostics
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err = cmd.Start(); err != nil {
		return err
	}
	// Setsid detaches the worker from the host's terminal, not from its process
	// table: without a wait, every worker that exits stays a zombie in the host
	// for as long as the host runs. A duplicate worker exits at once, so this is
	// the common path, not an error.
	go func() { _ = cmd.Wait() }()
	return nil
}

// workerLive reports whether a worker holds this session's lock. The kernel drops a
// flock when its holder dies, so this cannot be fooled by a stale PID or socket.
func workerLive(dir string) bool {
	f, err := os.OpenFile(filepath.Join(dir, "worker.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return false
	}
	defer f.Close()
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.Is(err, syscall.EWOULDBLOCK)
	}
	return false
}

// inspect returns the session. If its worker died with work left, it starts a new one
// to take over, so any command that looks at a session also recovers it. Duplicates
// are harmless: only one worker can hold the lock.
func (m *Manager) inspect(id string) (Session, error) {
	root := m.root
	session, err := readSession(root, id)
	if err != nil {
		return session, err
	}
	// A held session whose worker died is recovered too: the new worker adopts the
	// turn and keeps holding the CLI for the host's finalizer, or records it expired.
	// A resting session can still hold a queued message, which is work left undone.
	active := session.Status == StatusInProgress || session.Status == StatusHeld
	if !active && len(session.Queue) == 0 {
		return session, nil
	}
	dir, err := sessionDir(root, id)
	if err != nil {
		return session, err
	}
	if workerLive(dir) {
		return session, nil
	}
	// A worker finishing normally writes its final state before releasing the lock.
	if session, err = readSession(root, id); err != nil {
		return session, err
	}
	active = session.Status == StatusInProgress || session.Status == StatusHeld
	if !active {
		// A queue left behind by a finished turn is stranded work: run it. A failed
		// session is not restarted here, so a broken engine cannot spawn in a loop.
		if (session.Status == StatusCompleted || session.Status == StatusIncomplete) &&
			len(session.Queue) > 0 && m.spawnWorker(id) == nil {
			session.Status = StatusInProgress
		}
		return session, nil
	}
	// A worker that took a turn clears Phase; one that died before that leaves it set.
	lost := session.Phase != PhaseStarting || time.Since(session.Updated) > startingGrace
	if lost && (session.Active != nil || len(session.Queue) > 0) && m.spawnWorker(id) == nil {
		session.Status = StatusInProgress
		session.Phase = ""
		return session, nil
	}
	if lost {
		session.Status = StatusFailed
		session.Error = "the worker exited unexpectedly; see worker.log; send can retry"
	}
	return session, nil
}
