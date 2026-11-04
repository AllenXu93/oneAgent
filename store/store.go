// Package store defines the data a daemon reports and a CLI queries. It has no
// database dependency: store/postgres is one implementation, and a host can have
// its own.
package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

// OfflineAfter is how long a machine may go without a heartbeat.
const OfflineAfter = time.Minute

// Ref names a session across machines, written machine:engine:native_id.
type Ref struct {
	Machine  string `json:"machine"`
	Engine   string `json:"engine"`
	NativeID string `json:"native_id"`
}

func (r Ref) String() string { return r.Machine + ":" + r.Engine + ":" + r.NativeID }

// ParseRef splits from the right, since a machine name may hold a colon.
func ParseRef(text string) (Ref, error) {
	last := strings.LastIndex(text, ":")
	if last > 0 {
		middle := strings.LastIndex(text[:last], ":")
		if middle > 0 && last < len(text)-1 && middle < last-1 {
			return Ref{Machine: text[:middle], Engine: text[middle+1 : last], NativeID: text[last+1:]}, nil
		}
	}
	return Ref{}, fmt.Errorf("远程 Session 的写法是 machine:engine:native_id，收到 %q", text)
}

// ActiveWindow is how recently a session file must have changed for an unfinished
// conversation to count as working.
const ActiveWindow = 10 * time.Minute

// Status words of a collected session, besides those of a managed session.
const (
	StatusWorking     = "working"
	StatusWaiting     = "waiting"
	StatusDone        = "done"
	StatusInterrupted = "interrupted"
	StatusFailed      = "failed"
)

// CollectedStatus is the status of a session that oneagent does not run, from the state
// its CLI's driver read from the file and how long ago the file changed. An open
// conversation is working only while the file is fresh, so working and interrupted are
// inferences about someone else's process, not facts.
func CollectedStatus(state string, updated, now time.Time) string {
	switch state {
	case engine.StateAsking:
		return StatusWaiting
	case engine.StateFailed:
		return StatusFailed
	case engine.StateOpen:
		if now.Sub(updated) <= ActiveWindow {
			return StatusWorking
		}
		return StatusInterrupted
	}
	// Done, or a file that shows nothing to the contrary.
	return StatusDone
}

// Session is a session row. Status is the managed status when oneagent runs the
// session, otherwise CollectedStatus of State.
type Session struct {
	Ref
	Address   string     `json:"address"`
	CWD       string     `json:"cwd"`
	Title     string     `json:"title,omitempty"`
	Started   *time.Time `json:"started_at,omitempty"`
	Updated   time.Time  `json:"updated_at"`
	ManagedID string     `json:"managed_id,omitempty"`
	// State is what the driver read from the file; see engine.SessionMeta.
	State  string `json:"state,omitempty"`
	Status string `json:"status"`
}

// Event is an event with its position in the session's file.
type Event struct {
	Offset int64
	Index  int
	Event  engine.Event
}

// Sink is where a daemon sends what it collects. store/postgres is one implementation.
// A host with its own server, such as Senate, can implement this instead of giving
// every machine database access.
type Sink interface {
	Heartbeat(ctx context.Context, machine string) error
	WriteBatch(ctx context.Context, row Session, events []Event) error
	DeleteSession(ctx context.Context, ref Ref) error
	SetManaged(ctx context.Context, ref Ref, managedID, status string) error
}

// CommandSource is optional for a Sink. Only a backend that queues commands for
// machines implements it, and a daemon needs it only with accept_commands.
type CommandSource interface {
	Claim(ctx context.Context, machine string) (int64, []byte, error)
	Finish(ctx context.Context, id int64, output, failure string) error
}

// Store is everything the standalone tool needs from its shared database.
type Store interface {
	Sink
	CommandSource
	ListSessions(ctx context.Context, machine string, limit int) ([]Session, error)
	GetSession(ctx context.Context, ref Ref) (Session, error)
	ReadEvents(ctx context.Context, ref Ref, after int64, tail int) ([]engine.Event, int64, error)
	Online(ctx context.Context, machine string) (bool, error)
	Enqueue(ctx context.Context, machine string, payload any) (int64, error)
	Result(ctx context.Context, id int64) (output, failure string, done bool, err error)
	Close()
}

// Transcript is a page of a session's events. Next is the cursor to continue from.
type Transcript struct {
	Session string         `json:"session"`
	Status  string         `json:"status"`
	Events  []engine.Event `json:"events"`
	Next    int64          `json:"next_cursor"`
}

// Command is what a daemon accepts from another machine. It deliberately has no binary
// path or free arguments: database access must not mean running an arbitrary program.
type Command struct {
	Kind   string `json:"kind"` // run, send, compact, stop
	Engine string `json:"engine,omitempty"`
	CWD    string `json:"cwd,omitempty"`
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
	Resume string `json:"resume,omitempty"`
	Force  bool   `json:"force,omitempty"`
	Name   string `json:"name,omitempty"`
	Prompt string `json:"prompt,omitempty"`
	ID     string `json:"id,omitempty"`
	Text   string `json:"text,omitempty"`
}
