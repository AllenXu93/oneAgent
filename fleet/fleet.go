// Package fleet reaches other machines through the shared database: it lists and reads
// their sessions (--remote) and sends their daemons commands (--machine). Nothing here
// prints, reads os.Args or exits.
package fleet

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// Timeout is how long a caller should allow a query or a command sent to another
// machine. Dispatch gives up when its context ends and names this value in the error.
const Timeout = 30 * time.Second

// ErrOffline means the machine's daemon has not sent a heartbeat recently.
var ErrOffline = errors.New("fleet: machine offline")

type offline struct{ machine string }

func (e offline) Error() string {
	return fmt.Sprintf("machine %s is offline: its daemon has not sent a heartbeat for over %v", e.machine, store.OfflineAfter)
}

func (offline) Is(target error) bool { return target == ErrOffline }

// ListParams selects sessions: Machine empty means all machines.
type ListParams struct {
	Machine string
	Limit   int
}

// List, Get and Read take any store.Reader, so they also serve the sessions collected
// on this machine from its local store.

// List returns the sessions the machines' daemons collected, newest first.
func List(ctx context.Context, db store.Reader, p ListParams) ([]store.Session, error) {
	return db.ListSessions(ctx, p.Machine, p.Limit)
}

// Machine returns what a machine's daemon last reported about its CLIs and their models.
func Machine(ctx context.Context, db store.Store, machine string) (store.MachineInfo, error) {
	return db.ReadMachine(ctx, machine)
}

// Get returns one collected session.
func Get(ctx context.Context, db store.Reader, ref store.Ref) (store.Session, error) {
	return db.GetSession(ctx, ref)
}

// ReadParams selects events: those after a cursor, or only the last Tail of them.
type ReadParams struct {
	Ref   store.Ref
	After int64
	Tail  int
	View  session.View
	Raw   bool
}

// Read returns a page of a collected session's transcript in a view, or its stored
// events when Raw is set. Tail counts the entries after the view has merged them.
func Read(ctx context.Context, db store.Reader, p ReadParams) (store.Transcript, error) {
	row, err := db.GetSession(ctx, p.Ref)
	if err != nil {
		return store.Transcript{}, err
	}
	events, next, err := db.ReadEvents(ctx, p.Ref, p.After, 0)
	if err != nil {
		return store.Transcript{}, err
	}
	for i := range events {
		events[i].Type = engine.NormalizeType(events[i].Type)
	}
	got := store.Transcript{Session: row.Address, Status: row.Status, Events: events, Next: next}
	if !p.Raw {
		got = session.Project(got, p.View)
	}
	if p.Tail > 0 && len(got.Events) > p.Tail {
		got.Events = got.Events[len(got.Events)-p.Tail:]
	}
	return got, nil
}

// Dispatch sends a command to a machine's daemon and returns its output once it has
// run. A failure on that machine comes back as the error.
func Dispatch(ctx context.Context, db store.Store, machine string, command store.Command) (string, error) {
	online, err := db.Online(ctx, machine)
	if err != nil {
		return "", err
	}
	if !online {
		return "", offline{machine}
	}
	id, err := db.Enqueue(ctx, machine, command)
	if err != nil {
		return "", err
	}
	for {
		output, failure, done, err := db.Result(ctx, id)
		if errors.Is(err, context.DeadlineExceeded) || (err == nil && !done && ctx.Err() != nil) {
			break
		}
		if err != nil {
			return "", err
		}
		if done {
			if failure != "" {
				return "", errors.New(failure)
			}
			return output, nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return "", fmt.Errorf("command %d produced no result within %v and may still run; the other machine needs [remote] accept_commands", id, Timeout)
}
