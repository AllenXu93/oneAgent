package engine

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// LineParser reads one CLI's stdout. It runs on one goroutine, and a taken-over turn
// replays the output from the start, so parsing must be deterministic.
type LineParser interface {
	// Feed parses one line. nativeID is empty unless the line names the session.
	Feed(line []byte) (events []Event, nativeID string)
	// Finish gives the turn's outcome once the process is gone. Err wins over Output,
	// and NativeID and Effort are filled in by oneShot.
	Finish(procErr error) Result
}

// oneShot runs a CLI that does one turn per process and prints JSONL. stdin is the text
// to feed it, empty when the prompt goes in args.
func oneShot(ctx context.Context, req Request, sink Sink, args []string, stdin string, parser LineParser) (*Turn, error) {
	sink = sink.withDefaults()
	input, closeInput, err := promptInput(req, stdin)
	if err != nil {
		return nil, err
	}
	defer closeInput()
	p, err := launch(req, sink, args, input)
	if err != nil {
		return nil, err
	}
	var native string
	p.follow(ctx, func(line []byte) {
		events, id := parser.Feed(line)
		if id != "" {
			native = id
			sink.NativeID(id)
		}
		raw := bytes.TrimSpace(bytes.Clone(line))
		for _, event := range events {
			// An event built from several lines has no one line to point at.
			if !event.synthetic {
				event.Raw = raw
			}
			sink.Event(event)
		}
	})
	done := make(chan Result, 1)
	go func() {
		<-p.done
		result := parser.Finish(p.err)
		if result.Err != nil {
			result.Output = ""
		}
		result.NativeID, result.Effort = native, req.Effort
		done <- result
	}()
	return &Turn{Done: done}, nil
}

// promptInput gives the prompt as stdin: it may be long, or start with a dash. With a
// Dir it is a file rather than a pipe, so the CLI does not depend on this worker.
func promptInput(req Request, text string) (io.Reader, func(), error) {
	if text == "" || req.Adopt != nil {
		return nil, func() {}, nil
	}
	if req.Dir == "" {
		return strings.NewReader(text), func() {}, nil
	}
	path := filepath.Join(req.Dir, "prompt")
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		return nil, nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	return f, func() { _ = f.Close() }, nil
}
