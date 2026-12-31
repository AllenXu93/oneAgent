package engine

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SessionFiles reads the session files a CLI writes for itself, whoever started the
// session. A driver takes what a transcript needs and ignores the rest.
//
// The formats were checked against AgentsView's parsers and test samples (MIT,
// github.com/kenn-io/agentsview, internal/parser); no code is copied from it.
type SessionFiles interface {
	// DefaultRoot is where the CLI keeps its data for this user.
	DefaultRoot() string
	// Discover lists the sessions under root.
	Discover(root string) ([]SessionFile, error)
	// WatchPlan identifies transcript paths and metadata files under root.
	WatchPlan() SessionWatchPlan
	// Open gives a file's decompressed bytes. A byte offset into them is a stable
	// position, because the files are append-only JSONL.
	Open(path string) (io.ReadCloser, error)
	// ParseLine reads one line, updates meta, and gives the events and the line's time.
	ParseLine(line []byte, meta *SessionMeta) ([]Event, time.Time)
}

// SessionWatchPlan lists relative directory trees and filepath.Match patterns.
type SessionWatchPlan struct {
	Trees               []string
	Transcripts         []string
	RecursiveExtensions []string
	Sidecars            []string
}

// WatchDirectories returns the transcript trees and fixed sidecar parent directories.
func (p SessionWatchPlan) WatchDirectories(root string) []string {
	dirs := make([]string, 0, len(p.Trees)+len(p.Sidecars))
	seen := make(map[string]bool)
	add := func(relative string) {
		dir := filepath.Join(root, relative)
		if !seen[dir] {
			dirs = append(dirs, dir)
			seen[dir] = true
		}
	}
	for _, tree := range p.Trees {
		add(tree)
	}
	for _, pattern := range p.Sidecars {
		dir := filepath.Dir(pattern)
		if !strings.ContainsAny(dir, "*?[") {
			add(dir)
		}
	}
	return dirs
}

// Match reports whether a relative file is a transcript or a sidecar.
func (p SessionWatchPlan) Match(path string) (transcript, sidecar bool) {
	for _, pattern := range p.Transcripts {
		if match, _ := filepath.Match(pattern, path); match {
			transcript = true
			break
		}
	}
	for _, tree := range p.Trees {
		if _, inside := strings.CutPrefix(path, tree+string(filepath.Separator)); inside {
			for _, extension := range p.RecursiveExtensions {
				transcript = transcript || strings.HasSuffix(path, extension)
			}
		}
	}
	for _, pattern := range p.Sidecars {
		if match, _ := filepath.Match(pattern, path); match {
			return transcript, true
		}
	}
	return transcript, false
}

// Relevant reports whether a directory, relative to the driver's root, can
// hold a file the plan matches or lead to one. On macOS a directory watch also
// takes a descriptor for every file inside it, so arming a CLI that keeps a
// large per-step scratch tree (agy writes thousands of chunk files) spends
// minutes there and delays the first collection. A directory the plan cannot
// reach is skipped instead.
func (p SessionWatchPlan) Relevant(rel string) bool {
	rel = filepath.Clean(rel)
	if rel == "." {
		return true
	}
	for _, tree := range p.Trees {
		if filepath.Clean(tree) == rel {
			// The tree root is where a new session directory appears.
			return true
		}
		if len(p.RecursiveExtensions) > 0 {
			if _, inside := strings.CutPrefix(rel, filepath.Clean(tree)+string(filepath.Separator)); inside {
				return true
			}
		}
	}
	return patternCouldHold(p.Transcripts, rel) || patternCouldHold(p.Sidecars, rel)
}

// patternCouldHold reports whether rel is a directory prefix of a path one of
// the patterns matches. Segments are compared in order, so a directory whose
// name contradicts the pattern at the same depth leads nowhere and is skipped.
func patternCouldHold(patterns []string, rel string) bool {
	segments := strings.Split(rel, string(filepath.Separator))
	for _, pattern := range patterns {
		want := strings.Split(filepath.Clean(pattern), string(filepath.Separator))
		if len(segments) > len(want) {
			continue
		}
		holds := true
		for i, segment := range segments {
			match, err := filepath.Match(want[i], segment)
			if err != nil || !match {
				holds = false
				break
			}
		}
		if holds {
			return true
		}
	}
	return false
}

// SessionMetadata can refresh sidecar metadata without walking the transcript tree.
type SessionMetadata interface {
	RefreshMetadata(root string, files []SessionFile)
}

// SessionFile is one session's file.
type SessionFile struct {
	Engine   string // set by whoever gathers files across drivers
	NativeID string
	Path     string
	// Parent names the session whose transcript this file holds when the file is
	// part of a session rather than one of its own, such as a Claude subagent's
	// transcript. It is that session's NativeID; empty for a session file.
	Parent string
	// CWD is set when it comes from outside the session file.
	CWD string
	// Title is the name the CLI gives the session outside the session file, when it
	// keeps one. A title read from the file is the fallback.
	Title string
	// State is where the session stands according to a source outside the file, when
	// the CLI keeps one. It outranks what the transcript's lines suggest, because a
	// step can finish while the turn goes on.
	State string
	// Compressed means the file's size says nothing about offsets into its content.
	Compressed bool
	// Projects is a shared read-only snapshot of native project assignments.
	Projects *SessionProjects
}

type CodexUserRow struct {
	TurnID    string
	ClientID  string
	Completed bool
}

type CodexPromptPosition struct {
	TurnID string
	Offset int64
	Index  int
}

// SessionMeta accumulates a session's metadata across incremental reads.
type SessionMeta struct {
	// NativeID anchors native session metadata to the rollout being parsed. A
	// copied parent header must not replace the child thread's identity.
	NativeID    string `json:"native_id,omitempty"`
	ProjectID   string `json:"project_id,omitempty"`
	ProjectName string `json:"project_name,omitempty"`
	ProjectPath string `json:"project_path,omitempty"`
	IsWorktree  bool   `json:"is_worktree,omitempty"`
	// InitialCWD is the original session directory; CWD follows turn execution.
	InitialCWD string `json:"initial_cwd,omitempty"`
	// ParentThreadID and AgentPath describe an independently addressable child
	// thread, not a transcript fragment (SessionFile.Parent).
	ParentThreadID string `json:"parent_thread_id,omitempty"`
	AgentPath      string `json:"agent_path,omitempty"`
	// AgyToolOutputVersion records how the already parsed agy tool rows were read.
	AgyToolOutputVersion int `json:"agy_tool_output_version,omitempty"`
	ClaudeSteerVersion   int `json:"claude_steer_version,omitempty"`
	// CodexRolloutVersion records the parser version for the collected events.
	// Keep the original checkpoint field so older user-text upgrades are recognized.
	CodexRolloutVersion int `json:"codex_user_text_version,omitempty"`
	// CodexTurnID is the native turn in the current rollout, independent of a
	// managed oneAgent turn ID. It survives incremental collection checkpoints.
	CodexTurnID string `json:"codex_turn_id,omitempty"`
	// CodexMetadataVersion records which session_meta relationships were parsed.
	CodexMetadataVersion int `json:"codex_metadata_version,omitempty"`
	// CodexOpenTurnID records a native task_started until its terminal marker.
	CodexOpenTurnID string `json:"codex_open_turn_id,omitempty"`
	// CodexAutomationTurn identifies a scheduled native turn that may have no prompt.
	CodexAutomationTurn bool `json:"codex_automation_turn,omitempty"`
	// CodexAutomationID pairs a scheduled reply with its request across batches.
	CodexAutomationID string `json:"codex_automation_id,omitempty"`
	// CodexUserRow is the identity information from the line just parsed.
	CodexUserRow CodexUserRow `json:"-"`
	// CodexPrompt preserves the position of a user row across collector batches.
	CodexPrompt *CodexPromptPosition `json:"codex_prompt,omitempty"`
	CWD         string               `json:"cwd,omitempty"`
	Title       string               `json:"title,omitempty"`
	// TitleNamed says the title is a name someone chose (--name, /rename), not one
	// derived from a message or generated by the CLI. A chosen name outranks those.
	TitleNamed bool      `json:"title_named,omitempty"`
	Started    time.Time `json:"started,omitzero"`
	// Model and Effort are the latest the file shows, as the CLI names them. Whoever
	// reads the file records a change as a status event.
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
	// State is where the conversation stands at the latest line: open (the model or a
	// tool is expected to go on), asking (a tool waits for the user's answer), running
	// (a source outside the file says a turn is under way), done or failed. Who reads
	// it adds the file's age to say whether open is still working.
	State string `json:"state,omitempty"`
	// StateFromFile is the state the file's last line implies. A source outside the
	// file can outrank State for a while, and this keeps what it hides, so the state
	// returns to the file's word when the source says nothing.
	StateFromFile string `json:"state_from_file,omitempty"`
	// UsageLast is the newest per-call snapshot the file showed. Codex and Claude
	// report a call's usage more than once, so an equal snapshot is a repeat, not a
	// new call.
	UsageLast TokenUsage `json:"usage_last,omitzero"`
	// UsageLastID is the message behind UsageLast when the CLI repeats one call's
	// usage on several lines, as Claude does for each content block.
	UsageLastID string `json:"usage_last_id,omitempty"`
	// UsageTotalLast is the newest cumulative total the file showed.
	UsageTotalLast TokenUsage `json:"usage_total_last,omitzero"`
	// UsagePending is the per-call usage recorded since the last cumulative total.
	// The next total includes it again, so its growth is measured without it; that
	// keeps a file that reports one shape and later the other from counting twice.
	UsagePending TokenUsage `json:"usage_pending,omitzero"`
	// UsageTotal says a cumulative total has been seen (differences are recorded);
	// false means every snapshot so far was one model call.
	UsageTotal bool `json:"usage_total,omitempty"`
	// Forked says this file is a fork of another session (Codex copies the
	// parent's cumulative token counts into the new file's first total).
	Forked bool `json:"forked,omitempty"`
	// Subagent says this file is an agent's own transcript, part of a parent
	// session. Claude marks every line of such a transcript as a sidechain: in a
	// session's own file those lines are another agent's work and are skipped, but
	// here they are the content.
	Subagent bool `json:"subagent,omitempty"`
}

// The values of SessionMeta.State.
const (
	StateOpen    = "open"
	StateAsking  = "asking"
	StateRunning = "running"
	StateDone    = "done"
	StateFailed  = "failed"
)

// plainFiles is Open for CLIs that do not compress.
type plainFiles struct{}

func (plainFiles) Open(path string) (io.ReadCloser, error) { return os.Open(path) }

func parseTime(value string) time.Time {
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}
	}
	return at.UTC()
}

// flexibleText reads a value that is a string, a list of text blocks, or an object
// holding either under "content" or "output".
func flexibleText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		// Some native tool outputs wrap an MCP content object in a JSON string.
		if (strings.Contains(text, `"content"`) || strings.Contains(text, `"image_url"`) || strings.Contains(text, `"imageUrl"`)) && json.Valid([]byte(text)) {
			return flexibleText(json.RawMessage(text))
		}
		return text
	}
	if media, ok := mediaBlock(raw); ok {
		return media
	}
	var blocks []json.RawMessage
	if json.Unmarshal(raw, &blocks) == nil {
		for _, block := range blocks {
			text += flexibleText(block)
		}
		return text
	}
	var object struct {
		Type    string          `json:"type"`
		Text    string          `json:"text"`
		Content json.RawMessage `json:"content"`
		Output  json.RawMessage `json:"output"`
	}
	if json.Unmarshal(raw, &object) == nil {
		if object.Text != "" || object.Type == "text" || object.Type == "input_text" || object.Type == "output_text" {
			return object.Text
		}
		if len(object.Content) > 0 {
			return flexibleText(object.Content)
		}
		if len(object.Output) > 0 {
			return flexibleText(object.Output)
		}
	}
	return string(raw)
}
