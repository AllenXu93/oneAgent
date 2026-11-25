// Package model holds the values the desktop renders. It is deliberately
// free of UI and storage code: data sources fill these values, and the view
// only reads them.
package model

import (
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

// Session is one row of the session tree.
type Session struct {
	Key            string `json:"key"`
	ManagedID      string `json:"managed_id,omitempty"`
	NativeID       string `json:"native_id,omitempty"`
	ParentThreadID string `json:"parent_thread_id,omitempty"`
	AgentPath      string `json:"agent_path,omitempty"`
	ProjectID      string `json:"project_id,omitempty"`
	ProjectName    string `json:"project_name,omitempty"`
	ProjectPath    string `json:"project_path,omitempty"`
	Address        string `json:"address,omitempty"`
	Engine         string `json:"engine"`
	Title          string `json:"title"`
	CWD            string `json:"cwd"`
	Workspace      string `json:"workspace,omitempty"`
	WorkspaceID    string `json:"workspace_id,omitempty"`
	// WorkspaceGroup is the server workspace this row's machine workspace was
	// merged into. Its ID is what groups rows across machines; WorkspaceID is
	// still what the machine's registry calls the workspace.
	WorkspaceGroup   string    `json:"workspace_group,omitempty"`
	WorkspaceGroupID string    `json:"workspace_group_id,omitempty"`
	Machine          string    `json:"machine,omitempty"`
	Status           string    `json:"status"`
	IncompleteReason string    `json:"incomplete_reason,omitempty"`
	Model            string    `json:"model,omitempty"`
	Effort           string    `json:"effort,omitempty"`
	Started          time.Time `json:"started_at,omitzero"`
	Updated          time.Time `json:"updated_at"`
	Active           bool      `json:"active"`
	Archived         bool      `json:"archived,omitempty"`
	// Pinned keeps a session at the top of its group. It is the desktop's own
	// preference, not something the session stores.
	Pinned bool `json:"pinned,omitempty"`
	// Followed keeps a session in the 关注 view after it stops being recent.
	// Like Pinned, it is the window's own preference.
	Followed bool `json:"followed,omitempty"`
	// Unread says the session changed since the window last read it. The
	// agent CLIs have no read state, so the window keeps its own.
	Unread bool `json:"unread,omitempty"`
	// Remote says the session belongs to another machine, whose daemon may
	// take a few seconds to upload what a turn just produced.
	Remote bool `json:"remote,omitempty"`
}

// CostSummary is a session's or a turn's token and money roll-up.
type CostSummary struct {
	CostUSD    float64      `json:"cost_usd"`
	Unpriced   []string     `json:"unpriced,omitempty"`
	Input      int64        `json:"input"`
	Output     int64        `json:"output"`
	CacheRead  int64        `json:"cache_read"`
	CacheWrite int64        `json:"cache_write"`
	ByModel    []ModelUsage `json:"by_model,omitempty"`
}

// Machine is one machine the window can reach, with how many sessions it holds.
type Machine struct {
	Name     string    `json:"name"`
	Local    bool      `json:"local"`
	Online   bool      `json:"online"`
	Sessions int       `json:"sessions"`
	Updated  time.Time `json:"updated,omitempty"`
	LastSeen time.Time `json:"last_seen,omitzero"`
}

// UsageRow is one model's token totals in one hour on one machine.
type UsageRow struct {
	Time        time.Time `json:"time"`
	Machine     string    `json:"machine,omitempty"`
	Engine      string    `json:"engine,omitempty"`
	Model       string    `json:"model"`
	Project     string    `json:"project,omitempty"`
	Calls       int64     `json:"calls"`
	Input       int64     `json:"input"`
	Output      int64     `json:"output"`
	CacheRead   int64     `json:"cache_read"`
	CacheWrite  int64     `json:"cache_write"`
	LongContext bool      `json:"long_context,omitempty"`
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

// Detail is one session's structured conversation.
type Detail struct {
	Actions []engine.PendingAction `json:"-"`
	Session Session                `json:"session"`
	Turns   []*Turn                `json:"turns"`
	Cost    CostSummary            `json:"cost"`
	// CostPartial says Cost covers only the pages read so far: older calls
	// are still being read, so the price can only grow.
	CostPartial bool `json:"-"`
	// TotalTurns is the session's turn count once the whole transcript is
	// known; zero while only the loaded pages are counted.
	TotalTurns int `json:"-"`
	// LoadedThrough is independent of sidebar status and read marks.
	LoadedThrough time.Time `json:"-"`
	// Raw is a compact event log, for the raw view.
	Raw string `json:"raw,omitempty"`
}

// Turn is one user message and everything the agent did for it.
type Turn struct {
	ID string `json:"id,omitempty"`
	// Key is how the transcript grouped this turn's events: its turn id, or
	// the ordinal for a transcript that has none. A window matches a turn's
	// whole-session price to the row it shows by this key.
	Key      string      `json:"-"`
	Index    int         `json:"index"`
	Status   string      `json:"status"`
	Model    string      `json:"model,omitempty"`
	Effort   string      `json:"effort,omitempty"`
	Started  time.Time   `json:"started_at,omitzero"`
	Finished time.Time   `json:"finished_at,omitzero"`
	Cost     CostSummary `json:"cost"`
	Blocks   []*Block    `json:"blocks"`
	// Open is view state: the intermediate steps expanded. A finished turn
	// otherwise shows only the prompt and the final reply.
	Open bool `json:"open,omitempty"`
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
	Kind      string               `json:"kind"`
	Time      time.Time            `json:"ts"`
	Text      string               `json:"text,omitempty"`
	Parts     []engine.MessagePart `json:"parts,omitempty"`
	Streaming bool                 `json:"streaming,omitempty"`
	SendState string               `json:"send_state,omitempty"`
	// NativeID is the CLI's own ID for the message this block came from, when
	// it reports one. A branch starts at a native message; a message the host
	// wrote itself has none.
	NativeID string `json:"native_id,omitempty"`
	Error    string `json:"error,omitempty"`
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
