//go:build darwin || linux

package daemon

import (
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

// FleetRow is one sidebar row and the key a client uses to read or control it.
// WorkspaceGroup is the server workspace the row's machine workspace belongs
// to; it is empty when no gateway is configured or the server has not seen it.
type FleetRow struct {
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
	Engine    string   `json:"engine"`
	Machine   string   `json:"machine,omitempty"`
	Dir       string   `json:"dir,omitempty"`
	Workspace string   `json:"workspace,omitempty"`
	Worktree  string   `json:"worktree,omitempty"`
	Text      string   `json:"text"`
	Images    []string `json:"images,omitempty"`
	RequestID string   `json:"request_id,omitempty"`
	Model     string   `json:"model,omitempty"`
	Effort    string   `json:"effort,omitempty"`
}

// FleetSend is one message to an existing conversation.
type FleetSend struct {
	Key       string   `json:"key"`
	Text      string   `json:"text"`
	Images    []string `json:"images,omitempty"`
	RequestID string   `json:"request_id,omitempty"`
	Model     string   `json:"model,omitempty"`
	Effort    string   `json:"effort,omitempty"`
	Queue     bool     `json:"queue,omitempty"`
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
	Name   string   `json:"name"`
	Paths  []string `json:"paths"`
	Create bool     `json:"create,omitempty"`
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
