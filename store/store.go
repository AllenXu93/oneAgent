// Package store defines the data a daemon reports and a CLI queries. It has no
// database dependency: store/postgres is one implementation, and a host can have
// its own.
package store

import (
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
