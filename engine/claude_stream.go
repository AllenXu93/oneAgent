package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/internal/testwait"
)

// The idea of keeping Claude alive on `--input-format stream-json` and counting the
// user messages it echoes back with `--replay-user-messages` is Senate's
// daemon/engine/input_stream.go, itself derived from multica. Here the stdin is the
// same FIFO the RPC drivers use, so a worker that takes over can keep writing to it,
// and the count of messages sent is saved in a file so it survives the worker.

// claudeInput is the state of what was sent to a running Claude and what it took.
type claudeInput struct {
	mu    sync.Mutex
	stdin *os.File
	// sentFile has one line per message sent, in managed mode. A worker that takes over
	// counts them, since its own memory starts empty.
	sentFile string
	sent     int
	finished bool
	done     chan struct{} // closed once the turn is over
	writeMu  sync.Mutex
}

// send writes one user message. The count goes up first, so an echo never overtakes it.
func (s *claudeInput) send(text string) error {
	data, err := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}})
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.finished {
		s.mu.Unlock()
		return errors.New("claude turn already finished")
	}
	if s.sentFile != "" {
		if err = appendLine(s.sentFile); err != nil {
			s.mu.Unlock()
			return err
		}
	}
	s.sent++
	s.mu.Unlock()
	// A long message waits here for Claude to read it; the output must keep being read
	// meanwhile, so the counters are not held.
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err = s.stdin.Write(append(data, '\n'))
	return err
}

// write sends a message outside the turn's count, for maintenance on a held turn.
func (s *claudeInput) write(text string) error {
	data, err := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}})
	if err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err = s.stdin.Write(append(data, '\n'))
	return err
}

func appendLine(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	_, err = f.WriteString("\n")
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

// over is called at each result event, with how many messages Claude has echoed. The
// turn is over when it has taken everything sent; otherwise more results will follow.
func (s *claudeInput) over(echoed int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.finished && echoed >= s.sent {
		s.finished = true
		close(s.done)
	}
}

// claudeStream runs one turn with Claude reading its messages from stdin. The first
// message is the prompt and later ones are steers. Claude does not exit by itself: the
// turn ends at the result event, and then the process is asked to stop.
func claudeStream(ctx context.Context, req Request, sink Sink, prompt string, parser *claudeParser) (*Turn, error) {
	sink = sink.withDefaults()
	args := append(claudeArgs(req), "--input-format", "stream-json", "--replay-user-messages")
	child, writer, err := rpcStdin(req)
	if err != nil {
		return nil, err
	}
	if child != nil {
		defer child.Close()
	}
	input := &claudeInput{stdin: writer, done: make(chan struct{})}
	if req.Dir != "" {
		input.sentFile = filepath.Join(req.Dir, "sent")
		if data, err := os.ReadFile(input.sentFile); err == nil {
			input.sent = bytes.Count(data, []byte("\n"))
		}
	}
	p, err := launch(req, sink, args, child)
	if err != nil {
		_ = writer.Close()
		return nil, err
	}
	var held *claudeHeld
	gate := &outputGate{}
	if req.Hold {
		sink = gate.wrap(sink)
		held = newClaudeHeld(req.Resume)
		held.input, held.proc, held.closeFn = input, p, closeHeld(writer, p)
	}
	// A held turn keeps reading after its result, so the result is read under this lock.
	var parsing sync.Mutex
	var native string
	p.follow(ctx, func(line []byte) {
		if held != nil {
			held.observe(line)
		}
		parsing.Lock()
		defer parsing.Unlock()
		results := parser.results
		events, id := parser.Feed(line)
		if id != "" {
			native = id
			sink.NativeID(id)
		}
		raw := bytes.TrimSpace(bytes.Clone(line))
		for _, event := range events {
			deliver(sink, event, raw)
		}
		if parser.results > results && parser.queued == 0 {
			input.over(parser.replayed)
		}
	})
	if req.Adopt == nil {
		if err = input.send(prompt); err != nil {
			p.kill()
			<-p.done
			_ = writer.Close()
			return nil, err
		}
	}
	done := make(chan Result, 1)
	go func() {
		finished := false
		select {
		case <-input.done:
			finished = true
			if req.Hold {
				gate.close()
				parsing.Lock()
				result := parser.Finish(nil)
				result.NativeID = native
				parsing.Unlock()
				if result.Err != nil {
					result.Output = ""
				}
				result.Effort = req.Effort
				done <- result
				return
			}
			// Attached, this EOF asks Claude to exit. With a FIFO it changes nothing.
			_ = writer.Close()
			select {
			case <-p.done:
			case <-time.After(testwait.Period(finishGrace)):
				p.terminate()
				<-p.done
			}
		case <-p.done:
		}
		_ = writer.Close()
		procErr := p.err
		if finished {
			// Whatever the exit status says, it is the stop that was asked for.
			procErr = nil
		}
		result := parser.Finish(procErr)
		if result.Err != nil {
			result.Output = ""
		}
		result.NativeID, result.Effort = native, req.Effort
		done <- result
	}()
	turn := &Turn{Steer: func(_ context.Context, text string) error { return input.send(text) }, Done: done}
	if held != nil {
		turn.Held = held
		turn.Steer = func(_ context.Context, text string) error {
			held.markSteered()
			return input.send(text)
		}
	}
	return turn, nil
}
