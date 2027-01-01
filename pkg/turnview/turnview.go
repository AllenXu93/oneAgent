// Package turnview folds a transcript's raw engine events into the turns a
// conversation view shows: one turn per human message, with assistant text,
// thinking, tool calls and their results assembled in the order they ran.
//
// It is the one implementation of the folding rules. The desktop renders its
// turns from here, and the daemon can project the same turns for summaries
// without importing the desktop's internal model.
package turnview

import (
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

// CostSummary is one session's or one turn's usage rolled up into money.
type CostSummary struct {
	CostUSD    float64      `json:"cost_usd"`
	Unpriced   []string     `json:"unpriced,omitempty"`
	Input      int64        `json:"input"`
	Output     int64        `json:"output"`
	CacheRead  int64        `json:"cache_read"`
	CacheWrite int64        `json:"cache_write"`
	ByModel    []ModelUsage `json:"by_model,omitempty"`
}

// ModelUsage is one model's share of a cost summary.
type ModelUsage struct {
	Model      string  `json:"model"`
	Input      int64   `json:"input"`
	Output     int64   `json:"output"`
	CacheRead  int64   `json:"cache_read"`
	CacheWrite int64   `json:"cache_write"`
	CostUSD    float64 `json:"cost_usd"`
	Unpriced   bool    `json:"unpriced,omitempty"`
}

// ScheduledTask keeps the instructions separate from a human prompt.
// Quiet means the completed check produced no update requiring attention.
type ScheduledTask struct {
	Name   string `json:"name"`
	Prompt string `json:"prompt,omitempty"`
	Quiet  bool   `json:"quiet,omitempty"`
}

// Turn is one user message and everything the agent did for it.
type Turn struct {
	ID string `json:"id,omitempty"`
	// Key is how the transcript grouped this turn's events: its turn id, or
	// the ordinal for a transcript that has none. A window matches a turn's
	// whole-session price to the row it shows by this key, and a client asks
	// for one turn by it.
	Key        string         `json:"key,omitempty"`
	Index      int            `json:"index"`
	Order      int            `json:"order,omitempty"`
	Status     string         `json:"status"`
	Model      string         `json:"model,omitempty"`
	Effort     string         `json:"effort,omitempty"`
	Started    time.Time      `json:"started_at,omitzero"`
	Finished   time.Time      `json:"finished_at,omitzero"`
	Cost       CostSummary    `json:"cost"`
	Blocks     []*Block       `json:"blocks"`
	Scheduled  *ScheduledTask `json:"scheduled,omitempty"`
	CheckOpen  bool           `json:"-"`
	PromptOpen bool           `json:"-"`
	// Open is view state: the intermediate steps expanded. A finished turn
	// otherwise shows only the prompt and the final reply.
	Open bool `json:"open,omitempty"`
	// Summary marks a turn assembled from a TurnView: only the prompt, the
	// reply preview and the notices are present, while ToolCount and
	// ThinkingCount stand in for the work that was folded away. A client loads
	// the whole turn before it shows the steps behind that count.
	Summary       bool `json:"-"`
	ToolCount     int  `json:"-"`
	ThinkingCount int  `json:"-"`
}

// Block kinds.
const (
	BlockUser       = "user"
	BlockAssistant  = "assistant"
	BlockThinking   = "thinking"
	BlockTool       = "tool"
	BlockNotice     = "notice"
	BlockCompact    = "compact"
	BlockWatch      = "watch"
	BlockWriterWait = "writer_wait"
	BlockError      = "error"
)

// Block is one rendered item inside a turn.
type Block struct {
	UserDisplay *engine.PromptDisplay `json:"user_display,omitempty"`

	Files     []string             `json:"files,omitempty"`
	Fork      *ForkAction          `json:"fork,omitempty"`
	Kind      string               `json:"kind"`
	Time      time.Time            `json:"ts"`
	Text      string               `json:"text,omitempty"`
	Parts     []engine.MessagePart `json:"parts,omitempty"`
	Streaming bool                 `json:"streaming,omitempty"`
	// StreamID ties a streaming block to the deltas that build it, so a delta
	// can be appended without rebuilding the transcript.
	StreamID  string `json:"-"`
	SendState string `json:"send_state,omitempty"`
	// NativeID is the driver's native fork point for this block, when known:
	// a message ID, or a completed native turn reference for Codex.
	// A message the host wrote itself has none.
	NativeID string `json:"native_id,omitempty"`
	// MessageID locates the completed reply in the published transcript.
	MessageID string `json:"message_id,omitempty"`
	Error     string `json:"error,omitempty"`
	// ErrorKind names an error block's actionable condition, so a host can act on
	// it without matching the message. See engine.ErrorKindOf.
	ErrorKind string `json:"error_kind,omitempty"`
	// TokensBefore and TokensAfter are the context sizes a compaction reported,
	// when the CLI names them; both are zero when it does not.
	TokensBefore int64 `json:"tokens_before,omitempty"`
	TokensAfter  int64 `json:"tokens_after,omitempty"`
	// Open is view state: a thinking block or a tool's output expanded.
	Open bool  `json:"open,omitempty"`
	Tool *Tool `json:"tool,omitempty"`
	// Watch is the session notification `oneagent watch` delivered, when this
	// block is one. It is parsed out of the message so the window can show the
	// outcome instead of the notification's own fixed text.
	Watch *Watch `json:"watch,omitempty"`
}

// Watch is a session notification: which session and turn finished, how, and
// the error that stopped it when there was one.
type Watch struct {
	Session string `json:"session"`
	Turn    string `json:"turn,omitempty"`
	Status  string `json:"status"`
	Error   string `json:"error,omitempty"`
}

// Tool is a tool call and, once it lands, its result.
type Tool struct {
	CallID  string `json:"call_id"`
	Name    string `json:"name"`
	Kind    string `json:"kind"` // shell | read | write | edit | search | web | task | other
	Summary string `json:"summary"`
	Status  string `json:"status"` // pending | ok | failed

	Command     string               `json:"command,omitempty"`
	Path        string               `json:"path,omitempty"`
	Pattern     string               `json:"pattern,omitempty"`
	OldText     string               `json:"old_text,omitempty"`
	NewText     string               `json:"new_text,omitempty"`
	Input       string               `json:"input,omitempty"`
	Output      string               `json:"output,omitempty"`
	OutputParts []engine.MessagePart `json:"output_parts,omitempty"`
	OutputBytes int                  `json:"output_bytes,omitempty"`
	IsError     bool                 `json:"is_error,omitempty"`

	// Open is view state: the tool's output or parameters expanded.
	Open bool `json:"open,omitempty"`
}

// HasDiff reports whether the tool can show a text diff.
func (t *Tool) HasDiff() bool {
	return (t.Kind == ToolEdit || t.Kind == ToolWrite) && (t.OldText != "" || t.NewText != "")
}

// Tool kinds, matching engine.ToolKind.
const (
	ToolShell  = "shell"
	ToolRead   = "read"
	ToolWrite  = "write"
	ToolEdit   = "edit"
	ToolSearch = "search"
	ToolWeb    = "web"
	ToolTask   = "task"
	ToolOther  = "other"
)
