//go:build darwin || linux

// Package daemonapi is the contract between a oneAgent daemon and its clients: the
// request and response bodies of the socket API, the gateway forwarders and the
// desktop and mobile windows. The types carry the JSON tags that define the wire
// format, and depend on nothing above the data contracts.
//
// The daemon package aliases these types, so an existing importer keeps compiling.
// New clients should import this package directly.
package daemonapi

import (
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/AllenXu93/oneAgent/pkg/streamproto"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// AgyCopyPrefix marks a transcript-copy boundary, followed by the stable
// oneAgent MessageID of the selected assistant reply.
const AgyCopyPrefix = store.AgyCopyPrefix

// ConversationCursorBase distinguishes the unified cursor from older byte and
// collected-row cursors. The resulting numbers also fit in JSON clients' exact
// integer range.
const ConversationCursorBase int64 = 1 << 51

// The feed sources a window composes. Local rows come from this machine's
// stores; remote rows come from the gateway through the daemon. They are sent
// as two streams so each window can decide for itself what to show.
const (
	FleetSourceLocal  = "local"
	FleetSourceRemote = "remote"
)

type ConversationRead struct {
	ID     string       `json:"id"`
	Before int64        `json:"before,omitempty"`
	After  int64        `json:"after,omitempty"`
	Tail   int          `json:"tail,omitempty"`
	View   session.View `json:"view,omitempty"`
	Raw    bool         `json:"raw,omitempty"`
	// Published lets a desktop summary use the same durable journal as its live follow.
	Published bool `json:"published,omitempty"`
	// IncludeReplies requests an ordered conversation with unabridged messages.
	IncludeReplies bool `json:"include_replies,omitempty"`
	// TurnKey names the turn a ViewTurn read returns. It accepts the summary's
	// Key ("id:<turn id>"), the turn's own ID, or the same ID with the prefix.
	TurnKey string         `json:"turn_key,omitempty"`
	Pending []engine.Event `json:"pending,omitempty"`
}

type ConversationFollow struct {
	ConversationRead
	LatestTurn bool   `json:"latest_turn,omitempty"`
	UntilIdle  bool   `json:"until_idle,omitempty"`
	TurnID     string `json:"turn_id,omitempty"`
	Deltas     bool   `json:"deltas,omitempty"`
}

type ConversationUpdate struct {
	Results []turnresult.Update `json:"results,omitempty"`
	store.Transcript
	// Reset tells the client to replace its transcript with Events instead of
	// appending them. A remote follow uses it when the gateway rebuilds a
	// window, so the client never merges an old history with a new one.
	Reset bool `json:"reset,omitempty"`
	// Settled says the local follow reconciled this terminal status with its events.
	Settled bool                       `json:"settled,omitempty"`
	Drafts  *streamproto.DraftSnapshot `json:"drafts,omitempty"`
	Revoked bool                       `json:"revoked,omitempty"`
	Done    bool                       `json:"done,omitempty"`
	Error   string                     `json:"error,omitempty"`
}

// FleetRow is one sidebar row and the key a client uses to read or control it.
// WorkspaceGroup is the server workspace the row's machine workspace belongs
// to; it is empty when no gateway is configured or the server has not seen it.
type FleetRow struct {
	ReviewRevision   string `json:"review_revision,omitempty"`
	ReviewStatus     string `json:"review_status,omitempty"`
	Key              string `json:"key"`
	WorkspaceGroup   string `json:"workspace_group,omitempty"`
	WorkspaceGroupID string `json:"workspace_group_id,omitempty"`
	store.Session
}

// FleetList is one complete list. Status is the sidebar's source line and
// RemoteError explains why other machines are missing, if they are.
type FleetList struct {
	Rows        []FleetRow `json:"rows"`
	Status      string     `json:"status"`
	RemoteError string     `json:"remote_error,omitempty"`
}

// FleetEngine is one agent CLI and what it can start with. Installed is false
// for a known CLI the machine does not have, which the settings view lists but
// the new-conversation picker does not.
type FleetEngine struct {
	Skills       []store.Skill `json:"skills"`
	ID           string        `json:"id"`
	Name         string        `json:"name"`
	Installed    bool          `json:"installed"`
	Version      string        `json:"version,omitempty"`
	Path         string        `json:"path,omitempty"`
	Models       []string      `json:"models,omitempty"`
	DefaultModel string        `json:"default_model,omitempty"`
	Efforts      []string      `json:"efforts,omitempty"`
	FastModels   []string      `json:"fast_models,omitempty"`
}

// FleetMachine is one machine a client can see: this one or another the gateway
// reports, with the sessions it holds.
type FleetMachine struct {
	Name     string    `json:"name"`
	Local    bool      `json:"local"`
	Online   bool      `json:"online"`
	Sessions int       `json:"sessions"`
	Updated  time.Time `json:"updated,omitempty"`
	LastSeen time.Time `json:"last_seen,omitzero"`
}

// FleetNewSession is the first message of a new conversation. Machine empty
// or equal to this machine's name starts it locally.
type FleetNewSession struct {
	PromptSuggestions bool `json:"prompt_suggestions,omitempty"`

	Interactive bool   `json:"interactive,omitempty"`
	Engine      string `json:"engine"`
	Machine     string `json:"machine,omitempty"`
	Dir         string `json:"dir,omitempty"`
	Workspace   string `json:"workspace,omitempty"`
	// CreateWorkspace registers Dir as a workspace of this name on the machine
	// that runs the session, and starts there.
	CreateWorkspace string   `json:"create_workspace,omitempty"`
	Worktree        string   `json:"worktree,omitempty"`
	Text            string   `json:"text"`
	Images          []string `json:"images,omitempty"`
	RequestID       string   `json:"request_id,omitempty"`
	Model           string   `json:"model,omitempty"`
	Effort          string   `json:"effort,omitempty"`
	ServiceTier     string   `json:"service_tier,omitempty"`
}

// FleetSend is one message to an existing conversation.
type FleetSend struct {
	PromptSuggestions bool `json:"prompt_suggestions,omitempty"`

	Key         string   `json:"key"`
	Text        string   `json:"text"`
	Images      []string `json:"images,omitempty"`
	RequestID   string   `json:"request_id,omitempty"`
	Model       string   `json:"model,omitempty"`
	Effort      string   `json:"effort,omitempty"`
	ServiceTier string   `json:"service_tier,omitempty"`
	Queue       bool     `json:"queue,omitempty"`
}

// FleetSendResult names the key that now carries the turn and how it was
// accepted. Kind tells a client whether the key is managed, collected or
// remote, so its own per-key preferences follow an adoption.
type FleetSendResult struct {
	Key       string `json:"key"`
	Mode      string `json:"mode,omitempty"`
	TurnID    string `json:"turn_id,omitempty"`
	ManagedID string `json:"managed_id,omitempty"`
	Kind      string `json:"kind,omitempty"`
}

// FleetSendReceipt asks how a send with a request ID ended.
type FleetSendReceipt struct {
	Key       string `json:"key"`
	RequestID string `json:"request_id"`
}

// FleetEventKey names one collected conversation for the last-event lookup.
type FleetEventKey struct {
	Engine   string `json:"engine"`
	NativeID string `json:"native_id"`
}

// FleetEventTime is one answer from that lookup.
type FleetEventTime struct {
	Engine   string    `json:"engine"`
	NativeID string    `json:"native_id"`
	At       time.Time `json:"at"`
}

// FleetAttach is what a window needs to open a terminal on a local session.
type FleetAttach struct {
	Engine   string `json:"engine"`
	NativeID string `json:"native_id"`
	Binary   string `json:"binary,omitempty"`
	CWD      string `json:"cwd"`
}

// FleetWorkspace is one named directory registered on this machine. ID is its
// cross-machine identity, shared by the same workspace's directories elsewhere.
// GroupID is the server workspace it belongs to, when a gateway is reachable.
type FleetWorkspace struct {
	ID            string   `json:"id,omitempty"`
	Name          string   `json:"name"`
	Path          string   `json:"path"`
	Paths         []string `json:"paths,omitempty"`
	GroupID       string   `json:"group_id,omitempty"`
	SourceProject string   `json:"source_project,omitempty"`
	Pinned        bool     `json:"pinned,omitempty"`
	Position      int      `json:"position,omitempty"`
}

type FleetWorkspaceDirectories struct {
	Name          string   `json:"name"`
	Paths         []string `json:"paths"`
	Create        bool     `json:"create,omitempty"`
	CreateMissing bool     `json:"create_missing,omitempty"`
	// Machine names another machine whose workspace should change. Empty means
	// this machine, which is the local registry the other fields already edit.
	Machine string `json:"machine,omitempty"`
}

// FleetQuota is what an agent's CLI reports about the account's subscription:
// the plan and how much of each quota window is used. A CLI that cannot report
// it has Supported false, and one that failed carries the reason in Error.
type FleetQuota struct {
	Engine    string               `json:"engine"`
	Supported bool                 `json:"supported"`
	Plan      string               `json:"plan,omitempty"`
	Windows   []engine.UsageWindow `json:"windows,omitempty"`
	Error     string               `json:"error,omitempty"`
}

// FleetFeedMessage is one push of a feed. A full message replaces the source's
// rows, which is what every connection gets first and what a reconnected
// window needs. A later message names the rows that changed and the keys that
// no longer match. Status is the feed's line for the window's footer and Error
// says why the source is missing rows.
type FleetFeedMessage struct {
	Source           string     `json:"source"`
	Full             bool       `json:"full,omitempty"`
	Rows             []FleetRow `json:"rows,omitempty"`
	Upsert           []FleetRow `json:"upsert,omitempty"`
	Removed          []string   `json:"removed,omitempty"`
	Status           string     `json:"status,omitempty"`
	Error            string     `json:"error,omitempty"`
	InventoryChanged bool       `json:"inventory_changed,omitempty"`
}

type FleetApproval struct {
	Key    string               `json:"key"`
	Change store.ApprovalChange `json:"change"`
}

// FleetActionReply answers an agent's approval or clarification request.
type FleetActionReply struct {
	Key      string             `json:"key"`
	TurnID   string             `json:"turn_id"`
	ActionID string             `json:"action_id"`
	Answer   engine.ActionReply `json:"answer"`
}

// ReviewTarget pins the selection the desktop showed when review was requested.
type ReviewTarget struct {
	ManagedID string `json:"managed_id,omitempty"`
	NativeID  string `json:"native_id,omitempty"`
	CWD       string `json:"cwd,omitempty"`
}

type ReviewAction struct {
	SourceTarget   *ReviewTarget   `json:"source_target,omitempty"`
	ReviewerTarget *ReviewTarget   `json:"reviewer_target,omitempty"`
	ReviewerKey    string          `json:"reviewer_key,omitempty"`
	Action         string          `json:"action"`
	Key            string          `json:"key,omitempty"`
	ID             string          `json:"id,omitempty"`
	After          string          `json:"after,omitempty"`
	Request        handoff.Request `json:"request,omitempty"`
}

// ReviewEvent addresses one side of a managed turn. The transcript remains
// the sole source of message content.
type ReviewEvent struct {
	At        time.Time `json:"at"`
	Kind      string    `json:"kind"`
	ManagedID string    `json:"managed_id"`
	TurnID    string    `json:"turn_id"`
	Reply     bool      `json:"reply,omitempty"`
	Reason    string    `json:"reason,omitempty"`
}

type ReviewResult struct {
	Timeline    []ReviewEvent        `json:"timeline,omitempty"`
	LoopStarted bool                 `json:"loop_started,omitempty"`
	LoopStatus  string               `json:"loop_status,omitempty"`
	Scope       *handoff.ReviewScope `json:"scope,omitempty"`
	Record      *handoff.Record      `json:"record,omitempty"`
	Feed        *handoff.Feed        `json:"feed,omitempty"`
}

type WorkspaceRulesAction struct {
	// PreviewID is separate from ID so an older daemon cannot accidentally
	// initialize a group's rules by opening the editor for a preview.
	PreviewID string                         `json:"preview_id,omitempty"`
	ID        string                         `json:"id"`
	Save      *handoff.WorkspaceRulesVersion `json:"save,omitempty"`
}

type SessionListen struct {
	Target   string `json:"target"`
	Listener string `json:"listener"`
}

// SessionWatch tracks the last queued turn at registration, or the current
// turn if none is queued. Later unrelated turns do not delay its notification.
type SessionWatch struct {
	SessionListen
	TurnID string `json:"turn_id,omitempty"`
}

// RemoteSettings is the gateway client configuration as a window reads it. The
// token itself is never handed out, only whether one is stored, so the settings
// page can say it is set without putting the secret back on screen.
type RemoteSettings struct {
	Enabled   bool   `json:"enabled"`
	URL       string `json:"url"`
	TokenSet  bool   `json:"token_set"`
	CA        string `json:"ca"`
	Connected bool   `json:"connected"`
	Error     string `json:"error,omitempty"`
}

// RemoteSettingsChange is the settings page's save. An empty Token keeps the
// stored one, so a page that never received the secret can still change the
// other fields.
type RemoteSettingsChange struct {
	Enabled bool   `json:"enabled"`
	URL     string `json:"url"`
	Token   string `json:"token"`
	CA      string `json:"ca"`
}

type BTWRequest struct {
	Key      string `json:"key"`
	Question string `json:"question"`
}

type BTWTurnRequest struct {
	BTWRequest
	Stream   bool   `json:"stream,omitempty"`
	BranchID string `json:"branch_id,omitempty"`
}

type BTWTurnResult struct {
	BranchID string        `json:"branch_id,omitempty"`
	Answer   string        `json:"answer,omitempty"`
	Event    *engine.Event `json:"event,omitempty"`
	Error    string        `json:"error,omitempty"`
}

type ForkRequest struct {
	Key    string            `json:"key"`
	Target engine.ForkTarget `json:"target"`
	Prompt string            `json:"prompt"`
}
