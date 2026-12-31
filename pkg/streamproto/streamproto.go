// Package streamproto is the wire format of the gateway's push stream. The
// gateway serves it, and gatewayclient (the daemon, a CLI, or any other Go
// client) consumes it, so a remote machine needs one protocol rather than one
// per front end.
package streamproto

import (
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/AllenXu93/oneAgent/store"
)

// MaxWatchTail is the largest initial transcript window sent over the gateway stream.
const MaxWatchTail = 4000

// The views a watch can ask for. chat and full are event projections; summary
// sends folded turns in Message.Turns, and turn sends one turn's blocks in
// Message.Turn, named by Request.TurnID.
const (
	ViewChat    = "chat"
	ViewFull    = "full"
	ViewSummary = "summary"
	ViewTurn    = "turn"
)

// Viewer requests and gateway notifications to a publishing machine.
const (
	OpList          = "list"
	OpWatch         = "watch"
	OpUnwatch       = "unwatch"
	OpTerminalOpen  = "terminal_open"
	OpCommandsReady = "commands_ready"
)

// The messages the gateway sends.
const (
	TypeSessions          = "sessions"
	TypeWorkspacesChanged = "workspaces_changed"
	TypeTranscript        = "transcript"
	TypeDrafts            = "drafts"
	TypeTurnResults       = "turn_results"
	TypeError             = "error"
)

// Request is one client command.
type Request struct {
	Op string `json:"op"` // list, watch, unwatch
	// Limit is the session list's size; zero means 200.
	Limit int `json:"limit,omitempty"`
	// AllSessions asks for the full metadata list so client-side filters can see every session.
	AllSessions bool `json:"all_sessions,omitempty"`
	// Session is machine:engine:native_id for watch and unwatch.
	Session    string `json:"session,omitempty"`
	TerminalID string `json:"terminal_id,omitempty"`
	// TurnID optionally requests the summary of a notification target outside the transcript window.
	TurnID string `json:"turn_id,omitempty"`
	// View is chat, full, summary, turn, or empty for the default view. A watch
	// keeps the view it was created with; ask again with another view to switch.
	// A turn view names its turn in TurnID.
	View string `json:"view,omitempty"`
	// After resumes a transcript from a cursor the client already holds. Zero
	// starts with a window of the newest events. The default, summary and turn
	// views always start over: they carry entries or rows rather than an
	// append-only stream.
	After int64 `json:"after,omitempty"`
	// Resume is sent without After so an older gateway safely resets the page.
	Resume *HistoryBase `json:"resume,omitempty"`
	// Checkpoint requests a server-computed raw window fingerprint for
	// readers holding a projected view (including joined tool calls).
	Checkpoint bool `json:"checkpoint,omitempty"`
	// Tail is the size of that starting window; zero means the default.
	Tail int `json:"tail,omitempty"`
	// Reset asks for a fresh window even when the watch already exists. A
	// client that reloaded the transcript over HTTP uses it so the server's
	// view of what it has sent is rebuilt alongside the client's.
	Reset  bool `json:"reset,omitempty"`
	Deltas bool `json:"deltas,omitempty"`
}

// DraftSnapshot is a replaceable view of in-progress blocks. It has no durable
// cursor and must never be saved with a transcript.
type DraftSnapshot struct {
	Events []engine.Event `json:"events"`
}

// Update replaces one already-sent transcript entry. The default view joins a
// tool result into the call that was shown before it, so a later page can
// change an entry the client already has.
type Update struct {
	Index int          `json:"index"`
	Event engine.Event `json:"event"`
}

// Message is everything the gateway sends. Type selects the fields:
// "sessions" carries Upsert, Removed, Total and Full; "transcript" carries
// Session, Status, Events, Reset, Updates and Next; "error" carries Session
// and Message.
type Message struct {
	Type    string `json:"type"`
	Session string `json:"session,omitempty"`
	Status  string `json:"status,omitempty"`
	View    string `json:"view,omitempty"`
	// Events are entries the client must add to the transcript, or the whole
	// transcript when Reset is set.
	Events []engine.Event `json:"events,omitempty"`
	// Negotiated draft frames have their own sequence, independent of Next.
	// A nonzero base carries one suffix per stream instead of Events.
	DraftSeq  uint64   `json:"draft_seq,omitempty"`
	DraftBase uint64   `json:"draft_base,omitempty"`
	Appends   []string `json:"appends,omitempty"`
	// Reset tells the client to replace its transcript with Events.
	Reset bool `json:"reset,omitempty"`
	// HasEarlier accompanies a fresh window. Older gateways omit it.
	HasEarlier *bool `json:"has_earlier,omitempty"`
	Previous   int64 `json:"previous_cursor,omitempty"`
	// Updates replace entries the client already has, by index.
	Updates []Update `json:"updates,omitempty"`
	// Turns is a summary view's folded rows. It replaces the client's rows
	// whenever Reset is set, and Events is empty.
	Turns []turnview.TurnView `json:"turns,omitempty"`
	// Turn is the blocks of the turn a turn view names. Events is empty.
	Turn *turnview.Turn `json:"turn,omitempty"`
	// Checkpoint must be retained with the exact window and view that received it.
	Checkpoint *HistoryBase `json:"checkpoint,omitempty"`
	// ResumedFrom is present only on the first reply to a verified Resume.
	ResumedFrom int64 `json:"resumed_from,omitempty"`
	// Next is the stored-event cursor Events ends at. It is what a client
	// sends back as After when it reconnects.
	Next int64 `json:"next_cursor,omitempty"`
	// Upsert replaces a session row, or adds it.
	Upsert []store.Session `json:"upsert,omitempty"`
	// Removed names rows that no longer match the list.
	Removed []string `json:"removed,omitempty"`
	// Total is how many rows matched before Limit.
	Total int `json:"total,omitempty"`
	// AllSessions distinguishes an unbounded list from an older gateway's limited view.
	AllSessions bool `json:"all_sessions,omitempty"`
	// Full marks a list that replaces the client's rows instead of patching
	// them. The first list on a connection is full, so rows removed while the
	// client was away do not linger.
	Full bool `json:"full,omitempty"`
	// Message is an error's text.
	Message    string              `json:"message,omitempty"`
	StatusCode int                 `json:"status_code,omitempty"`
	Results    []turnresult.Update `json:"results,omitempty"`
}
