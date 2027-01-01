//go:build darwin || linux

// Package session runs managed sessions: a conversation with an agent CLI that keeps
// going between turns. A session is a directory of files under the state directory,
// served by a short-lived worker process. Nothing here prints, reads os.Args or exits,
// so an entry point such as cli, an API or a dashboard can all call it.
package session

import (
	"context"
	"os"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/workspace"
)

const (
	// MaxText is the longest prompt or message, in bytes.
	MaxText = 1 << 20
	// startWait is how long Run waits for the worker to start the first turn.
	startWait = 8 * time.Second
	// resumeQuietPeriod is how long a session file must be still before we assume
	// no other process is writing to it.
	resumeQuietPeriod = 2 * time.Minute
)

// DefaultFinalizerTTL bounds a turn's finalizer when the host does not say otherwise:
// the CLI waits this long for the host to finish before the worker releases it and
// records the finalizer as expired.
const DefaultFinalizerTTL = 10 * time.Minute

// Options configures a Manager.
type Options struct {
	// StateDir holds the sessions. Empty means ~/.local/state/oneagent.
	StateDir string
	// Config supplies the machine name and the collect settings that Run uses.
	Config config.Config
	// EnvFilter tightens what a session's worker and CLIs may inherit from the process
	// that starts them. It runs after engine.AgentEnv, which always drops SENATE_,
	// SENTA_, ONEAGENT_ and CLAUDECODE, so it can only remove more. The Manager applies
	// it once at creation and records the surviving variable names, not their values, so
	// a worker started later by another process applies the same rule. Settings.Env and
	// TurnSpec.Env are merged after it and are not filtered.
	EnvFilter      func([]string) []string
	WorkspaceRules func(context.Context, string, string) (string, error)
	TaskContext    func(ctx context.Context, machine, engine, nativeID, managedID, cwd string) string
}

// Manager creates, finds and drives managed sessions.
type Manager struct {
	root string
	opts Options
	// notifyMu guards the Notify watcher: notifyCh gets its signals, notifyRunning says
	// one is watching, and notifyEvery is how often it looks.
	notifyMu      sync.Mutex
	notifyCh      chan struct{}
	notifyRunning bool
	notifyEvery   time.Duration
	// resolver caches each directory's workspace across lists: resolving one
	// can run git for a worktree, which a list that runs every few seconds
	// cannot afford per row. resolverKey is the registry it was built from, so
	// adding, renaming or removing a workspace starts a fresh cache.
	resolverMu  sync.Mutex
	resolver    *workspace.Resolver
	resolverKey string
	// metaCache keeps the last read metadata of finished sessions. A list is
	// built on every daemon wake, and most sessions never change between
	// them; the file's stat says whether the parse is still current.
	metaMu        sync.Mutex
	metaCache     map[string]metaStamp
	taskContextMu sync.RWMutex
	taskContext   func(ctx context.Context, machine, engine, nativeID, managedID, cwd string) string
}

// metaStamp is a parsed session and the metadata file stat it came from. Only a
// session that inspect would return unchanged is kept: an active one may need
// its worker recovered, which a stat cannot tell.
type metaStamp struct {
	session  Session
	info     os.FileInfo
	logInfo  os.FileInfo
	logEmpty bool
}

// NewManager prepares the state directory. A config's [bin] table is applied to the
// engine here, so a host that builds config.Config itself gets the same paths as one
// that called config.Load. A host that uses the engine or clis packages without a
// manager calls engine.SetBinOverrides once instead.
//
// A Manager created without a config leaves the engine's paths alone: most commands
// create one only to reach the state directory, and must not undo what a host set.
func NewManager(opts Options) (*Manager, error) {
	root, err := PrepareStateDir(opts)
	if err != nil {
		return nil, err
	}
	return &Manager{root: root, opts: opts, taskContext: opts.TaskContext}, nil
}

// PrepareStateDir creates and checks the state directory Options names, with the
// same privacy rules as NewManager, and applies a config's [bin] table to the
// engine. A client that only needs the directory and the daemon socket calls
// this instead of building a Manager.
func PrepareStateDir(opts Options) (string, error) {
	root, err := stateDir(opts.StateDir)
	if err != nil {
		return "", err
	}
	if opts.Config.Bin != nil {
		engine.SetBinOverrides(opts.Config.Bin)
	}
	return root, nil
}

// Root is the resolved state directory.
func (m *Manager) Root() string { return m.root }

// Config returns the manager's configured settings.
func (m *Manager) Config() config.Config { return m.opts.Config }

// SessionSettings are what every turn of a session asks for. A change applies from the
// next turn on; a CLI process that is already running keeps what it has.
type SessionSettings struct {
	// ManagedDefaults keeps a restarted oneAgent-created session distinct
	// from an adopted CLI thread. Both now have a native resume ID.
	ManagedDefaults bool    `json:"managed_defaults,omitempty"`
	Model           string  `json:"model,omitempty"`
	Effort          string  `json:"effort,omitempty"`
	SystemPrompt    string  `json:"system_prompt,omitempty"`
	WorkspaceRules  *string `json:"workspace_rules,omitempty"`
	NoTools         bool    `json:"no_tools,omitempty"`
	Interactive     bool    `json:"interactive,omitempty"`
	// UnsafeBypass is opt-in for a local CLI session. Remote commands have no such field.
	UnsafeBypass bool `json:"unsafe_bypass,omitempty"`
	// ToolTimeout gives the CLI's own tools a default timeout, where its driver knows a
	// way to set one. Zero leaves the CLI's default alone.
	ToolTimeout time.Duration `json:"tool_timeout,omitempty"`
	// Degrade lets a driver without system prompts or images approximate them instead of
	// refusing: the system prompt becomes text at the front of the first prompt, and
	// images become a list of their paths at the end.
	Degrade bool `json:"degrade,omitempty"`
	// Env is the environment every turn of the session starts with. A turn can override
	// entries of its own.
	Env map[string]string `json:"env,omitempty"`
	// Labels are the host's own metadata about the session, such as its agent ID and the
	// session's purpose. They can be changed later and selected on in a list.
	Labels map[string]string `json:"labels,omitempty"`
}

// TurnSpec is one message and what belongs to its turn alone.
type TurnSpec struct {
	PromptSuggestions bool   `json:"prompt_suggestions,omitempty"`
	Prompt            string `json:"prompt"`
	// Images are for this turn only. The driver must declare the capability.
	Images []string `json:"images,omitempty"`
	// Env overrides the session's environment for this turn. A message steered into a
	// running turn ignores it: that process is already up.
	Env map[string]string `json:"env,omitempty"`
	// Labels belong to this turn, such as the host's dispatch ID. They are saved with
	// the turn and returned by Turn, so a host that restarts can tell which turn was
	// which.
	Labels map[string]string `json:"labels,omitempty"`
	// Deadline is when this turn must stop, in this machine's clock. The worker ends the
	// turn and reports it incomplete with kind timeout; the session stays usable. Zero
	// means no deadline.
	Deadline time.Time `json:"deadline,omitzero"`
	// Finalizer names what the host must do after this turn before its CLI is let go,
	// such as "senate/compact". The worker holds the CLI and Pending returns the turn
	// until the host calls Compact or Release. Empty means no finalizer.
	Finalizer string `json:"finalizer,omitempty"`
	// FinalizerTTL bounds the wait for the host. Zero uses DefaultFinalizerTTL.
	FinalizerTTL time.Duration `json:"finalizer_ttl,omitempty"`
	// CompactPrompt is the instruction a JobCompact runs with, where its CLI
	// accepts one. A message turn leaves it empty.
	CompactPrompt string `json:"compact_prompt,omitempty"`
	// RuntimeContext carries dynamic per-turn harness context (such as task-group
	// peer session IDs) generated right before a turn runs.
	RuntimeContext string `json:"runtime_context,omitempty"`
	// WorkspaceRules overrides the session's cached workspace rules for this turn
	// when refreshed from the gateway or local cache.
	WorkspaceRules *string `json:"workspace_rules,omitempty"`
	// ServiceTier overrides Codex's configured speed for this turn.
	// Empty inherits the CLI's own configuration.
	ServiceTier string `json:"service_tier,omitempty"`
}

// SettingsChange is what a message changes about its session from its turn on. A nil
// field is left alone; a pointer to an empty value clears it.
type SettingsChange struct {
	Model        *string
	Effort       *string
	SystemPrompt *string
	// ToolTimeout sets the session's tool timeout from this turn on. A different value
	// gives the message a turn of its own, so it runs with it.
	ToolTimeout *time.Duration
	// Degrade turns approximation on for the session from this turn on.
	Degrade *bool
}

// RunParams describes a new session. Resume continues a native session as a new
// managed one. Bin is empty to use the CLI on PATH.
type RunParams struct {
	// AcceptOnLaunch returns when the first turn and its worker have been accepted.
	AcceptOnLaunch bool
	Engine         string
	CWD            string
	Resume         string
	// Fork branches Resume into a new native session instead of continuing it. The
	// original stays untouched. It needs Resume and an engine whose Capabilities.Fork
	// is true.
	Fork bool
	// ForkAt chooses where the branch starts: the conversation keeps its messages
	// through this one and drops the rest. It is a native message ID, or "N"/"turn:N"
	// for turn N of Resume, which this machine resolves from the transcript it recorded.
	// It needs Fork and an engine whose Capabilities.ForkAt is true.
	ForkAt string
	Name   string
	Bin    string
	// Workspace starts the session in a named workspace, using its path as cwd.
	Workspace string
	// CreateWorkspace registers a new workspace at CWD (or the current directory)
	// and starts the session in it.
	CreateWorkspace string
	// Worktree creates a git worktree of the workspace and starts the session there.
	Worktree string
	// Force resumes even if the native session file was just written.
	Force bool
	// Settings are what every turn of the session asks for.
	Settings SessionSettings
	// Turn is the first message and what belongs to its turn.
	Turn TurnSpec
	// Import opens the new session with another session's conversation. It cannot
	// be combined with Resume: importing starts a new native session.
	Import *ImportSpec
}

// ReadParams selects events: those after a cursor, or only the last Tail of them in the
// view, so a Tail of a chat is that many lines of chat. After and Tail cannot be combined:
// the cursor returned moves past everything, so what Tail cut could never be read.
type ReadParams struct {
	ID    string
	After int64
	Tail  int
	View  View
	// Raw skips the view and returns the stored events as they are.
	Raw bool
	// Pending is the previous page's Transcript.Pending, so a tool result on this
	// page joins its call from an earlier one.
	Pending []engine.Event
}

// SendParams is a message for a session. Change adjusts what the session asks for from
// this message on, as Set does, and then the message cannot join a running turn.
type SendParams struct {
	ID string
	// Turn is the message and what belongs to its turn.
	Turn TurnSpec
	// Change names what this message changes about the session. Nil leaves the session
	// as it is.
	Change *SettingsChange
	// QueueOnly asks for a turn of its own even when the message could join the
	// running one. A host that offers steering uses this to queue by default.
	QueueOnly bool
}

// SetParams changes the name, model or effort of the session's later turns. The
// unified effort scale is engine.Efforts.
type SetParams struct {
	Approval string
	ID       string
	Name     string
	Model    string
	Effort   string
	// Labels are merged into the session's: a value replaces the old one, and an empty
	// value removes the key. A nil map changes nothing.
	Labels map[string]string
}

// SendResult says what became of a message: steered into the running turn, queued as
// the next one, or started because no worker was running. Done means the turn had
// already finished when a retried message arrived, so nothing was queued. TurnID is the
// turn the message belongs to, which Turn reads back.
type SendResult struct {
	ID     string `json:"id"`
	Mode   string `json:"mode"`
	TurnID string `json:"turn_id,omitempty"`
}
