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

// Session is a session row. Status is the managed status when oneagent runs the
// session, otherwise active or quiet from how recently its file changed.
type Session struct {
	Ref
	Address   string     `json:"address"`
	CWD       string     `json:"cwd"`
	Title     string     `json:"title,omitempty"`
	Started   *time.Time `json:"started_at,omitempty"`
	Updated   time.Time  `json:"updated_at"`
	ManagedID string     `json:"managed_id,omitempty"`
	Status    string     `json:"status"`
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
	Kind   string `json:"kind"` // run, send, stop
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
