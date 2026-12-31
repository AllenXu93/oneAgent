// Package model holds the values the desktop renders. It is deliberately
// free of UI and storage code: data sources fill these values, and the view
// only reads them.
package model

import (
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
)

// Session is one row of the session tree.
type Session struct {
	ReviewStatus      string `json:"review_status,omitempty"`
	ReviewRevision    string `json:"review_revision,omitempty"`
	Key               string `json:"key"`
	ManagedID         string `json:"managed_id,omitempty"`
	NativeID          string `json:"native_id,omitempty"`
	BTW               bool   `json:"btw,omitempty"`
	ParentThreadID    string `json:"parent_thread_id,omitempty"`
	AgentPath         string `json:"agent_path,omitempty"`
	ProjectID         string `json:"project_id,omitempty"`
	ProjectName       string `json:"project_name,omitempty"`
	ProjectPath       string `json:"project_path,omitempty"`
	IsWorktree        bool   `json:"is_worktree,omitempty"`
	Address           string `json:"address,omitempty"`
	Engine            string `json:"engine"`
	Title             string `json:"title"`
	SharedTitle       bool   `json:"-"`
	CWD               string `json:"cwd"`
	Workspace         string `json:"workspace,omitempty"`
	WorkspaceID       string `json:"workspace_id,omitempty"`
	WorkspaceOverride string `json:"workspace_override,omitempty"`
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

// CompareSessionActivity orders sessions newest first, with the shared ref
// breaking ties at the millisecond precision the phone can display.
func CompareSessionActivity(a, b Session) int {
	if order := b.Updated.Truncate(time.Millisecond).Compare(a.Updated.Truncate(time.Millisecond)); order != 0 {
		return order
	}
	return strings.Compare(a.Address, b.Address)
}

// CostSummary is a session's or a turn's token and money roll-up.
type CostSummary = turnview.CostSummary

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
type ModelUsage = turnview.ModelUsage

// Detail is one session's structured conversation.
type Detail struct {
	Context   engine.ContextSnapshot `json:"-"`
	ContextAt time.Time              `json:"-"`
	Actions   []engine.PendingAction `json:"-"`
	Session   Session                `json:"session"`
	Turns     []*Turn                `json:"turns"`
	Cost      CostSummary            `json:"cost"`
	// CostPartial says Cost covers only the pages read so far: older calls
	// are still being read, so the price can only grow.
	CostPartial bool `json:"-"`
	// TotalTurns is the session's turn count once the whole transcript is
	// known; zero while only the loaded pages are counted.
	TotalTurns int `json:"-"`
	// LoadedThrough is independent of sidebar status and read marks.
	LoadedThrough time.Time `json:"-"`
}

// Turn, Block, Tool and Watch are the folding model shared with the daemon.
// They are aliases so the view keeps one type and turnview stays the single
// implementation of how a transcript becomes turns.
type (
	Turn  = turnview.Turn
	Block = turnview.Block
	Tool  = turnview.Tool
	Watch = turnview.Watch
)

// Block kinds.
const (
	BlockUser       = turnview.BlockUser
	BlockAssistant  = turnview.BlockAssistant
	BlockThinking   = turnview.BlockThinking
	BlockTool       = turnview.BlockTool
	BlockNotice     = turnview.BlockNotice
	BlockCompact    = turnview.BlockCompact
	BlockWatch      = turnview.BlockWatch
	BlockWriterWait = turnview.BlockWriterWait
	BlockError      = turnview.BlockError
)

// Tool kinds, matching engine.ToolKind.
const (
	ToolShell  = turnview.ToolShell
	ToolRead   = turnview.ToolRead
	ToolWrite  = turnview.ToolWrite
	ToolEdit   = turnview.ToolEdit
	ToolSearch = turnview.ToolSearch
	ToolWeb    = turnview.ToolWeb
	ToolTask   = turnview.ToolTask
	ToolOther  = turnview.ToolOther
)
