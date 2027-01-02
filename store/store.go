// Package store defines the data a daemon reports and a CLI queries. It has no
// database dependency: store/postgres is one implementation, and a host can have
// its own.
package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/pullreview"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
)

// OfflineAfter is how long a machine may go without a heartbeat.
const OfflineAfter = time.Minute

// Ref names a session across machines, written machine:engine:native_id.
type Ref struct {
	Machine  string `json:"machine"`
	Engine   string `json:"engine"`
	NativeID string `json:"native_id"`
}

func (r Ref) String() string { return r.Machine + ":" + r.Engine + ":" + r.NativeID }

// ParseRef splits from the right, since a machine name may hold a colon.
func ParseRef(text string) (Ref, error) {
	last := strings.LastIndex(text, ":")
	if last > 0 {
		middle := strings.LastIndex(text[:last], ":")
		if middle > 0 && last < len(text)-1 && middle < last-1 {
			return Ref{Machine: text[:middle], Engine: text[middle+1 : last], NativeID: text[last+1:]}, nil
		}
	}
	return Ref{}, fmt.Errorf("a remote session is machine:engine:native_id, got %q", text)
}

// ActiveWindow is how recently a session file must have changed for an unfinished
// conversation to count as working.
const ActiveWindow = 10 * time.Minute

// Status words of a collected session.
const (
	StatusInProgress = "in_progress"
	StatusIncomplete = "incomplete"
	StatusCompleted  = "completed"
	StatusFailed     = "failed"
	// StatusHeld is a managed turn whose result is out while its CLI waits for the
	// host to finish the turn's finalizer.
	StatusHeld = "held"
)

// ReasonInputRequired is the IncompleteReason of a session waiting for an answer.
const ReasonInputRequired = "input_required"

// ReasonApprovalRequired identifies a live turn paused for authorization.
const ReasonApprovalRequired = "approval_required"

// ReasonTimeout is the IncompleteReason of a managed turn that reached the deadline its
// host gave it. The session itself stays usable.
const ReasonTimeout = "timeout"

// ReasonBusy is the IncompleteReason of a turn that could not start because another
// process holds the conversation's writer. The session itself stays usable.
const ReasonBusy = "busy"

// ReasonInterrupted marks a turn that ended early and whose session can continue.
const ReasonInterrupted = engine.ErrorKindInterrupted

// CollectedStatus is the status of a session that oneagent does not run, from the state
// its CLI's driver read from the file and how long ago the file changed. An open
// conversation is in progress only while the file is fresh, so in_progress and
// incomplete are inferences about someone else's process, not facts.
func CollectedStatus(state string, updated, now time.Time) string {
	switch state {
	case engine.StateAsking:
		return StatusIncomplete
	case engine.StateFailed:
		return StatusFailed
	case engine.StateRunning:
		// A source outside the file is watching the turn, so its age says nothing.
		return StatusInProgress
	case engine.StateOpen:
		if now.Sub(updated) <= ActiveWindow {
			return StatusInProgress
		}
		return StatusIncomplete
	}
	// Done, or a file that shows nothing to the contrary.
	return StatusCompleted
}

// CollectedReason says why a collected session is incomplete: it is waiting for an
// answer, or it stopped without an end. Empty for any other status.
func CollectedReason(state string, updated, now time.Time) string {
	switch state {
	case engine.StateAsking:
		return ReasonInputRequired
	case engine.StateOpen:
		if now.Sub(updated) > ActiveWindow {
			return ReasonInterrupted
		}
	}
	return ""
}

// NormalizeStatus maps a status stored by an earlier version to today's word.
// Whoever reads a stored status passes it through here.
func NormalizeStatus(status string) string {
	switch status {
	case "idle", "done":
		return StatusCompleted
	case "working", "starting":
		return StatusInProgress
	case "stopped":
		return "cancelled"
	case "waiting", "interrupted", "blocked":
		return StatusIncomplete
	}
	return status
}

// StoredWords lists every word a status can be stored as, today's and earlier versions'.
// It is NormalizeStatus the other way round, for a query that filters stored rows.
func StoredWords(status string) []string {
	switch status {
	case StatusCompleted:
		return []string{status, "idle", "done"}
	case StatusInProgress:
		return []string{status, "working", "starting"}
	case StatusIncomplete:
		return []string{status, "waiting", "interrupted", "blocked"}
	case "cancelled":
		return []string{status, "stopped"}
	}
	return []string{status}
}

// Session is a session row. Status is the managed status when oneagent runs the
// session, otherwise CollectedStatus of State. A row written to a Sink carries only
// the managed status, so the reader works out the other from the file's age.
type Session struct {
	Ref
	Address string `json:"address"`
	CWD     string `json:"cwd"`
	// Parent names the session this one is part of, when its file is a piece of a
	// session rather than a session of its own, such as a subagent's transcript.
	// Such a session is stored and uploaded for its usage, but listed nowhere.
	Parent string `json:"parent,omitempty"`
	// ParentThreadID and AgentPath identify a child thread shown under its parent.
	// Unlike Parent, they never hide a transcript fragment from the store.
	ParentThreadID string `json:"parent_thread_id,omitempty"`
	AgentPath      string `json:"agent_path,omitempty"`
	// Project is the native client's project association, independent of the
	// execution directory and oneagent's workspace registry.
	ProjectID   string `json:"project_id,omitempty"`
	ProjectName string `json:"project_name,omitempty"`
	ProjectPath string `json:"project_path,omitempty"`
	IsWorktree  bool   `json:"is_worktree,omitempty"`
	// Workspace is the named workspace the session belongs to, when one holds its cwd.
	// The machine that collected the session records the name it knew.
	Workspace string `json:"workspace,omitempty"`
	// WorkspaceID is the same workspace's identity across machines: a repository
	// remote or a name, not a local path. See the workspace package.
	WorkspaceID string `json:"workspace_id,omitempty"`
	// WorkspaceOverride records an explicit user assignment: "" (automatic),
	// "none" (explicitly removed from any workspace), or a workspace ID.
	WorkspaceOverride string `json:"workspace_override,omitempty"`
	Title             string `json:"title,omitempty"`
	// CustomTitle is the user-chosen name on the owning machine.
	CustomTitle   string `json:"custom_title,omitempty"`
	OriginalTitle string `json:"original_title,omitempty"`
	// TitleSynced goes on uploads that carry the owner's current title, including a reset.
	TitleSynced bool       `json:"title_synced,omitempty"`
	Started     *time.Time `json:"started_at,omitempty"`
	Updated     time.Time  `json:"updated_at"`
	// Activity carries the latest event time known by the uploader.
	Activity time.Time `json:"activity_at,omitzero"`
	// Model and Effort are the latest the session's file shows, or, for a session
	// oneagent runs, the setting it asks for. A gateway may resolve a model alias
	// to a different name on every call, so the file's name is not a stable label.
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
	// ManagedID is set when oneagent runs the session.
	ManagedID      string `json:"managed_id,omitempty"`
	ConversationID string `json:"conversation_id,omitempty"`
	// State is what the driver read from the file; see engine.SessionMeta.
	State  string `json:"state,omitempty"`
	Status string `json:"status"`
	// IncompleteReason says why an incomplete session stopped short, such as
	// "input_required" or "interrupted". For in_progress rows it can also
	// describe a pending interaction without changing the worker lifecycle.
	IncompleteReason string `json:"incomplete_reason,omitempty"`
	// Owner names the host that keeps this session's content itself, such as "senate".
	// A Sink gets the row and no events for an owned session.
	Owner string `json:"owner,omitempty"`
	// Archived keeps the session out of the lists until it is asked for by name. The
	// session and its events are kept.
	Archived bool `json:"archived,omitempty"`
	// Labels are the host's own metadata on a managed session, such as its agent ID and
	// the session's purpose. Collected sessions have none.
	Labels map[string]string `json:"labels,omitempty"`
	// ReadAt is when a device last had the session on screen, when the backend
	// shares read marks. Zero means never read, or a backend that keeps read
	// state on each device.
	ReadAt time.Time `json:"read_at,omitzero"`
	SessionFlags
	// SourceGeneration monotonically increases on native log replacements and
	// exclusions so delayed ingest requests cannot overwrite a newer generation.
	SourceGeneration int64 `json:"source_generation,omitempty"`
}

// NativeSupersedesManaged reports whether a newer Codex transcript has
// continued past the managed attempt recorded on this row.
func (s Session) NativeSupersedesManaged(managedUpdated time.Time) bool {
	if s.Engine != "codex" || s.State == "" || !s.Updated.After(managedUpdated) {
		return false
	}
	switch s.Status {
	case StatusCompleted, StatusFailed, "cancelled":
		return true
	case StatusIncomplete:
		return s.IncompleteReason == ReasonBusy || s.IncompleteReason == ReasonInterrupted
	}
	return false
}

// ApplyManagedStatus combines a managed attempt with the native conversation.
// A rejected send says nothing about the other writer's live turn.
func (s *Session) ApplyManagedStatus(status, reason string, managedUpdated, now time.Time) {
	s.Status, s.IncompleteReason = status, reason
	busy := status == StatusIncomplete && reason == ReasonBusy
	if s.NativeSupersedesManaged(managedUpdated) {
		s.Status = CollectedStatus(s.State, s.Updated, now)
		s.IncompleteReason = CollectedReason(s.State, s.Updated, now)
		return
	}
	if !busy {
		return
	}
	nativeStatus := CollectedStatus(s.State, s.Updated, now)
	nativeReason := CollectedReason(s.State, s.Updated, now)
	if nativeStatus == StatusInProgress || nativeReason == ReasonInputRequired {
		s.Status, s.IncompleteReason = nativeStatus, nativeReason
	}
}

// IsActive reports whether the session is running or waiting for an answer. An incomplete
// session that is not waiting, such as an abandoned conversation, is not active.
func (s Session) IsActive() bool {
	return s.Status == StatusInProgress || s.Status == StatusHeld ||
		s.Status == StatusIncomplete && s.IncompleteReason == ReasonInputRequired
}

// SessionQuery selects sessions: Machine empty means all machines, and Limit zero means
// all rows. Active keeps those for which Session.IsActive holds, Managed those oneagent
// runs, Engine those of one engine, and CWD that directory and everything below it.
// Archived keeps only archived sessions; without it they are left out.
type SessionQuery struct {
	// LinkID restricts candidates to exact native, managed or qualified IDs.
	LinkID      string
	Machine     string
	Machines    []string
	Limit       int
	Query       string
	After       *SessionPosition
	Active      bool
	Managed     bool
	Engine      string
	CWD         string
	Workspace   string
	WorkspaceID string
	Archived    bool
	// ParentThreadID selects direct children of a native session (including archived children).
	ParentThreadID string
}

// SessionPosition is an exclusive position in the newest-first session list.
type SessionPosition struct {
	Updated time.Time `json:"updated"`
	Ref     Ref       `json:"ref"`
}

func (q SessionQuery) MatchesMetadata(row Session) bool {
	if id := q.LinkID; id != "" && id != row.ManagedID && id != row.NativeID && id != row.Engine+":"+row.NativeID && id != row.Ref.String() {
		return false
	}
	if q.Query == "" {
		return true
	}
	return strings.Contains(strings.ToLower(strings.Join([]string{
		row.Title, row.CWD, row.Workspace, row.Model, row.Status, row.Machine,
		row.Engine, row.NativeID, row.AgentPath, row.ProjectID, row.ProjectName, row.ProjectPath,
	}, "\x1f")), strings.ToLower(q.Query))
}

func (p *SessionPosition) Includes(row Session) bool {
	return p == nil || row.Updated.Before(p.Updated) ||
		row.Updated.Equal(p.Updated) && row.Ref.String() > p.Ref.String()
}

// ParseLocalRef reads engine:native_id, the way a session collected on this machine is
// named. Its machine is empty.
func ParseLocalRef(text string) (Ref, error) {
	id, native, ok := strings.Cut(text, ":")
	if !ok || id == "" || native == "" {
		return Ref{}, fmt.Errorf("a collected session is engine:native_id, got %q", text)
	}
	if _, err := engine.Lookup(id); err != nil {
		return Ref{}, err
	}
	return Ref{Engine: id, NativeID: native}, nil
}

// IsLocalRef reports whether text names a collected session, not a managed one: a
// managed session's ID has no colon.
func IsLocalRef(text string) bool { return strings.Contains(text, ":") }

// CLI is an agent CLI on a machine.
type CLI struct {
	CLI       string `json:"cli"`
	Name      string `json:"name"`
	Installed bool   `json:"installed"`
	Path      string `json:"path,omitempty"`
	Version   string `json:"version,omitempty"`
	// Capabilities is what this CLI's driver says it can do. Absent from reports
	// written before it was added.
	Capabilities engine.Capabilities `json:"capabilities"`
	// Error says why this CLI's part of the report is missing; other CLIs are unaffected.
	Error string `json:"error,omitempty"`
}

// Skill is one skill a CLI can discover. Body is the contents of its SKILL.md.
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Body        string `json:"body"`
	Path        string `json:"path"`
}

// MachineInfo is what a machine reports about itself: its CLIs, the models each
// installed CLI offers by engine ID, when asked for each CLI's skills, and the
// workspaces its registry holds. Updated is set by whoever reads it.
type MachineInfo struct {
	CommandVersion int                       `json:"command_version,omitempty"`
	CLIs           []CLI                     `json:"clis"`
	Models         map[string]engine.Catalog `json:"models"`
	Skills         map[string][]Skill        `json:"skills,omitempty"`
	Workspaces     []WorkspaceRef            `json:"workspaces,omitempty"`
	Updated        time.Time                 `json:"updated_at,omitzero"`
}

// WorkspaceRef is one workspace as a machine registered it. Key is the machine
// workspace's own ID; the server gives the group it belongs to an ID of its own.
type WorkspaceRef struct {
	Machine string   `json:"machine,omitempty"`
	Key     string   `json:"key"`
	Name    string   `json:"name,omitempty"`
	Path    string   `json:"path,omitempty"`
	Paths   []string `json:"paths,omitempty"`
	Mapped  bool     `json:"mapped,omitempty"`
}

// AllPaths returns all registered directories for this workspace, falling back
// to Path when Paths was not reported by an older machine.
func (w WorkspaceRef) AllPaths() []string {
	if len(w.Paths) > 0 {
		out := make([]string, 0, len(w.Paths))
		for _, p := range w.Paths {
			if p != "" {
				out = append(out, p)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	if w.Path != "" {
		return []string{w.Path}
	}
	return nil
}

// WorkspaceGroup is a workspace on the server. Its ID is independent of every
// machine's workspace ID, so several machines' workspaces can be merged under
// one ID without changing what their registries call them. Members are the
// machine workspaces that belong to it.
type WorkspaceGroup struct {
	ID      string         `json:"id"`
	Name    string         `json:"name"`
	Repo    string         `json:"repo,omitempty"`
	Members []WorkspaceRef `json:"members"`
}

// WorkspaceMapping changes the effective group of one registered machine workspace.
type WorkspaceMapping struct {
	Machine string `json:"machine"`
	Key     string `json:"key"`
	From    string `json:"from"`
	To      string `json:"to,omitempty"` // Empty restores automatic grouping.
}

type WorkspaceMappingStore interface {
	SetWorkspaceMapping(context.Context, WorkspaceMapping) error
}

// WorkspaceRepo is the git address a machine workspace key names, or "" for a
// directory workspace.
func WorkspaceRepo(key string) string {
	rest, ok := strings.CutPrefix(key, "git:")
	if !ok {
		return ""
	}
	return rest
}

// WorkspaceIDFor is the server ID an unmerged workspace key gets. Two machines
// registering the same key therefore land in one server workspace, and the ID
// is stable so a machine reporting the key again does not split it.
func WorkspaceIDFor(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "ws_" + hex.EncodeToString(sum[:8])
}

// Event is an event with its position in the session's file.
type Event struct {
	Offset int64        `json:"offset"`
	Index  int          `json:"index"`
	Event  engine.Event `json:"event"`
}

// Sink is where a daemon sends what it collects. store/postgres is one implementation.
// A host with its own server, such as Senate, can implement this instead of giving
// every machine database access.
type Sink interface {
	Heartbeat(ctx context.Context, machine string) error
	WriteBatch(ctx context.Context, row Session, events []Event) error
	DeleteSession(ctx context.Context, ref Ref) error
	WriteMachine(ctx context.Context, machine string, info MachineInfo) error
}

// CommandSource is optional for a Sink. Only a backend that queues commands for
// machines implements it, and a daemon needs it only with accept_commands.
type CommandSource interface {
	Claim(ctx context.Context, machine string) (int64, []byte, error)
	Finish(ctx context.Context, id int64, output, failure string) error
}

// Reader is what the commands that list and read sessions need. Both the shared
// database and a machine's local store provide it.
type Reader interface {
	ListSessions(ctx context.Context, machine string, limit int) ([]Session, error)
	GetSession(ctx context.Context, ref Ref) (Session, error)
	ReadEvents(ctx context.Context, ref Ref, after int64, tail int) ([]engine.Event, int64, error)
}

// EventCursorReader can verify a raw transcript cursor still belongs to a
// session. Rebuilding its stored events invalidates the old cursor.
type EventCursorReader interface {
	EventCursorExists(ctx context.Context, ref Ref, cursor int64) (bool, error)
}

// EventWindowReader reads a bounded raw page immediately before an exclusive
// store cursor. A zero cursor requests the latest page.
type EventWindowReader interface {
	ReadEventWindow(ctx context.Context, ref Ref, before int64, tail int) (Transcript, error)
}

var ErrHistoryCursor = errors.New("history changed; reload the conversation")

// ErrTurnNotFound says a key names no turn in the session. It is the answer
// when a client asks for a turn by a key from another session or a replaced
// transcript.
var ErrTurnNotFound = errors.New("turn is not in the transcript")

// SearchOptions narrows a search over session titles and transcript text. CWD
// matches that directory and everything below it.
type SearchOptions struct {
	Query   string
	Machine string
	Engine  string
	CWD     string
	Limit   int
}

// Searcher is optional for a Reader: a store that can search session content. The
// query is matched case-insensitively in titles, message text and tool output.
type Searcher interface {
	SearchSessions(ctx context.Context, opts SearchOptions) ([]Session, error)
}

// SessionRefsReader is optional for a Reader: a store that reads named sessions
// without scanning the list. A feed that learned from the bus which
// conversations changed reads those rows only, so a transcript that grows does
// not make every session's row and last event be read again.
type SessionRefsReader interface {
	ListSessionsRefs(ctx context.Context, refs []Ref) ([]Session, error)
}

// UsagePeriod is how a usage report groups time.
type UsagePeriod string

const (
	UsageDay   UsagePeriod = "day"
	UsageWeek  UsagePeriod = "week"
	UsageMonth UsagePeriod = "month"
)

// UsageOptions narrows a usage report. Engine filters to one CLI's sessions.
type UsageOptions struct {
	// From and To bound the events' timestamps; zero is open-ended.
	From, To time.Time
	Engine   string
	// Machine filters a shared database to one machine; a local store has only
	// its own.
	Machine string
	// Session filters to one collected session by native ID, and Children adds
	// the pieces stored under it, such as subagent transcripts and a usage
	// sidecar. Session needs Engine to tell sessions of different CLIs apart.
	Session  string
	Children bool
}

// UsageRow is token totals attributed to one model in one hour (UTC). Rates can
// change by date and by time of day, so each hour is priced on its own and the
// caller groups a report into days, weeks or months. Model is the id the CLI
// reported, normalized nowhere; pricing happens above this layer.
type UsageRow struct {
	Time    time.Time `json:"time"`
	Machine string    `json:"machine,omitempty"`
	Engine  string    `json:"engine,omitempty"`
	Model   string    `json:"model"`
	// Project is the named workspace the session that made the calls belongs
	// to, empty when no registered workspace holds its directory. The JSON key
	// is the wire name a gateway already reports, so it stays as it was.
	Project    string `json:"project,omitempty"`
	Calls      int64  `json:"calls"`
	Input      int64  `json:"input"`
	Output     int64  `json:"output"`
	CacheRead  int64  `json:"cache_read"`
	CacheWrite int64  `json:"cache_write"`
	// LongContext marks a row of calls whose prompt (input plus cached tokens)
	// was over the long-context threshold; they are grouped apart so the caller
	// can price the whole call at the tier rate.
	LongContext bool `json:"long_context,omitempty"`
}

// UsageQuerier is optional for a Reader: a store that aggregates the token columns
// of usage events by hour, in SQL rather than by reading every event.
type UsageQuerier interface {
	Usage(ctx context.Context, opts UsageOptions) ([]UsageRow, error)
}

// MachineStatus is one machine known to the shared database.
type MachineStatus struct {
	Machine  string    `json:"machine"`
	LastSeen time.Time `json:"last_seen"`
	Online   bool      `json:"online"`
}

// ReadMarker is optional for a Store: read marks shared by the devices that open
// sessions. Without it, each device keeps its own read state.
type ReadMarker interface {
	// ReadMarks returns the last read time of each requested session, keyed by
	// Ref.String(). Sessions never read are left out.
	ReadMarks(ctx context.Context, refs []Ref) (map[string]time.Time, error)
	// MarkRead records that ref was read at at. An older mark does not replace
	// a newer one.
	MarkRead(ctx context.Context, ref Ref, at time.Time) error
}

// MachineLister is optional for a Store: a backend that remembers every machine
// that has sent a heartbeat.
type MachineLister interface {
	Machines(ctx context.Context) ([]MachineStatus, error)
}

// WorkspaceStore is the server-side workspace registry: one independent ID per
// group, and the machine workspaces that belong to each. A backend stores a
// machine workspace as soon as a session or a machine report names it.
type WorkspaceStore interface {
	WorkspaceGroups(ctx context.Context) ([]WorkspaceGroup, error)
	// MergeWorkspaces moves every member of ids[1:] into ids[0]. The requested
	// groups must share a git address; name, when not empty, renames the target.
	// A single ID with a name is allowed: it names that group without merging,
	// which is how a machine workspace is made the head of a multi-machine one.
	MergeWorkspaces(ctx context.Context, ids []string, name string) (WorkspaceGroup, error)
}

// UnderDir reports whether cwd is dir or a directory below it.
func UnderDir(cwd, dir string) bool {
	if dir == "" {
		return true
	}
	cwd, dir = path.Clean(cwd), path.Clean(dir)
	return cwd == dir || strings.HasPrefix(cwd, strings.TrimSuffix(dir, "/")+"/")
}

// Store is everything the standalone tool needs from its shared database.
type Store interface {
	Sink
	CommandSource
	Reader
	WorkspaceStore
	// QuerySessions returns the matching sessions, newest first, at most q.Limit of them,
	// and how many matched before the limit.
	QuerySessions(ctx context.Context, q SessionQuery) ([]Session, int, error)
	ReadMachine(ctx context.Context, machine string) (MachineInfo, error)
	Online(ctx context.Context, machine string) (bool, error)
	Enqueue(ctx context.Context, machine string, payload any) (int64, error)
	Result(ctx context.Context, id int64) (output, failure string, done bool, err error)
	Close()
}

// Transcript is a page of a session's events. Next is the cursor to continue from.
type Transcript struct {
	Ordered bool `json:"ordered,omitempty"`
	// Exclusive history boundaries for whole turns, independent of display order.
	TurnCursors map[int]int64 `json:"-"`

	Session string `json:"session"`
	Status  string `json:"status"`
	// TurnID is the session's most recent turn, running or finished. Empty for a
	// collected session, which has no managed turns.
	TurnID string         `json:"turn_id,omitempty"`
	Events []engine.Event `json:"events"`
	Next   int64          `json:"next_cursor"`
	// HasEarlier reports whether a bounded window omitted older stored events.
	HasEarlier bool `json:"has_earlier,omitempty"`
	// Previous is the exclusive cursor to use for the preceding page.
	Previous int64 `json:"previous_cursor,omitempty"`
	// ResultSummaries accompanies the desktop's cached transcript window.
	ResultSummaries []turnresult.Update `json:"result_summaries,omitempty"`
	// Pending lists tool calls in Events that have no result yet. Pass it back in a
	// later Read's After request so the result joins the call across page boundaries.
	Pending []engine.Event `json:"pending,omitempty"`
	// Turns carries the folded turns when the reader asked for the summary
	// view. Events is empty then: a shell renders the rows from these and asks
	// for a turn's blocks only when it is opened.
	Turns []turnview.TurnView `json:"turns,omitempty"`
	// Turn carries one turn's blocks when the reader asked for that turn.
	Turn *turnview.Turn `json:"turn,omitempty"`
}

// QueueSnapshot is opt-in. Older clients still receive a bare array.
type QueueSnapshot struct {
	ApprovalOptions []string        `json:"approval_options,omitempty"`
	Items           []QueuedMessage `json:"items"`
	Approval        string          `json:"approval,omitempty"`
	ActiveTurn      string          `json:"active_turn,omitempty"`
}

// ApprovalChange binds a choice to the session and policy displayed by the client.
type ApprovalChange struct {
	ManagedID string `json:"managed_id"`
	Expected  string `json:"expected"`
	Mode      string `json:"mode"`
}

// Remote clients may toggle interactive approval, but cannot grant Full
// or lift a tool restriction made by the host.
func (p ApprovalChange) RemoteAllowed() bool {
	return p.ManagedID != "" && p.Expected != "" && p.Expected != "no-tools" &&
		(p.Mode == "interactive" || p.Mode == "default")
}

// QueuedMessage is the part of a waiting turn a client needs to display.
type QueuedMessage struct {
	TurnID         string `json:"turn_id"`
	Text           string `json:"text"`
	Steerable      bool   `json:"steerable"`
	ExternalWriter bool   `json:"external_writer,omitempty"`
	HasImages      bool   `json:"has_images,omitempty"`
	SeparateTurn   bool   `json:"separate_turn,omitempty"`
}

const WorkspaceRulesKind = "workspace-rules"

// CommandVersion is the newest format of Command this program understands. A daemon
// refuses a higher one. Version 2 added Fork; an older daemon would silently run the
// command as a plain resume. Version 3 added the workspace fields; an older daemon would
// ignore them and run the command in the directory it was given. Version 4 added ForkAt;
// an older daemon would fork at the end and keep messages the branch must drop.
// Version 5 carries turn result queries, machine-bound attachment tickets and image data URIs.
// Version 6 carries native send receipts, approvals and pull request operations.
// Version 7 adds workspace handoffs and rule import.
// Version 8 copied only Agy message text. Version 9 also transfers saved tool
// records and attachments into the new session on the source machine.
// Version 10 adds an explicit driver-planned fork. Version 11 adds reading one
// file under a session's working directory for a remote preview. Version 12
// adds remote workspace registration with optional directory creation.
// Version 13 adds renaming a native session on its owning machine.
// Version 14 adds per-turn Codex service tier overrides (Fast / Standard).
// Version 15 lists one level of directories on the target machine.
// Version 16 prevents older daemons silently dropping interactive mode.
// Version 17 changes the approval policy of an existing idle session.
const CommandVersion = CommandApprovalVersion

const CommandApprovalVersion = 17

const CommandInteractiveVersion = 16

const CommandBrowseVersion = 15

// CommandServiceTierVersion is the format that can carry a Codex service tier.
const CommandServiceTierVersion = 14

// CommandReadFileVersion is the format that can read a session file.
const CommandReadFileVersion = 11

const (
	CommandImagePrefix   = "data:image/"
	MaxCommandImageBytes = 8 << 20
	// Includes base64, a JSON-escaped 1 MiB prompt, and command metadata.
	CommandBodyLimit = 20 << 20
)

// RequiredVersion is the lowest format that can carry this command. A command says this
// rather than CommandVersion, so an older daemon still takes what it can run correctly.
func (c Command) RequiredVersion() int {
	if c.Kind == "set_approval" || c.ApprovalChange != nil {
		return CommandApprovalVersion
	}
	if c.Interactive {
		return CommandInteractiveVersion
	}
	if c.Kind == "browse_dirs" {
		return CommandBrowseVersion
	}
	if c.ServiceTier != "" {
		return CommandServiceTierVersion
	}
	if c.Kind == "rename" {
		return 13
	}
	if c.Kind == "workspace_create" {
		return 12
	}
	if c.Kind == "read_file" {
		return CommandReadFileVersion
	}
	if c.Kind == "fork" {
		return 10
	}
	if c.IsAgyCopy() {
		return 9
	}
	if strings.HasPrefix(c.Kind, "handoff-") {
		return 7
	}
	if c.PullRequest != nil || c.ActionReply != nil || c.Kind == "send_message" {
		return 6
	}
	if c.TurnResult != nil || len(c.AttachmentIDs) > 0 {
		return 5
	}
	for _, image := range c.Images {
		if strings.HasPrefix(image, CommandImagePrefix) {
			return 5
		}
	}
	if c.ForkAt != "" {
		return 4
	}
	if c.Workspace != "" || c.CreateWorkspace != "" || c.Worktree != "" {
		return 3
	}
	if c.Fork {
		return 2
	}
	return 1
}

const AgyCopyPrefix = "agy-copy:"

// IsAgyCopy identifies a prefix copied by oneAgent, before Agy starts a fresh
// native conversation. A regular resume must never handle this request.
func (c Command) IsAgyCopy() bool {
	return c.Kind == "run" && c.Engine == "agy" && c.Fork && strings.HasPrefix(c.ForkAt, AgyCopyPrefix)
}

// Command is what a daemon accepts from another machine. It deliberately has no binary
// path or free arguments: database access must not mean running an arbitrary program.
type Command struct {
	ApprovalChange *ApprovalChange    `json:"approval_change,omitempty"`
	Interactive    bool               `json:"interactive,omitempty"`
	ForkTarget     *engine.ForkTarget `json:"fork_target,omitempty"`
	Handoff        json.RawMessage    `json:"handoff,omitempty"`
	Version        int                `json:"version,omitempty"`
	Kind           string             `json:"kind"` // run, send, queue, steer, remove, cancel, compact, stop, archive, usage, workspace_dirs
	Engine         string             `json:"engine,omitempty"`
	CWD            string             `json:"cwd,omitempty"`
	Path           string             `json:"path,omitempty"`
	After          string             `json:"after,omitempty"`
	Model          string             `json:"model,omitempty"`
	Effort         string             `json:"effort,omitempty"`
	ServiceTier    string             `json:"service_tier,omitempty"`
	Resume         string             `json:"resume,omitempty"`
	Fork           bool               `json:"fork,omitempty"`
	// ForkAt is the native message the fork starts at, in the same forms as the CLI's
	// --fork-at. The other machine resolves a turn from its own transcripts.
	ForkAt string `json:"fork_at,omitempty"`
	Force  bool   `json:"force,omitempty"`
	Name   string `json:"name,omitempty"`
	Prompt string `json:"prompt,omitempty"`
	// Workspace, CreateWorkspace and Worktree mirror the new flags. A workspace
	// registry belongs to one machine, so the other machine resolves the name.
	Workspace       string `json:"workspace,omitempty"`
	CreateWorkspace string `json:"create_workspace,omitempty"`
	Worktree        string `json:"worktree,omitempty"`
	// Paths replaces a named workspace's directories on the machine that runs
	// the command. The registry belongs to that machine, so only it can save.
	Paths           []string `json:"paths,omitempty"`
	CreateMissing   bool     `json:"create_missing,omitempty"`
	ID              string   `json:"id,omitempty"`
	Text            string   `json:"text,omitempty"`
	Images          []string `json:"images,omitempty"`
	AttachmentIDs   []string `json:"attachment_ids,omitempty"`
	AttachmentOwner string   `json:"attachment_owner,omitempty"`
	RequestKey      string   `json:"request_key,omitempty"`
	// RequestDigest identifies the caller’s message across command routing changes.
	RequestDigest string              `json:"request_digest,omitempty"`
	PullRequest   *pullreview.Request `json:"pull_request,omitempty"`
	TurnResult    *turnresult.Request `json:"turn_result,omitempty"`
	ActionID      string              `json:"action_id,omitempty"`
	ActionReply   *engine.ActionReply `json:"action_reply,omitempty"`
	// Queue asks a send for a turn of its own instead of joining the running
	// one; TurnID names the queued turn a steer moves into that turn.
	Queue        bool   `json:"queue,omitempty"`
	WithControls bool   `json:"with_controls,omitempty"`
	TurnID       string `json:"turn_id,omitempty"`
	// NativeID names a collected session for a command that has no managed ID,
	// such as archive. Archived is the new state for that kind.
	NativeID string `json:"native_id,omitempty"`
	Archived bool   `json:"archived,omitempty"`
	// TaskContext carries authoritative task-group context pushed by the gateway
	// so worker machines do not need control-token readbacks to inject peers.
	TaskContext string `json:"task_context,omitempty"`
}
