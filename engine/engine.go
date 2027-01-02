// Package engine runs one agent turn through an installed CLI and normalizes its events.
// Everything specific to one CLI lives in its driver files; see registry.go.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine/driver/message"
)

// The standard event types. Every driver converts its CLI's raw output to these, so
// the display layer never needs to know which CLI produced a transcript.
const (
	TypeUser       = "user"
	TypeAssistant  = "assistant"
	TypeThinking   = "thinking"
	TypeToolUse    = "tool_use"
	TypeToolResult = "tool_result"
	TypeNotice     = "notice" // a system message: model switch, compaction, interruption
	TypeError      = "error"  // the turn failed
	// TypeAssistantDelta and TypeThinkingDelta are the incremental text of a message
	// that is later reported whole. They only reach a Sink, never a transcript, and
	// are reported only when Request.Deltas asks for them.
	//
	// A StreamID identifies one continuous piece of text: the deltas of one type
	// (assistant or thinking) that one complete event replaces. The complete event
	// carries the same StreamID, and after it the ID is never used again. A message
	// with both thinking and text has a different ID for each. Drivers use the CLI's
	// native message, item or step ID where it has one, so IDs do not repeat across
	// turns; an ID is empty when the CLI names nothing to tie the text to.
	//
	// A turn can end (cancelled, interrupted, or a CLI that only streams a summary)
	// without the complete event that would replace some deltas. The host drops the
	// deltas it did not receive a replacement for when the turn ends.
	TypeAssistantDelta = "assistant_delta"
	TypeThinkingDelta  = "thinking_delta"
	// TypeUsage is one model call's token accounting, taken from the CLI's own
	// records. It carries no text; clients that do not care about cost ignore it.
	TypeUsage = "usage"
)

// Event kinds a host may render differently.
const (
	NoticeComputerComplete = "computer_complete"

	// Scheduled messages carry the task name in Summary. A task's instructions
	// are a notice so they never become user input or a new turn boundary.
	NoticeScheduledTask = "scheduled_task"
	AssistantUpdate     = "scheduled_update"
	AssistantNoUpdate   = "scheduled_no_update"
	// NoticeWriterBusy marks a message waiting for Codex to release its writer.
	NoticeWriterBusy = "writer_busy"
	// UserSteer is a user message delivered inside the current turn.
	UserSteer = "steer"
	// NoticeAttachedFile carries a path recorded separately after the user message.
	NoticeAttachedFile = "attached_file"
	// NoticeCompact marks the notice that reports a compaction.
	NoticeCompact = "compact"
)

// NormalizeType maps a transcript's event type to the current standard name. Older
// transcripts used "text" for assistant replies and "status" for notices.
func NormalizeType(t string) string {
	switch t {
	case "text":
		return TypeAssistant
	case "status":
		return TypeNotice
	}
	return t
}

// Event is one normalized entry in a session transcript.
type Event struct {
	// MessageID identifies a formal observation across rereads and transports.
	MessageID string    `json:"message_id,omitempty"`
	Time      time.Time `json:"ts"`
	Turn      int       `json:"turn,omitempty"`
	// TurnID names the turn this event belongs to, so a turn can be read or
	// referenced on its own. Older transcripts have none.
	TurnID string `json:"turn_id,omitempty"`
	// Position and TurnOrder belong to the backend's complete transcript.
	// Cursor IDs track delivery and can be allocated in a different order.
	Position    int       `json:"position,omitempty"`
	TurnOrder   int       `json:"turn_order,omitempty"`
	TurnStarted time.Time `json:"turn_started_at,omitzero"`
	// Seq counts this turn's parsed CLI events. Parsing is deterministic, so a worker
	// taking over replays the CLI's output and skips the Seqs already written.
	Seq         int             `json:"seq,omitempty"`
	Type        string          `json:"type"` // one of the Type constants above
	Text        string          `json:"text,omitempty"`
	UserDisplay *PromptDisplay  `json:"user_display,omitempty"` // optional presentation, never a new prompt
	Parts       []MessagePart   `json:"parts,omitempty"`
	Tool        string          `json:"tool,omitempty"`
	CallID      string          `json:"call_id,omitempty"`
	Input       json.RawMessage `json:"input,omitempty"`
	Output      string          `json:"output,omitempty"`
	// NativeMessageID is a driver-owned native fork point for this message:
	// Claude's message uuid, or codex-turn:<UUID> on a Codex final reply.
	// Hosts pass it back unchanged; it is not a oneAgent message or turn ID.
	NativeMessageID string `json:"native_message_id,omitempty"`
	// ClientMessageID is supplied by the sender and can link the same user message across transcripts.
	ClientMessageID string `json:"client_message_id,omitempty"`
	// OutputBytes is the size of the tool's output before Trim cut it, IsError says the
	// tool failed, and Summary is the tool call's one line. See Trim and Summary.
	OutputBytes int    `json:"output_bytes,omitempty"`
	IsError     bool   `json:"is_error,omitempty"`
	Summary     string `json:"summary,omitempty"`
	// ErrorKind names the actionable condition of a TypeError, so a host does not
	// match the CLI's wording. See the ErrorKind constants; empty is a plain failure.
	ErrorKind string `json:"error_kind,omitempty"`
	// Kind identifies a user steer, a notice subtype or a tool_use's normalized category (see ToolKind
	// and ToolKinder). A tool_result carries no Kind; the host correlates it by CallID.
	Kind string `json:"kind,omitempty"`
	// Command, Path, Pattern, OldText and NewText are a tool_use's canonical
	// arguments. Canonicalize fills them from Input, so a host reads one shape
	// whichever CLI produced the call.
	Command string `json:"command,omitempty"`
	Path    string `json:"path,omitempty"`
	Pattern string `json:"pattern,omitempty"`
	OldText string `json:"old_text,omitempty"`
	NewText string `json:"new_text,omitempty"`
	// StreamID ties a complete message to the deltas that preceded it, in both the
	// delta and the complete event. See the TypeAssistantDelta comment for its rules.
	StreamID string `json:"stream_id,omitempty"`
	// DeltaSnapshot replaces the draft text of a live stream on a new subscription.
	DeltaSnapshot bool `json:"delta_snapshot,omitempty"`
	// Imported marks an event copied from another session as this session's opening
	// context. It ran no model here.
	Imported bool `json:"imported,omitempty"`
	// Usage is one model call's token accounting when the CLI's own record carries
	// it: on assistant events for Claude, on usage events for Codex. Model is the
	// call's model, which can differ from the session's when a switch happened.
	// Input is uncached input tokens; cache write is what other CLIs call cache
	// creation.
	Usage *TokenUsage `json:"usage,omitempty"`
	// UsageID names the API call behind Usage when the CLI numbers one, as Claude's
	// message id does. A resumed or forked session copies the call's line into
	// another file, so the id lets a cost report count it once.
	UsageID string `json:"usage_id,omitempty"`
	// Raw is the CLI's line this event came from. It is for a host's live callback
	// and never reaches the transcript. It is empty for an event a driver synthesized
	// from several lines, where no single line owns the event.
	Raw json.RawMessage `json:"-"`
	// synthetic marks an event a parser built from several lines rather than one.
	// deliver then leaves Raw empty, since no single line owns the event.
	synthetic bool
}

// joinInstructions joins non-empty trimmed instruction blocks with a blank line.
func joinInstructions(parts ...string) string {
	var kept []string
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			kept = append(kept, trimmed)
		}
	}
	return strings.Join(kept, "\n\n")
}

const (
	taskContextTag   = "oneagent-task-context"
	taskContextOpen  = "<" + taskContextTag + ">"
	taskContextClose = "</" + taskContextTag + ">"
)

// WrapTaskContext prepends a non-empty task context to the original prompt.
func WrapTaskContext(prompt, taskContext string) string {
	if taskContext = strings.TrimSpace(taskContext); taskContext == "" {
		return prompt
	}
	return taskContextOpen + "\n" + taskContext + "\n" + taskContextClose + "\n\n" + prompt
}

// StripTaskContext removes any leading <oneagent-task-context>...</oneagent-task-context>
// block injected into resumed CLI prompts so native transcript parsing and UI
// rendering see only the user's original message.
func StripTaskContext(text string) string {
	trimmed := strings.TrimSpace(text)
	for strings.HasPrefix(trimmed, taskContextOpen) {
		end := strings.Index(trimmed, taskContextClose)
		if end < 0 {
			break
		}
		trimmed = strings.TrimSpace(trimmed[end+len(taskContextClose):])
	}
	if trimmed == strings.TrimSpace(text) {
		return text
	}
	return trimmed
}

// TokenUsage is one model call's token counts.
type TokenUsage struct {
	Model      string `json:"model,omitempty"`
	Input      int64  `json:"input,omitempty"`
	Output     int64  `json:"output,omitempty"`
	CacheRead  int64  `json:"cache_read,omitempty"`
	CacheWrite int64  `json:"cache_write,omitempty"`
}

// Request describes one turn. Resume is the CLI's native session ID.
type Request struct {
	// ServiceTier overrides Codex's configured speed for this turn.
	ServiceTier string
	Bin         string
	CWD         string
	Model       string
	Effort      string
	Resume      string
	Prompt      string
	// CompactPrompt is the instruction a compaction runs with, where the CLI
	// accepts one (see Capabilities.CompactPrompt). It is ignored otherwise.
	CompactPrompt string
	Env           []string
	// Name is the session's display name. A driver whose CLI can name a new session
	// passes it on; the others keep it in oneagent only, and nothing fails.
	Name string
	// Dir is an existing private directory for this turn's process files. Empty means
	// attached mode: plain pipes, no process files, no takeover.
	Dir string
	// Adopt, when set, takes over a turn an earlier worker started in Dir.
	Adopt          *Proc
	SystemPrompt   string
	WorkspaceRules string
	// RuntimeContext carries dynamic per-turn harness context (such as linked task-group
	// session references) separate from static WorkspaceRules.
	RuntimeContext string
	// AdditionalDirs are the secondary directories of a multi-directory workspace
	// (excluding CWD) that the CLI should grant access to.
	AdditionalDirs []string
	Images         []string
	// RequireImageContent keeps historical images tied to their numbered
	// references. Substituting a list of file paths would lose their contents.
	RequireImageContent bool
	// NoTools and Fork fail before the CLI starts if the driver cannot honor them.
	NoTools bool
	Fork    bool // branch from Resume into a new native session
	// ForkAt is the native message ID to branch at: the fork keeps the conversation
	// through that message and drops what came after it. It needs Fork and Resume, and a
	// driver whose Capabilities.ForkAt is true.
	ForkAt string
	// ExtraArgs go after the driver's own arguments, for a flag that belongs to the
	// CLI rather than to a turn. A driver sets them itself; the session layer does not
	// expose them, and they never come from a cross-machine command.
	ExtraArgs []string
	// Hold keeps the CLI alive after the turn's result, with Turn.Held as the way to
	// reach it. It needs attached mode and a driver that declares Compact, and refuses
	// NoTools and Fork.
	Hold              bool
	PromptSuggestions bool // opt in at launch, including on a native queue handoff
	// Degrade lets a driver without system prompts or images approximate them instead
	// of refusing. A system prompt becomes a [system] block at the front of the prompt,
	// on a new native session only, and images become a list of their paths at the end.
	// Without it those requests return ErrUnsupported, as before.
	Degrade bool
	// ToolTimeout gives the CLI's own tools a default timeout, where its driver knows a
	// way to set one. Zero leaves the CLI's default alone.
	ToolTimeout time.Duration
	// Deltas asks the driver to report incremental text before each complete message.
	// Deltas go only to Sink, never into a transcript, and share a StreamID with the
	// complete event. A driver that cannot stream simply reports the complete events.
	Deltas            bool
	NativePermissions bool // resume an adopted thread under its native policy, without requesting bypass
	UnsafeBypass      bool // explicit local opt-in, never overrides no-tools or interactive mode
	Interactive       bool // route native approval and user-input requests to the session owner
}

// Sink receives a running turn's output. Unset callbacks are skipped.
type Sink struct {
	Event    func(Event)
	NativeID func(string)
	// Proc records the started process, so a later worker can take it over. Attached
	// mode has nothing to take over and does not call it.
	Proc func(Proc)
}

// deliver gives an event the CLI line it came from and passes it to the sink. An event
// built from several lines has no one line, so its Raw stays empty. Every driver goes
// through it, whether it parses one-shot output or streams over RPC.
func deliver(sink Sink, event Event, raw json.RawMessage) {
	if !event.synthetic {
		event.Raw = raw
	}
	sink.Event(event)
}

func (s Sink) withDefaults() Sink {
	if s.Event == nil {
		s.Event = func(Event) {}
	}
	if s.NativeID == nil {
		s.NativeID = func(string) {}
	}
	if s.Proc == nil {
		s.Proc = func(Proc) {}
	}
	return s
}

// Result is a turn's terminal value. Canceling the context ends the turn.
type Result struct {
	Err error // wraps ErrSessionInvalid when the CLI rejected the resumed ID
	// Output is the final reply from the CLI's terminal result. It is empty when there
	// was none or the turn failed, and is never assembled from process text.
	Output   string
	NativeID string
	Model    string // the model reported by the CLI or selected by the driver, if known
	Effort   string // the effort after mapping to this CLI's scale
}

// Turn is a started turn. Steer is nil when the CLI cannot take input mid-turn.
type Turn struct {
	ReplyAction func(string, ActionReply) error
	Steer       func(context.Context, string) error
	// SteerImages delivers the complete message, including ordered image paths.
	SteerImages func(context.Context, string, []string) error
	// SteerWithID lets the caller correlate a steer with the engine's transcript.
	// Steer is used when the engine does not accept a client message ID.
	SteerWithID func(context.Context, string, string) error
	Done        <-chan Result
	Held        Held // for a finalizer or a driver that samples on the live writer
	// Suggestion is independent of writer ownership. When requested the caller
	// closes it after Done, even if the composer no longer wants the draft.
	Suggestion PromptSuggester
}

var (
	// ErrSessionInvalid means the CLI explicitly rejected the ID to resume. Transport
	// and turn failures never wrap it, so a host can safely drop the ID on this error.
	ErrSessionInvalid = errors.New("engine: resumed session is invalid")
	// ErrUnsupported means the driver cannot honor the request. No CLI was started.
	ErrUnsupported = errors.New("engine: not supported")
	// ErrInterrupted means the CLI reports the turn as interrupted or cancelled, which
	// is not a failure of the turn's work.
	ErrInterrupted = errors.New("engine: turn interrupted")
	// ErrSteerRejected means the engine did not accept the input, so it can
	// safely be sent as a new turn.
	ErrSteerRejected = errors.New("engine: steer rejected")
	// ErrSessionBusy means another process (the original app or a CLI) is writing the
	// conversation, so this turn could not start. The session itself is fine; the send
	// can be retried once that process lets go.
	ErrSessionBusy = errors.New("engine: session is in use by another writer")
)

type rejectedSteer struct{ error }

func (rejectedSteer) Is(target error) bool { return target == ErrSteerRejected }

func (e rejectedSteer) Unwrap() error { return e.error }

// interrupted marks a CLI's report of an interrupted turn without changing its message.
type interrupted string

func (e interrupted) Error() string { return string(e) }

func (interrupted) Is(target error) bool { return target == ErrInterrupted }

// sessionInvalid marks a CLI's rejection without changing its message.
type sessionInvalid struct{ error }

func (e sessionInvalid) Unwrap() error { return e.error }

func (sessionInvalid) Is(target error) bool { return target == ErrSessionInvalid }

// sessionBusy marks a writer conflict without changing its message.
type sessionBusy struct{ error }

func (e sessionBusy) Unwrap() error { return e.error }

func (sessionBusy) Is(target error) bool { return target == ErrSessionBusy }

// BusyError marks err as ErrSessionBusy when its message says another process holds
// the conversation. Every driver reports the CLI's own failure while keeping its
// words, so the session layer and hosts can act on one sentinel rather than on each
// CLI's phrasing.
func BusyError(err error) error {
	if err == nil || errors.Is(err, ErrSessionBusy) || !IsWriterConflict(err.Error()) {
		return err
	}
	return sessionBusy{err}
}

// busyPhrases are the ways the CLIs say a conversation already has a writer. They
// are matched case-insensitively on the whole message, which a driver keeps as the
// user-facing text.
var busyPhrases = []string{
	"already has an active writer",
	"already has an active session",
	"session is already in use",
	"session already in use",
	"conversation is already in use",
	"conversation already in use",
	"session is currently in use",
	"already in use by another",
	"is being used by another process",
	"already being used by another process",
	"locked by another process",
	"held by another process",
	"another process is using this session",
	"another process is writing",
	"another writer is active",
	"session is busy",
	"session busy",
}

// IsWriterConflict reports whether a transcript error says another process already
// writes this conversation. An error event carries text, not the original error
// value, so the message is the only signal a host has for older transcripts; new
// events also carry Event.ErrorKind.
func IsWriterConflict(text string) bool {
	if strings.HasSuffix(text, ErrSessionBusy.Error()) {
		return true
	}
	text = strings.ToLower(text)
	for _, phrase := range busyPhrases {
		if strings.Contains(text, phrase) {
			return true
		}
	}
	return false
}

// Error kinds a turn result or transcript event carries, so a host acts on the
// condition without matching a CLI's message.
const (
	// ErrorKindBusy means another process holds the conversation's writer and the
	// turn never started. The session is fine; the message can be retried.
	ErrorKindBusy = "busy"
	// ErrorKindSessionInvalid means the CLI rejected the native session ID.
	ErrorKindSessionInvalid = "session_invalid"
	// ErrorKindInterrupted means the turn was interrupted rather than failing.
	ErrorKindInterrupted = "interrupted"
)

// ErrorKindOf names the actionable part of a turn failure. Empty is an ordinary
// failure a host has no special handling for.
func ErrorKindOf(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrSessionBusy):
		return ErrorKindBusy
	case errors.Is(err, ErrSessionInvalid):
		return ErrorKindSessionInvalid
	case errors.Is(err, ErrInterrupted):
		return ErrorKindInterrupted
	}
	return ""
}

// ErrorKindOfText classifies an error event's text. A driver's event carries only
// words, so the shared busy matcher is what makes a writer conflict recognizable
// when the event is written to the transcript.
func ErrorKindOfText(text string) string {
	if IsWriterConflict(text) {
		return ErrorKindBusy
	}
	return ""
}

// SteerMode says what happens to input sent while a turn runs.
type SteerMode string

const (
	SteerNative SteerMode = "native" // joins the running turn
	SteerQueued SteerMode = "queued" // runs as the next turn
	SteerNone   SteerMode = "none"
)

// Capabilities declares what a driver can do.
type Capabilities struct {
	PromptSuggestions bool `json:"prompt_suggestions,omitempty"` // can offer a draft after a successful turn

	Steer        SteerMode `json:"steer"`
	SteerImages  bool      `json:"steer_images,omitempty"`
	Fork         bool      `json:"fork"`
	ForkAt       bool      `json:"fork_at"` // a fork can start at a chosen native message
	SystemPrompt bool      `json:"system_prompt"`
	NoTools      bool      `json:"no_tools"`
	Images       bool      `json:"images"`
	Efforts      []string  `json:"efforts"` // the reasoning efforts this CLI accepts
	ModelSwitch  bool      `json:"model_switch"`
	Compact      bool      `json:"compact"` // the driver implements Compactor
	// CompactPrompt says the CLI accepts instructions for a compaction, such as
	// "/compact keep the pricing discussion". A driver without it compacts as before.
	CompactPrompt bool `json:"compact_prompt,omitempty"`
	// Deltas says the driver can report incremental text when Request.Deltas is set.
	// Without it a host only ever sees complete messages.
	Deltas bool `json:"deltas"`
	// FirstReplySeconds is how long this CLI usually takes to answer a short prompt,
	// so a host can size its routing timeout from the engine instead of its name.
	// Seconds rather than a duration because this value is reported to hosts and
	// stored as JSON, where a Go duration would be a nanosecond count. Zero means the
	// driver does not say; the host uses its own default.
	FirstReplySeconds int `json:"first_reply_seconds,omitempty"`
	// ModelFirstReplySeconds overrides FirstReplySeconds for one model, keyed by the
	// model ID a turn asks for. A model not listed uses FirstReplySeconds. See
	// FirstReplySecondsFor.
	ModelFirstReplySeconds map[string]int `json:"model_first_reply_seconds,omitempty"`
	// Priority orders drivers when a host has no preference of its own: a lower
	// number is tried first. Zero means the driver does not rank itself and sorts
	// after every ranked driver. See Preferred.
	Priority int `json:"priority,omitempty"`
	// NativeFileOrder says the driver's native transcript byte offsets are
	// strictly authoritative over event timestamps (for example when step-start
	// CreatedAt values skew across parallel tools or live flush times).
	NativeFileOrder bool `json:"native_file_order,omitempty"`
	// NativeToolCallIDMissing says the driver's native transcript omits call IDs
	// on tool_use and tool_result entries, so reconciliation correlates tools by
	// normalized tool signature and output instead of CallID.
	NativeToolCallIDMissing bool `json:"native_tool_call_id_missing,omitempty"`
}

// CapabilitiesOf returns the registered driver's declared capabilities, or the
// zero value when the engine name is empty or unknown.
func CapabilitiesOf(id string) Capabilities {
	if id == "" {
		return Capabilities{}
	}
	driver, err := Lookup(id)
	if err != nil {
		return Capabilities{}
	}
	return driver.Capabilities()
}

// FirstReplySecondsFor returns how long this CLI usually takes to answer a short
// prompt with the given model: the model's own declaration first, then the engine's.
// Zero means neither says, so the host uses its own default.
func (c Capabilities) FirstReplySecondsFor(model string) int {
	if seconds, ok := c.ModelFirstReplySeconds[model]; ok {
		return seconds
	}
	return c.FirstReplySeconds
}

// The values of Model.Reasoning. Driven by what a CLI's catalog says, never guessed
// from a model's name: empty is also unknown, but a host reading older data has no
// way to tell an empty list of efforts from a field the writer did not know about.
const (
	ReasoningSupported   = "supported"
	ReasoningUnsupported = "unsupported"
	ReasoningUnknown     = "unknown"
)

// Model is one entry of a Catalog.
type Model struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	// Efforts is empty when the CLI says nothing. Reasoning says whether the model can
	// think at all, so an empty Efforts can be read correctly. It has no omitempty: an
	// empty string is the honest unknown of a writer that does not know the field.
	Efforts   []string `json:"efforts,omitempty"`
	Reasoning string   `json:"reasoning"`
	Fast      bool     `json:"fast,omitempty"`
	Images    bool     `json:"images,omitempty"`
}

// Catalog lists the models a CLI offers. Source is cli, config, builtin or unavailable.
type Catalog struct {
	Models  []Model `json:"models"`
	Default string  `json:"default,omitempty"` // empty means the CLI's own default
	Source  string  `json:"source"`
}

// Compactor is optional: a driver implements it, and declares Capabilities.Compact, when
// its CLI can compact a session's context by itself. Resume is required. The turn's
// events say how it went, with the token counts where the CLI reports them.
type Compactor interface {
	Compact(ctx context.Context, req Request, sink Sink) (*Turn, error)
}

// checkCompact is checkRequest for a compaction, which needs a session to compact.
func checkCompact(d Driver, req Request) (Request, error) {
	if req.Resume == "" {
		return req, fmt.Errorf("%w: compaction needs Resume", ErrUnsupported)
	}
	req.NoTools, req.Fork, req.ForkAt, req.SystemPrompt, req.Images, req.Hold, req.ServiceTier = false, false, "", "", nil, false, ""
	// A compaction's incremental text is of no use to a host, and it has no message
	// a host would replace with a complete event.
	req.Deltas = false
	return checkRequest(d, d.Capabilities(), req)
}

// SessionArchiver is optional. Implement only reversible, native archive
// operations. Drivers must not delete history or run a model to hide a thread.
type SessionArchiver interface {
	SetArchived(ctx context.Context, target ArchiveTarget, archived bool) error
}

type ArchiveTarget struct {
	Root     string // configured native transcript directory, never from a remote command
	NativeID string
	Bin      string
	Env      []string
}

// SkillLister is optional: a driver whose CLI reads skills from conventional directories.
// Each directory holds one folder per skill, with a SKILL.md in it.
type SkillLister interface {
	SkillDirs(home string) []string
}

// ProjectSkillLister is optional: a driver whose CLI also looks for skills in the
// project it runs in. A host writes a skill there instead of teaching it about one CLI's
// directory layout.
type ProjectSkillLister interface {
	ProjectSkillDirs(cwd string) []string
}

// ProjectSkillDirs returns the project directories a driver's CLI reads skills from,
// or nil when the driver does not say.
func ProjectSkillDirs(d Driver, cwd string) []string {
	if lister, ok := d.(ProjectSkillLister); ok {
		return lister.ProjectSkillDirs(cwd)
	}
	return nil
}

// Driver adapts one agent CLI. Drivers honor the request's interactive and
// no-tools settings before considering an explicit local permission bypass.
type Driver interface {
	ID() string // "claude"
	DisplayName() string
	Command() string // the default binary name
	Capabilities() Capabilities
	Start(ctx context.Context, req Request, sink Sink) (*Turn, error)
	Models(ctx context.Context, bin string, env []string) Catalog
	Sessions() SessionFiles // nil when the CLI keeps no session files
}

// Attacher is optional: a driver whose CLI can open a saved native session in its own
// interactive program, so a person can take over the conversation. The caller replaces
// itself with that program instead of capturing its output.
type Attacher interface {
	// AttachArgs returns the arguments after the binary that open session id. It may
	// ask the CLI about the session, such as whether it is a live background job.
	AttachArgs(ctx context.Context, bin, id string) ([]string, error)
}

// requestCapabilities lets a driver adjust what it can do for one request, for a mode
// that carries support the driver does not have on its own.
type requestCapabilities interface {
	RequestCapabilities(Request) Capabilities
}

// CapabilitiesFor is what a driver can do for this request. Most drivers answer the
// same as Capabilities; a host checking a request before sending it uses this, so it
// agrees with what Start will accept.
func CapabilitiesFor(d Driver, req Request) Capabilities {
	if rc, ok := d.(requestCapabilities); ok {
		return rc.RequestCapabilities(req)
	}
	return d.Capabilities()
}

// Check says whether a driver would run this request. It is the same check Start
// makes, so a manager can refuse a request before it starts a worker, and the two
// answers cannot drift apart.
func Check(d Driver, req Request) error {
	_, err := checkRequest(d, CapabilitiesFor(d, req), req)
	return err
}

// resolveBin fills a request's binary in: the explicit one, then the configured path,
// then the driver's default. Starting a turn no longer needs the host to look the CLI
// up itself.
func resolveBin(d Driver, req Request) (Request, error) {
	bin, err := Binary(d, req.Bin)
	if err != nil {
		return req, err
	}
	req.Bin = bin
	return req, nil
}

// checkRequest refuses what a driver cannot honor and returns the request with its
// effort mapped to the driver's scale. Every Start calls it first, so nothing runs
// without the restriction the host asked for.
func checkRequest(d Driver, caps Capabilities, req Request) (Request, error) {
	id := d.ID()
	refuse := func(what string) error { return fmt.Errorf("%w: %s does not support %s", ErrUnsupported, id, what) }
	var err error
	switch {
	case req.ServiceTier != "" && id != "codex":
		err = refuse("service tier overrides")
	case req.ServiceTier != "" && req.ServiceTier != CodexStandard && req.ServiceTier != CodexFast:
		err = fmt.Errorf("%w: invalid Codex service tier %q", ErrUnsupported, req.ServiceTier)
	case req.NoTools && !caps.NoTools:
		err = refuse("tools-off mode")
	case req.Fork && !caps.Fork:
		err = refuse("forking")
	case req.Fork && req.Resume == "":
		err = fmt.Errorf("%w: forking needs Resume", ErrUnsupported)
	case req.ForkAt != "" && !caps.ForkAt:
		err = refuse("forking at a message")
	case req.ForkAt != "" && !req.Fork:
		err = fmt.Errorf("%w: forking at a message needs Fork", ErrUnsupported)
	case req.SystemPrompt != "" && !caps.SystemPrompt && !req.Degrade:
		err = refuse("system prompts")
	case len(req.Images) > 0 && !caps.Images && (!req.Degrade || req.RequireImageContent):
		err = refuse("images")
	case req.Hold && (!caps.Compact || req.NoTools || req.Fork):
		err = refuse("holding this turn open")
	case req.Adopt != nil && req.Dir == "":
		err = fmt.Errorf("%w: attach mode cannot take over", ErrUnsupported)
	case req.Dir != "" && runtime.GOOS == "windows":
		err = fmt.Errorf("%w: Windows only supports attach mode", ErrUnsupported)
	}
	if err != nil {
		return req, err
	}
	if req.Degrade {
		req = degradeRequest(req, caps)
	}
	req.Effort, err = MapEffort(d, req.Effort)
	return req, err
}

// degradeRequest turns what the driver cannot take into prompt text. A system prompt
// goes first, and only on the first turn of a new native session: a resumed or forked
// conversation already has its own history, and repeating the prompt would be new
// input. Image paths go last, where a CLI that can open files may still read them.
func degradeRequest(req Request, caps Capabilities) Request {
	if req.SystemPrompt != "" && !caps.SystemPrompt {
		if req.Resume == "" {
			req.Prompt = "[system]\n" + req.SystemPrompt + "\n[/system]\n\n" + req.Prompt
		}
		req.SystemPrompt = ""
	}
	if len(req.Images) > 0 && !caps.Images {
		req.Prompt = message.WithImages(req.Prompt, req.Images, message.DegradedImageNote)
		req.Images = nil
	}
	return req
}

// Explicit restrictions take precedence over a session's local opt-in.
func (req Request) bypassPermissions() bool {
	return req.UnsafeBypass && !req.Interactive && !req.NoTools
}

// Resume alone also covers later turns of oneAgent-created sessions.
// Only an adopted thread with no explicit override uses the native policy.
func (req Request) useNativePermissions() bool {
	return req.NativePermissions && req.Resume != "" && !req.Fork && !req.Interactive && !req.NoTools && !req.UnsafeBypass
}
