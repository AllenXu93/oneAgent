// Package engine runs one agent turn through an installed CLI and normalizes its events.
package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// Event is one normalized entry in a session transcript.
type Event struct {
	Time time.Time `json:"ts"`
	Turn int       `json:"turn,omitempty"`
	// Seq counts this turn's parsed CLI events. Parsing is deterministic, so a worker
	// taking over replays the CLI's output and skips the Seqs already written.
	Seq    int             `json:"seq,omitempty"`
	Type   string          `json:"type"` // user, text, thinking, tool_use, tool_result, status, error
	Text   string          `json:"text,omitempty"`
	Tool   string          `json:"tool,omitempty"`
	CallID string          `json:"call_id,omitempty"`
	Input  json.RawMessage `json:"input,omitempty"`
	Output string          `json:"output,omitempty"`
}

// Request describes one turn. Resume is the CLI's native session ID.
type Request struct {
	Bin    string
	CWD    string
	Model  string
	Effort string
	Resume string
	Prompt string
	Env    []string
	// Dir is an existing private directory for this turn's process files.
	Dir string
	// Adopt, when set, takes over a turn an earlier worker started in Dir.
	Adopt *Proc
}

// Sink receives a running turn's output.
type Sink struct {
	Event    func(Event)
	NativeID func(string)
	// Proc records the started process, so a later worker can take it over.
	Proc func(Proc)
}

// Result is a turn's terminal value. Canceling the context ends the turn.
type Result struct {
	Err error
}

// Turn is a started turn. Steer is nil when the CLI cannot take input mid-turn.
type Turn struct {
	Steer func(context.Context, string) error
	Done  <-chan Result
}

// Engine adapts one agent CLI. All engines run without approvals for now. A later
// approval mode belongs in an optional interface, the way Steer is optional.
type Engine interface {
	Start(ctx context.Context, req Request, sink Sink) (*Turn, error)
}

// Efforts is the one scale of reasoning effort across engines, weakest first.
var Efforts = []string{"low", "medium", "high", "xhigh", "max"}

// ValidEffort reports whether effort is empty, meaning the CLI's default, or on the scale.
func ValidEffort(effort string) bool {
	return effort == "" || slices.Contains(Efforts, effort)
}

// Lookup returns the engine for a CLI name.
func Lookup(name string) (Engine, error) {
	switch name {
	case "claude":
		return claudeEngine{}, nil
	case "codex":
		return codexEngine{}, nil
	case "agy":
		return agyEngine{}, nil
	}
	return nil, fmt.Errorf("不支持的引擎: %s（可选 claude、codex、agy）", name)
}
