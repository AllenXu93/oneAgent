package engine

import (
	"context"
	"io"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/internal/testwait"
)

// A held turn keeps its CLI alive after the turn's result, so a host can compact the
// session on the same connection before the next turn starts. The decision whether to
// compact belongs to the host; how a CLI compacts and how its lifecycle is confirmed
// belong here.
//
// The native lifecycle checks were moved from Senate's daemon/engine/*_compact.go.

// ContextUsage is how full a session's context was at its last model call. Source and
// WindowSource name where each number came from, so a host can refuse one it does not
// trust. Tokens is zero when the last sample was unusable.
type ContextUsage struct {
	Tokens       int
	Window       int
	Source       string
	WindowSource string
	At           time.Time
}

// Boundary is what a held turn knows once its result is out.
type Boundary struct {
	Session string
	Turn    string // the CLI's ID of the finished turn, when it has one
	Usage   ContextUsage
	Busy    bool // work may still be running: an open tool, a background task
	Steered bool // the turn took input after it started
	// CompactedAt is set when the CLI compacted by itself during the turn.
	CompactedAt time.Time
}

// CompactOutcome is the result of a compaction on a held turn. An empty Failure means
// the CLI's own lifecycle confirmed it; otherwise Failure says what went wrong, and the
// session may or may not have been compacted.
type CompactOutcome struct {
	Failure         string
	TurnID          string
	ItemID          string
	TurnStartedAt   time.Time
	ItemStartedAt   time.Time
	ItemCompletedAt time.Time
	TurnCompletedAt time.Time
	TurnStatus      string
}

// Held is the connection a held turn leaves open. Output after the turn's Result never
// reaches the Sink.
type Held interface {
	// Boundary reads the turn's end state. On an error the Boundary still carries what
	// the output already showed, marked Busy.
	Boundary(ctx context.Context) (Boundary, error)
	// Compact asks the CLI to compact and returns when that is confirmed or has failed.
	// accepted runs once the CLI has taken the request; its error fails the compaction.
	Compact(ctx context.Context, accepted func() error) CompactOutcome
	// Close ends the CLI. It is safe to call more than once.
	Close()
}

// outputGate stops a held turn's output from reaching the host after its result.
type outputGate struct {
	mu     sync.Mutex
	closed bool
}

func (g *outputGate) wrap(sink Sink) Sink {
	event := sink.Event
	sink.Event = func(e Event) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if !g.closed {
			event(e)
		}
	}
	return sink
}

func (g *outputGate) close() {
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()
}

// closeHeld ends a held CLI: EOF first, then a signal if it does not exit in time.
func closeHeld(stdin io.Closer, p *proc) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			_ = stdin.Close()
			select {
			case <-p.done:
			case <-time.After(testwait.Period(finishGrace)):
				p.terminate()
				<-p.done
			}
		})
	}
}
