package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/AllenXu93/oneAgent/engine/driver/claude"
	"github.com/AllenXu93/oneAgent/internal/testwait"
)

const (
	claudeWriteWait  = 15 * time.Second
	claudeErrorGrace = 10 * time.Second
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
	failure  *time.Timer
}

// send writes one user message. The count goes up first, so an echo never overtakes it.
func (s *claudeInput) send(ctx context.Context, content any) (bool, error) {
	data, err := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": content}})
	if err != nil {
		return false, err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	if s.finished || s.failure != nil {
		s.mu.Unlock()
		return false, errors.New("claude is finishing this turn")
	}
	if s.sentFile != "" {
		if err = appendLine(s.sentFile); err != nil {
			s.mu.Unlock()
			return false, err
		}
	}
	s.sent++
	s.mu.Unlock()
	return true, s.writeLine(ctx, append(data, '\n'))
}

// write sends a message outside the turn's count, for maintenance on a held turn.
func (s *claudeInput) write(ctx context.Context, text string) error {
	data, err := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}})
	if err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.writeLine(ctx, append(data, '\n'))
}

func (s *claudeInput) writeLine(ctx context.Context, data []byte) error {
	ctx, cancel := context.WithTimeout(ctx, claudeWriteWait)
	defer cancel()
	deadline, _ := ctx.Deadline()
	if s.stdin.SetWriteDeadline(deadline) == nil {
		interrupted := make(chan struct{})
		stop := context.AfterFunc(ctx, func() {
			_ = s.stdin.SetWriteDeadline(time.Now())
			close(interrupted)
		})
		defer func() {
			if !stop() {
				<-interrupted
			}
			_ = s.stdin.SetWriteDeadline(time.Time{})
		}()
	}
	for len(data) != 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := s.stdin.Write(data)
		data = data[n:]
		if err == nil || errors.Is(err, io.ErrShortWrite) {
			continue
		}
		if !errors.Is(err, syscall.EAGAIN) {
			return err
		}
		// On macOS Go does not poll FIFO descriptors. The writer was opened
		// nonblocking, so a full FIFO can be retried while honoring cancellation.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(testwait.Period(followPoll)):
		}
	}
	return nil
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

// over finishes once the CLI has accounted for every input. After an error with an
// empty CLI queue, missing echoes may never arrive. Give them a brief chance to
// produce a subsequent result and send any new input through a fresh turn.
func (s *claudeInput) over(echoed, queued int, failed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		s.failure.Stop()
		s.failure = nil
	}
	if s.finished || queued != 0 {
		return
	}
	if echoed >= s.sent {
		s.finish()
	} else if failed {
		var timer *time.Timer
		timer = time.AfterFunc(testwait.Period(claudeErrorGrace), func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.failure == timer {
				s.finish()
			}
		})
		s.failure = timer
	}
}

func (s *claudeInput) finish() {
	s.finished = true
	close(s.done)
}

// claudeStream runs one turn with Claude reading its messages from stdin. The first
// message is the prompt and later ones are steers. Claude does not exit by itself: the
// turn ends at the result event, and then the process is asked to stop.
func claudeStream(ctx context.Context, req Request, sink Sink, prompt any, parser *claudeParser) (*Turn, error) {
	sink = sink.withDefaults()
	args := append(claudeArgs(req), "--input-format", "stream-json", "--replay-user-messages")
	// A write-only FIFO reports a dead Claude instead of accepting input by virtue
	// of the worker itself holding the read end open.
	child, writer, err := rpcStdin(req, os.O_WRONLY|syscall.O_NONBLOCK)
	if req.Adopt != nil && errors.Is(err, syscall.ENXIO) && !req.Adopt.Alive() {
		// The process died before takeover. Drain its saved output to recover a
		// result if it already finished, without reopening the dead input stream.
		writer, err = os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	}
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
		if req.PromptSuggestions {
			held.suggestion = make(chan string, 1)
		}
		held.input, held.proc, held.closeFn = input, p, closeHeld(writer, p)
	}
	actions := newTurnActions(req, sink)
	interactive := req.Interactive && !req.NoTools
	// A held turn keeps reading after its result, so the result is read under this lock.
	var parsing sync.Mutex
	var native string
	p.follow(ctx, func(line []byte) {
		if interactive && bytes.Contains(line, []byte(`"request_id"`)) {
			var control claude.Control
			if json.Unmarshal(line, &control) == nil && control.ID != "" {
				id, _ := json.Marshal(control.ID)
				switch control.Type {
				case "control_cancel_request":
					actions.resolve(actionID(id), nil)
					return
				case "control_request":
					send := func(result any) error {
						data, err := json.Marshal(control.Response(result))
						if err != nil {
							return err
						}
						input.writeMu.Lock()
						defer input.writeMu.Unlock()
						return input.writeLine(ctx, append(data, '\n'))
					}
					r, ok := control.Interaction(req.CWD)
					if !ok || !actions.offer(id, r, send, false) {
						if err := send(claude.Denied()); err != nil {
							p.kill()
						}
					}
					return
				}
			}
		}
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
		if parser.results > results {
			input.over(parser.replayed, parser.queued, parser.failure != "")
		}
	})
	if req.Adopt == nil {
		if _, err = input.send(ctx, prompt); err != nil {
			p.kill()
			<-p.done
			_ = writer.Close()
			return nil, err
		}
	}
	done := make(chan Result, 1)
	go func() {
		defer actions.close()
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
				if result.Err == nil {
					result.Effort = req.Effort
					done <- result
					return
				}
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
	steer := func(steerCtx context.Context, text string, images []string) error {
		if req.Adopt != nil && !p.killGroup {
			return rejectedSteer{ErrInterrupted}
		}
		content, err := claudePrompt(Request{Prompt: text, Images: images, RequireImageContent: true})
		if err != nil {
			return rejectedSteer{err}
		}
		if held != nil {
			held.markSteered()
		}
		attempted, err := input.send(steerCtx, content)
		if err == nil {
			return nil
		}
		if attempted {
			// The FIFO may contain part of a JSON record. Retire this process so
			// the worker can use a fresh stream for the queued message.
			go p.terminate()
			return fmt.Errorf("write to Claude: %w", err)
		}
		return rejectedSteer{err}
	}
	turn := &Turn{SteerImages: steer, Done: done}
	turn.Steer = func(ctx context.Context, text string) error { return steer(ctx, text, nil) }
	if interactive {
		turn.ReplyAction = actions.reply
	}
	if held != nil {
		turn.Held = held
		turn.Suggestion = held
	}
	return turn, nil
}
