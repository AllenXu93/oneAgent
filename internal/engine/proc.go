//go:build darwin || linux

package engine

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

const (
	maxLine   = 64 << 20
	tailBytes = 4 << 10
	// termGrace is how long a canceled process group gets between SIGTERM and SIGKILL.
	termGrace = 3 * time.Second
	// drainGrace bounds reading stdout after exit, in case a descendant still holds it.
	drainGrace = 2 * time.Second
)

// proc is a CLI process in its own process group, read line by line from stdout.
type proc struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	done  chan struct{}
	err   error
}

type tailBuffer struct{ data []byte }

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.data = append(t.data, p...)
	if len(t.data) > tailBytes {
		t.data = append(t.data[:0], t.data[len(t.data)-tailBytes:]...)
	}
	return len(p), nil
}

// spawn starts the process. onLine runs on one goroutine and finishes before done closes.
//
// Stdout is an explicit pipe so Wait can return while a background descendant still
// holds it: an agent that left a dev server running must not hang the turn.
func spawn(ctx context.Context, req Request, args []string, onLine func([]byte)) (*proc, error) {
	cmd := exec.Command(req.Bin, args...)
	cmd.Dir = req.CWD
	cmd.Env = req.Env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = drainGrace
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout = w
	tail := &tailBuffer{}
	cmd.Stderr = tail
	if err = cmd.Start(); err != nil {
		_ = r.Close()
		_ = w.Close()
		return nil, err
	}
	_ = w.Close()
	p := &proc{cmd: cmd, stdin: stdin, done: make(chan struct{})}

	var scanErr error
	linesDone := make(chan struct{})
	go func() {
		defer close(linesDone)
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, 0, 1<<20), maxLine)
		for scanner.Scan() {
			onLine(scanner.Bytes())
		}
		if scanErr = scanner.Err(); scanErr != nil {
			// Keep draining, or the CLI blocks forever on a full pipe.
			_, _ = io.Copy(io.Discard, r)
		}
	}()
	go func() {
		err := cmd.Wait()
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		select {
		case <-linesDone:
		case <-time.After(drainGrace):
			_ = r.Close()
			<-linesDone
		}
		_ = r.Close()
		if errors.Is(err, exec.ErrWaitDelay) {
			err = nil
		}
		if err == nil {
			err = scanErr
		}
		if err != nil {
			text := strings.TrimSpace(string(tail.data))
			if text != "" {
				err = fmt.Errorf("%w: %s", err, text)
			}
		}
		p.err = err
		close(p.done)
	}()
	go func() {
		select {
		case <-p.done:
			return
		case <-ctx.Done():
		}
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		select {
		case <-p.done:
		case <-time.After(termGrace):
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
	}()
	return p, nil
}

func (p *proc) kill() { _ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL) }
