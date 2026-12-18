// Package source supplies the desktop with real oneAgent sessions. The desktop
// reads through this interface so the interface can be replaced in tests and so
// the UI never learns where a session lives: a managed session on this machine,
// a collected one, or one on another machine.
package source

import (
	"context"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/daemonapi"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

// Source is everything the window needs from the session stores.
type Source interface {
	// List returns the sessions the sidebar shows, newest first.
	List(ctx context.Context) ([]model.Session, error)
	// Events returns one session's raw events in transcript order.
	Events(ctx context.Context, key string) ([]engine.Event, error)
	// Send adds a message to a session and returns the key whose events carry
	// the turn. A collected session is adopted as a managed one, so that key is
	// not always the key that was sent to.
	Send(ctx context.Context, req SendRequest) (SendResult, error)
	// Steer moves a message that is queued for a later turn into the turn that
	// is running now.
	Steer(ctx context.Context, key, turnID string) (SendResult, error)
	// RemoveQueued takes a message that is still waiting behind the running
	// turn out of the queue. The window uses it to edit or delete the message.
	RemoveQueued(ctx context.Context, key, turnID string) error
	// CancelTurn ends the turn that is running now. Messages queued behind it
	// stay queued and run next; the session stays usable.
	CancelTurn(ctx context.Context, key, turnID string) error
	// Fork branches a session into a new managed one and starts it with prompt.
	// The source resolves the selected boundary against its canonical transcript.
	// The source session is left untouched.
	Fork(ctx context.Context, key string, at engine.ForkTarget, prompt string) (SendResult, error)
	// Attach opens a terminal window running the session's own CLI attached to
	// its native session, so the user can take over the conversation there.
	Attach(ctx context.Context, key string) error
	AttachCommand(ctx context.Context, key string) (AttachCommand, error)
	// Rename changes a session's title. A managed session keeps the name;
	// a collected one is renamed in the desktop's own preferences.
	Rename(ctx context.Context, key, name string) error
	// SetArchived hides or shows a session through the CLI's own stores, so
	// the answer holds outside this window too.
	SetArchived(ctx context.Context, key string, archived bool) error
	// SetPinned keeps a session at the top of its sidebar group.
	SetPinned(ctx context.Context, key string, pinned bool) error
	// SetFollowed keeps a session in the 关注 view even when it is no longer
	// recently active.
	SetFollowed(ctx context.Context, key string, followed bool) error
	// MarkRead records the read timestamp for each session key.
	MarkRead(ctx context.Context, marks map[string]time.Time) error
	// Theme is the window's chosen color palette, empty for the default. It
	// belongs to the window rather than to any session.
	Theme(ctx context.Context) string
	// SetTheme remembers a color palette for the next launch.
	SetTheme(ctx context.Context, name string) error
	// Engines lists the agent CLIs installed on this machine, with the models
	// and reasoning efforts each one accepts. The new-conversation window
	// offers them before any session exists.
	Engines(ctx context.Context) ([]EngineInfo, error)
	// EnginesFor lists the installed agent CLIs a machine reported. An empty
	// machine means this one; another machine's catalog comes through the
	// gateway.
	EnginesFor(ctx context.Context, machine string) ([]EngineInfo, error)
	// Agents lists every agent CLI a machine knows about, including ones it
	// does not have installed. It is the settings view's catalog.
	Agents(ctx context.Context, machine string) ([]EngineInfo, error)
	AgentDefaults(machine, agent string) AgentDefaults
	SetAgentDefaults(machine, agent string, defaults AgentDefaults) error
	// Machines lists this machine and the other machines the gateway reports.
	Machines(ctx context.Context) ([]model.Machine, error)
	// Usage returns token totals over a time window, from every machine the
	// daemon can reach.
	Usage(ctx context.Context, opts UsageOptions) ([]model.UsageRow, error)
	// CachedEngines is the last Engines answer, read from disk. It is empty
	// on a first launch; otherwise the window can offer agents at once while
	// Engines probes the CLIs again.
	CachedEngines() []EngineInfo
	// NewSession starts a managed session with its first message, in dir or
	// in a registered workspace, and returns the key that carries it.
	NewSession(ctx context.Context, req NewSessionRequest) (SendResult, error)
	// Workspaces returns this machine's registered workspaces.
	Workspaces(ctx context.Context) ([]Workspace, error)
	// CreateWorkspace registers path as a named workspace.
	CreateWorkspace(ctx context.Context, name, path string) error
	SaveWorkspaceDirectories(ctx context.Context, req daemonapi.FleetWorkspaceDirectories) error
	// RenameWorkspace changes a workspace's name.
	RenameWorkspace(ctx context.Context, oldName, newName string) error
	// RemoveWorkspace unregisters a workspace; its sessions stay.
	RemoveWorkspace(ctx context.Context, name string) error
	// WorkspaceGroups returns the server's workspaces, each with the machine
	// workspaces merged into it. It needs a gateway.
	WorkspaceGroups(ctx context.Context) ([]WorkspaceGroup, error)
	SetWorkspaceMapping(ctx context.Context, req store.WorkspaceMapping) error
	// MergeWorkspaces puts several server workspaces under one. The server
	// refuses workspaces that do not share a git address.
	MergeWorkspaces(ctx context.Context, ids []string, name string) (WorkspaceGroup, error)
	// Refresh collects this machine's CLI files into the local store. It is a
	// no-op for sources with nothing to collect.
	Refresh(ctx context.Context)
	// Status describes where the data comes from, for the sidebar footer.
	Status() string
	// Close releases the stores.
	Close()
}

// SendRequest is one message from the composer. Model and Effort are empty
// when the user did not change them.
type SendRequest struct {
	Key         string
	Text        string
	Model       string
	Effort      string
	ServiceTier string
	// RequestID retains the identity of a message across retries.
	RequestID string
	// Images are local image paths that belong to this turn only.
	Images []string
	// Queue asks for a turn of its own when one is already running, rather
	// than joining it. The window offers steering the queued message after.
	Queue bool
}

// Workspace is one named directory registered on this machine. ID is the
// workspace's identity across machines, so two directories that are the same
// workspace group together. GroupID is the server workspace it was merged
// into, when a gateway is reachable; rows group by that when it is set.
type Workspace struct {
	ID            string
	Name          string
	Path          string
	Paths         []string
	GroupID       string
	SourceProject string
	Pinned        bool
	Position      int
}

// WorkspaceOrganizer is the optional part of a Source that supports workspace
// pinning, manual reordering, native project conversion, and per-session
// explicit workspace overrides.
type WorkspaceOrganizer interface {
	SetWorkspacePinned(ctx context.Context, name string, pinned bool) error
	MoveWorkspace(ctx context.Context, name string, delta int) error
	ConvertProjectToWorkspace(ctx context.Context, engineName, projectID, name, fallbackPath string) (Workspace, error)
	SetSessionWorkspaceOverride(ctx context.Context, key, workspaceID string) error
}

func (w Workspace) Directories() []string {
	if len(w.Paths) > 0 {
		return w.Paths
	}
	return []string{w.Path}
}

// WorkspaceGroup is a server-side workspace: its own ID, and the machine
// workspaces merged into it.
type WorkspaceGroup = store.WorkspaceGroup

// RemoteSettings is the daemon's gateway client configuration. The token is
// reported as set or not, never as a value.
type RemoteSettings = daemonapi.RemoteSettings

// RemoteSettingsChange is the settings page's save. An empty Token keeps the
// stored one.
type RemoteSettingsChange = daemonapi.RemoteSettingsChange

// RemoteConfigurer is the part of a source that can read and change the
// daemon's remote mode. It is optional so a source with no daemon behind it
// needs no implementation.
type RemoteConfigurer interface {
	RemoteSettings(ctx context.Context) (RemoteSettings, error)
	SetRemoteSettings(ctx context.Context, p RemoteSettingsChange) (RemoteSettings, error)
}

// UsageOptions narrows a usage report.
type UsageOptions struct {
	From   time.Time
	To     time.Time
	Engine string
}

// SendResult names the session that now carries the turn and how the message
// was accepted: started, queued or steered on this machine, or a remote
// command's receipt.
type SendResult struct {
	Key    string
	Mode   string
	TurnID string
	// ManagedID is the managed session the source started, when it knows it
	// before the list does. The new-chat window uses it to find the row after
	// a remote start, whose native ID may still be unknown.
	ManagedID string
}

// AgentQuota is what an agent's CLI reports about the account's subscription:
// the plan and how much of each quota window is used. A CLI that cannot report
// it has Supported false, and one that failed carries the reason in Error.
type AgentQuota struct {
	Engine    string
	Supported bool
	Plan      string
	Windows   []engine.UsageWindow
	Error     string
}

// AgentDefaults is the desktop's saved choice for one machine and agent.
type AgentDefaults struct {
	Model       string `json:"model,omitempty"`
	Effort      string `json:"effort,omitempty"`
	ServiceTier string `json:"service_tier,omitempty"`
}

// EngineInfo is one agent CLI and what it can start with. Models and Efforts
// are empty when the CLI did not say, leaving the CLI's own default in charge.
type EngineInfo struct {
	Skills       []store.Skill
	ID           string
	Name         string
	Installed    bool
	Version      string
	Path         string
	Models       []string
	DefaultModel string
	Efforts      []string
	FastModels   []string
}

// NewSessionRequest is the new-conversation window's first message, with the
// directory or workspace and the choices the user made. Model and Effort are
// empty for the CLI's default.
type NewSessionRequest struct {
	Engine    string
	Machine   string // empty or this machine runs it locally; another machine through the gateway
	Dir       string
	Workspace string
	// CreateWorkspace registers Dir as a workspace on the machine that runs
	// the session, then starts there. It is how a workspace is added to a
	// remote machine without leaving this window.
	CreateWorkspace string
	Worktree        string
	Text            string
	Images          []string
	Model           string
	Effort          string
	ServiceTier     string
	RequestID       string
}

// failed is a Source whose stores could not be opened. The window renders the
// error instead of exiting, so a missing database is visible.
type failed struct{ err error }

// Failed returns a Source that reports err from every call.
func Failed(err error) Source { return failed{err: err} }

func (f failed) List(context.Context) ([]model.Session, error) { return nil, f.err }
func (f failed) Events(context.Context, string) ([]engine.Event, error) {
	return nil, f.err
}
func (f failed) Send(context.Context, SendRequest) (SendResult, error) {
	return SendResult{}, f.err
}
func (f failed) Steer(context.Context, string, string) (SendResult, error) {
	return SendResult{}, f.err
}
func (f failed) RemoveQueued(context.Context, string, string) error { return f.err }
func (f failed) CancelTurn(context.Context, string, string) error   { return f.err }
func (f failed) Fork(context.Context, string, engine.ForkTarget, string) (SendResult, error) {
	return SendResult{}, f.err
}
func (f failed) Attach(context.Context, string) error { return f.err }
func (f failed) AttachCommand(context.Context, string) (AttachCommand, error) {
	return AttachCommand{}, f.err
}
func (f failed) Rename(context.Context, string, string) error { return f.err }
func (f failed) SetArchived(context.Context, string, bool) error {
	return f.err
}
func (f failed) SetPinned(context.Context, string, bool) error { return f.err }
func (f failed) SetFollowed(context.Context, string, bool) error {
	return f.err
}
func (f failed) MarkRead(context.Context, map[string]time.Time) error {
	return f.err
}
func (f failed) Theme(context.Context) string           { return "" }
func (f failed) SetTheme(context.Context, string) error { return f.err }
func (f failed) CachedEngines() []EngineInfo            { return nil }

func (f failed) EnginesFor(context.Context, string) ([]EngineInfo, error) {
	return nil, f.err
}
func (f failed) Engines(context.Context) ([]EngineInfo, error) {
	return nil, f.err
}
func (f failed) Agents(context.Context, string) ([]EngineInfo, error) {
	return nil, f.err
}
func (f failed) Machines(context.Context) ([]model.Machine, error) {
	return nil, f.err
}
func (f failed) Usage(context.Context, UsageOptions) ([]model.UsageRow, error) {
	return nil, f.err
}
func (f failed) NewSession(context.Context, NewSessionRequest) (SendResult, error) {
	return SendResult{}, f.err
}
func (f failed) Workspaces(context.Context) ([]Workspace, error) {
	return nil, f.err
}
func (f failed) CreateWorkspace(context.Context, string, string) error { return f.err }
func (f failed) SaveWorkspaceDirectories(context.Context, daemonapi.FleetWorkspaceDirectories) error {
	return f.err
}
func (f failed) RenameWorkspace(context.Context, string, string) error { return f.err }
func (f failed) RemoveWorkspace(context.Context, string) error         { return f.err }
func (f failed) WorkspaceGroups(context.Context) ([]WorkspaceGroup, error) {
	return nil, f.err
}
func (f failed) SetWorkspaceMapping(context.Context, store.WorkspaceMapping) error {
	return f.err
}
func (f failed) MergeWorkspaces(context.Context, []string, string) (WorkspaceGroup, error) {
	return WorkspaceGroup{}, f.err
}
func (f failed) Refresh(context.Context) {}
func (f failed) Status() string          { return "无法读取数据: " + f.err.Error() }
func (f failed) Close()                  {}

func (f failed) AgentDefaults(string, string) AgentDefaults           { return AgentDefaults{} }
func (f failed) SetAgentDefaults(string, string, AgentDefaults) error { return f.err }
