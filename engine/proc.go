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
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/internal/testwait"
)

const (
	tailBytes   = 4 << 10 // the most of a CLI's stderr an error carries
	stderrLines = 20      // ... and at most this many lines of it
	// termGrace is how long a process group gets between SIGTERM and SIGKILL.
	termGrace   = 3 * time.Second
	followPoll  = 50 * time.Millisecond
	adoptedPoll = time.Second
	// pipeGrace bounds an attached CLI's output after it exits, in case something it
	// left running still holds the pipe.
	pipeGrace  = 5 * time.Second
	stdoutName = "stdout.jsonl"
	stderrName = "stderr.log"
)

// Proc identifies a CLI process across worker restarts. The start time guards
// against the PID having been reused by something else.
type Proc struct {
	PID     int    `json:"pid,omitempty"`
	Started string `json:"started,omitempty"`
}

// Alive reports whether this exact process is still running.
func (p Proc) Alive() bool {
	if p.PID <= 0 {
		return false
	}
	started, alive := procInfo(p.PID)
	return alive && started == p.Started
}

// proc is a CLI process in its own process group.
//
// With a Dir it writes stdout and stderr to files there and holds no pipe to the worker,
// so it outlives a killed worker, and the next worker rebuilds the turn by reading the
// same file from the start. Without one it is attached: output comes over plain pipes,
// and it cannot be taken over.
type proc struct {
	dir       string
	pid       int
	stdout    io.Reader   // attached mode only
	stderr    *tailBuffer // attached mode only
	exited    chan struct{}
	exitErr   error
	killGroup bool
	done      chan struct{}
	err       error
}

// launch starts the CLI, or attaches to req.Adopt. stdin may be nil. Output is read
// only once the caller calls follow.
func launch(req Request, sink Sink, args []string, stdin io.Reader) (*proc, error) {
	p := &proc{dir: req.Dir, exited: make(chan struct{}), done: make(chan struct{}), killGroup: true}
	if req.Adopt != nil {
		p.pid = req.Adopt.PID
		// If it is already gone, its group ID may have been reused since.
		p.killGroup = req.Adopt.Alive()
		go func() {
			defer close(p.exited)
			for req.Adopt.Alive() {
				time.Sleep(testwait.Period(adoptedPoll))
			}
		}()
		return p, nil
	}
	cmd := exec.Command(req.Bin, slices.Concat(args, req.ExtraArgs)...)
	cmd.Dir = req.CWD
	cmd.Env = req.Env
	cmd.Stdin = stdin
	setProcessGroup(cmd)
	closeOutput := func() {}
	if req.Dir == "" {
		reader, writer := io.Pipe()
		p.stdout, p.stderr = reader, &tailBuffer{}
		cmd.Stdout, cmd.Stderr, cmd.WaitDelay = writer, p.stderr, pipeGrace
		closeOutput = func() { _ = writer.Close() }
	} else {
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
		cmd.Stdout, cmd.Stderr = stdout, stderr
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p.pid = cmd.Process.Pid
	if req.Dir != "" {
		started, _ := procInfo(p.pid)
		sink.Proc(Proc{PID: p.pid, Started: started})
	}
	go func() {
		err := cmd.Wait()
		if !errors.Is(err, exec.ErrWaitDelay) { // the CLI itself exited cleanly
			p.exitErr = err
		}
		close(p.exited)
		closeOutput()
	}()
	return p, nil
}

// follow feeds stdout lines to onLine on one goroutine, from the start of the output,
// until the process has exited and the output is drained. done closes after that.
// Canceling ctx ends the process group.
func (p *proc) follow(ctx context.Context, onLine func([]byte)) {
	go func() {
		var err error
		if p.stdout != nil {
			err = readLines(p.stdout, p.exited, onLine)
		} else {
			err = tailLines(filepath.Join(p.dir, stdoutName), p.exited, onLine)
		}
		if p.killGroup {
			killLeftovers(p.pid)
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

// terminate asks the process group to end, then kills it if it has not exited in time.
func (p *proc) terminate() {
	select {
	case <-p.exited:
		return
	default:
	}
	signalTerm(p.pid)
	select {
	case <-p.exited:
	case <-time.After(termGrace):
		p.kill()
	}
}

func (p *proc) kill() { signalKill(p.pid) }

func (p *proc) stderrTail() string {
	if p.stderr != nil {
		return lastLines(strings.TrimSpace(string(p.stderr.data)), stderrLines)
	}
	f, err := os.Open(filepath.Join(p.dir, stderrName))
	if err != nil {
		return ""
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.Size() > tailBytes {
		_, _ = f.Seek(-tailBytes, io.SeekEnd)
	}
	data, _ := io.ReadAll(f)
	return lastLines(strings.TrimSpace(string(data)), stderrLines)
}

// lastLines keeps the end of text, at most max lines of it. A crash usually explains
// itself in its last few lines.
func lastLines(text string, max int) string {
	lines := strings.Split(text, "\n")
	if len(lines) > max {
		lines = lines[len(lines)-max:]
	}
	return strings.Join(lines, "\n")
}

// tailBuffer keeps the end of what is written to it.
type tailBuffer struct{ data []byte }

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.data = append(b.data, p...)
	if extra := len(b.data) - tailBytes; extra > 0 {
		b.data = b.data[extra:]
	}
	return len(p), nil
}

// tailLines reads a growing file line by line.
func tailLines(path string, exited <-chan struct{}, onLine func([]byte)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return readLines(f, exited, onLine)
}

// readLines reads r line by line. A line without its newline is still being written,
// unless the writer has exited. EOF only ends the reading after that, since a file
// that is still growing reports it too.
func readLines(r io.Reader, exited <-chan struct{}, onLine func([]byte)) error {
	reader := bufio.NewReader(r)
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
