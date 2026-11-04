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
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	tailBytes = 4 << 10
	// termGrace is how long a process group gets between SIGTERM and SIGKILL.
	termGrace   = 3 * time.Second
	followPoll  = 50 * time.Millisecond
	adoptedPoll = time.Second
	stdoutName  = "stdout.jsonl"
	stderrName  = "stderr.log"
)

// Proc identifies a CLI process across worker restarts. The start time guards
// against the PID having been reused by something else.
type Proc struct {
	PID     int    `json:"pid,omitempty"`
	Started string `json:"started,omitempty"`
}

func procInfo(pid int) (started string, alive bool) {
	cmd := exec.Command("ps", "-o", "stat=", "-o", "lstart=", "-p", fmt.Sprint(pid))
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	fields := strings.Fields(string(out))
	if len(fields) < 2 {
		return "", false
	}
	return strings.Join(fields[1:], " "), !strings.HasPrefix(fields[0], "Z")
}

// Alive reports whether this exact process is still running.
func (p Proc) Alive() bool {
	if p.PID <= 0 {
		return false
	}
	started, alive := procInfo(p.PID)
	return alive && started == p.Started
}

// Kill ends the process group of a process this worker does not own. It does nothing
// when the process is already gone, because the group ID may belong to someone else.
func (p Proc) Kill() {
	if !p.Alive() {
		return
	}
	_ = syscall.Kill(-p.PID, syscall.SIGTERM)
	deadline := time.Now().Add(termGrace)
	for time.Now().Before(deadline) {
		if !p.Alive() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = syscall.Kill(-p.PID, syscall.SIGKILL)
}

// proc is a CLI process in its own process group, writing stdout and stderr to files
// in req.Dir. It holds no pipe to the worker, so it outlives a killed worker, and the
// next worker rebuilds the turn by reading the same file from the start.
type proc struct {
	dir       string
	pid       int
	stdin     *os.File
	exited    chan struct{}
	exitErr   error
	killGroup bool
	done      chan struct{}
	err       error
}

// launch starts the CLI, or attaches to req.Adopt. stdin may be nil. Output is read
// only once the caller calls follow.
func launch(req Request, sink Sink, args []string, stdin *os.File) (*proc, error) {
	p := &proc{dir: req.Dir, exited: make(chan struct{}), done: make(chan struct{}), killGroup: true}
	if req.Adopt != nil {
		p.pid = req.Adopt.PID
		// If it is already gone, its group ID may have been reused since.
		p.killGroup = req.Adopt.Alive()
		go func() {
			defer close(p.exited)
			for req.Adopt.Alive() {
				time.Sleep(adoptedPoll)
			}
		}()
		return p, nil
	}
	stdout, err := os.OpenFile(filepath.Join(req.Dir, stdoutName), os.O_CREATE|os.O_WRONLY|os.O_TRUNC|os.O_APPEND, 0600)
	if err != nil {
		return nil, err
	}
	defer stdout.Close()
	stderr, err := os.OpenFile(filepath.Join(req.Dir, stderrName), os.O_CREATE|os.O_WRONLY|os.O_TRUNC|os.O_APPEND, 0600)
	if err != nil {
		return nil, err
	}
	defer stderr.Close()
	cmd := exec.Command(req.Bin, args...)
	cmd.Dir = req.CWD
	cmd.Env = req.Env
	if stdin != nil {
		cmd.Stdin = stdin
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	p.pid = cmd.Process.Pid
	started, _ := procInfo(p.pid)
	if sink.Proc != nil {
		sink.Proc(Proc{PID: p.pid, Started: started})
	}
	go func() {
		p.exitErr = cmd.Wait()
		close(p.exited)
	}()
	return p, nil
}

// follow feeds stdout lines to onLine on one goroutine, from the start of the file,
// until the process has exited and the file is drained. done closes after that.
// Canceling ctx ends the process group.
func (p *proc) follow(ctx context.Context, onLine func([]byte)) {
	go func() {
		err := tailLines(filepath.Join(p.dir, stdoutName), p.exited, onLine)
		if p.killGroup {
			_ = syscall.Kill(-p.pid, syscall.SIGKILL)
		}
		if p.exitErr != nil {
			err = p.exitErr
			if text := p.stderrTail(); text != "" {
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
		p.terminate()
	}()
}

// terminate sends SIGTERM, then SIGKILL if the process has not exited in time.
func (p *proc) terminate() {
	select {
	case <-p.exited:
		return
	default:
	}
	_ = syscall.Kill(-p.pid, syscall.SIGTERM)
	select {
	case <-p.exited:
	case <-time.After(termGrace):
		p.kill()
	}
}

func (p *proc) kill() { _ = syscall.Kill(-p.pid, syscall.SIGKILL) }

func (p *proc) stderrTail() string {
	f, err := os.Open(filepath.Join(p.dir, stderrName))
	if err != nil {
		return ""
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.Size() > tailBytes {
		_, _ = f.Seek(-tailBytes, io.SeekEnd)
	}
	data, _ := io.ReadAll(f)
	return strings.TrimSpace(string(data))
}

// tailLines reads a growing file line by line. A line without its newline is still
// being written, unless the writer has exited.
func tailLines(path string, exited <-chan struct{}, onLine func([]byte)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	reader := bufio.NewReader(f)
	var partial []byte
	finishing := false
	for {
		chunk, err := reader.ReadBytes('\n')
		partial = append(partial, chunk...)
		if err == nil {
			onLine(partial)
			partial = partial[:0]
			continue
		}
		if !errors.Is(err, io.EOF) {
			return err
		}
		if finishing {
			if len(partial) > 0 {
				onLine(partial)
			}
			return nil
		}
		select {
		case <-exited:
			// One more read: the last output may have landed before the exit.
			finishing = true
		case <-time.After(followPoll):
		}
	}
}
