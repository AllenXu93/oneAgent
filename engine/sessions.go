package engine

import (
	"encoding/json"
	"io"
	"os"
	"time"
)

// SessionFiles reads the session files a CLI writes for itself, whoever started the
// session. A driver takes what a transcript needs and ignores the rest.
//
// The formats were checked against AgentsView's parsers and test samples (MIT,
// github.com/kenn-io/agentsview, internal/parser); no code is copied from it.
type SessionFiles interface {
	// DefaultRoot is where the CLI keeps its data for this user.
	DefaultRoot() string
	// Discover lists the sessions under root.
	Discover(root string) ([]SessionFile, error)
	// Open gives a file's decompressed bytes. A byte offset into them is a stable
	// position, because the files are append-only JSONL.
	Open(path string) (io.ReadCloser, error)
	// ParseLine reads one line, updates meta, and gives the events and the line's time.
	ParseLine(line []byte, meta *SessionMeta) ([]Event, time.Time)
}

// SessionFile is one session's file.
type SessionFile struct {
	Engine   string // set by whoever gathers files across drivers
	NativeID string
	Path     string
	// CWD is set when it comes from outside the session file.
	CWD string
	// Title is the name the CLI gives the session outside the session file, when it
	// keeps one. A title read from the file is the fallback.
	Title string
	// State is where the session stands according to a source outside the file, when
	// the CLI keeps one. It outranks what the transcript's lines suggest, because a
	// step can finish while the turn goes on.
	State string
	// Compressed means the file's size says nothing about offsets into its content.
	Compressed bool
}

// SessionMeta accumulates a session's metadata across incremental reads.
type SessionMeta struct {
	CWD     string    `json:"cwd,omitempty"`
	Title   string    `json:"title,omitempty"`
	Started time.Time `json:"started,omitzero"`
	// Model and Effort are the latest the file shows, as the CLI names them. Whoever
	// reads the file records a change as a status event.
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
	// State is where the conversation stands at the latest line: open (the model or a
	// tool is expected to go on), asking (a tool waits for the user's answer), running
	// (a source outside the file says a turn is under way), done or failed. Who reads
	// it adds the file's age to say whether open is still working.
	State string `json:"state,omitempty"`
	// StateFromFile is the state the file's last line implies. A source outside the
	// file can outrank State for a while, and this keeps what it hides, so the state
	// returns to the file's word when the source says nothing.
	StateFromFile string `json:"state_from_file,omitempty"`
}

// The values of SessionMeta.State.
const (
	StateOpen    = "open"
	StateAsking  = "asking"
	StateRunning = "running"
	StateDone    = "done"
	StateFailed  = "failed"
)

// plainFiles is Open for CLIs that do not compress.
type plainFiles struct{}

func (plainFiles) Open(path string) (io.ReadCloser, error) { return os.Open(path) }

func parseTime(value string) time.Time {
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}
	}
	return at.UTC()
}

// flexibleText reads a value that is a string, a list of text blocks, or an object
// holding either under "content" or "output".
func flexibleText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		for _, block := range blocks {
			text += block.Text
		}
		return text
	}
	var object struct {
		Content json.RawMessage `json:"content"`
		Output  json.RawMessage `json:"output"`
	}
	if json.Unmarshal(raw, &object) == nil {
		if len(object.Content) > 0 {
			return flexibleText(object.Content)
		}
		if len(object.Output) > 0 {
			return flexibleText(object.Output)
		}
	}
	return string(raw)
}
