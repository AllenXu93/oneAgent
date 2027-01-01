package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine/driver/message"
	"github.com/AllenXu93/oneAgent/internal/testwait"
)

func init() { Register(claudeDriver{}) }

type claudeDriver struct{}

func (claudeDriver) MessageCodec() message.Codec { return message.Mentions("claude", "session") }

func (claudeDriver) ID() string          { return "claude" }
func (claudeDriver) DisplayName() string { return "Claude Code" }
func (claudeDriver) Command() string     { return "claude" }

func (claudeDriver) Capabilities() Capabilities {
	return Capabilities{
		PromptSuggestions: true,

		Steer:        SteerNative,
		SteerImages:  true,
		Fork:         true,
		ForkAt:       true,
		SystemPrompt: true,
		NoTools:      true,
		Images:       true,
		Efforts:      []string{"low", "medium", "high", "xhigh", "max"},
		ModelSwitch:  true,
		Compact:      true,
		// Claude reads a compaction's instructions after the /compact command.
		CompactPrompt: true,
		Deltas:        true,
		// A proxy model behind the local gateway answers much slower than Claude's
		// own models. Senate used 45s for this one; declaring it here keeps that
		// knowledge in the driver instead of a host's name table.
		ModelFirstReplySeconds: map[string]int{"openai/gpt-5.6-luna": 45},
		Priority:               1,
	}
}

// claudeKnownModels is a snapshot for when nothing better names the models, so a host can
// check a pinned full ID. It comes from multica's claudeStaticModels() (2026-09-21, see
// its license for attribution and use terms) by way of Senate. It is not proof that an
// account can use a model. The aliases are what the CLI always accepts.
var claudeKnownModels = []string{
	"claude-sonnet-5", "claude-sonnet-4-6", "claude-fable-5", "claude-opus-5", "claude-opus-4-8",
	"claude-opus-4-7", "claude-haiku-4-5-20251001", "claude-opus-4-6", "claude-sonnet-4-5",
	"opus", "sonnet", "haiku", "fable",
}

// claudeSnapshotVersion is the first Claude Code version with --system-prompt-snapshot.
// Before it, the flag is an unknown option and the turn would not start.
const claudeSnapshotVersion = "2.1.257"

// claudePersistsSystemPrompt asks whether this binary takes --system-prompt-snapshot.
// The version is probed once per binary; a CLI that cannot say keeps its old behavior,
// since a failed flag is worse than a stale snapshot.
func claudePersistsSystemPrompt(req Request) bool {
	return versionAtLeast(cliVersion(req.Bin, req.Env), claudeSnapshotVersion)
}

// claudeAliasKeys are the settings that point the CLI's aliases at real model names. With
// them set, those names are all this key can run, and --model takes them directly.
var claudeAliasKeys = []string{
	"ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL",
	"ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_FABLE_MODEL",
}

// Models reads the user's own choices first: a local gateway's list, then the models the
// aliases are set to. Otherwise it is the known names. Claude has no way to list models.
func (claudeDriver) Models(ctx context.Context, _ string, env []string) Catalog {
	settings := claudeSettings(env)
	setting := func(key string) string {
		if value := envValue(env, key); value != "" {
			return value
		}
		return settings.Env[key]
	}
	configured := setting("ANTHROPIC_MODEL")
	// The CLI can leave an argument such as "--help" in settings.json, so the file's model
	// is trusted only as a name on a list, or as something that is not a flag.
	var chosen []Model
	if base := setting("ANTHROPIC_BASE_URL"); isLoopbackURL(base) {
		chosen = gatewayModels(ctx, base, setting("ANTHROPIC_AUTH_TOKEN"), setting("ANTHROPIC_API_KEY"))
	}
	if len(chosen) == 0 {
		seen := map[string]bool{}
		for _, key := range claudeAliasKeys {
			if id := setting(key); id != "" && !seen[id] {
				seen[id] = true
				chosen = append(chosen, Model{ID: id, Reasoning: ReasoningUnknown})
			}
		}
	}
	if len(chosen) > 0 {
		catalog := Catalog{Source: "config", Default: chosen[0].ID}
		for _, wanted := range []string{configured, settings.Model} {
			if slices.ContainsFunc(chosen, func(m Model) bool { return m.ID == wanted }) {
				catalog.Default = wanted
				break
			}
		}
		for i := range chosen {
			chosen[i].Images = true
		}
		catalog.Models = chosen
		return catalog
	}
	catalog := Catalog{Source: "builtin", Default: configured}
	if catalog.Default == "" && !strings.HasPrefix(settings.Model, "-") {
		catalog.Default = settings.Model
	}
	for _, id := range claudeKnownModels {
		name := ""
		if !strings.Contains(id, "-") {
			name = strings.ToUpper(id[:1]) + id[1:]
		}
		catalog.Models = append(catalog.Models, Model{ID: id, Name: name, Reasoning: ReasoningUnknown, Images: true})
	}
	return catalog
}

// SkillDirs implements SkillLister.
func (claudeDriver) SkillDirs(home string) []string {
	return []string{filepath.Join(home, ".claude", "skills")}
}

// ProjectSkillDirs implements ProjectSkillLister.
func (claudeDriver) ProjectSkillDirs(cwd string) []string {
	return []string{filepath.Join(cwd, ".claude", "skills")}
}

type claudeSettingsFile struct {
	Model string            `json:"model"`
	Env   map[string]string `json:"env"`
}

// claudeSettings reads settings.json from the config directory the CLI would use. A
// missing or broken file is no settings.
func claudeSettings(env []string) claudeSettingsFile {
	dir := envValue(env, "CLAUDE_CONFIG_DIR")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".claude")
	}
	var settings claudeSettingsFile
	if data, err := os.ReadFile(filepath.Join(dir, "settings.json")); err == nil {
		_ = json.Unmarshal(data, &settings)
	}
	return settings
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// isLoopbackURL reports a plain address on this machine. Credentials go nowhere else.
func isLoopbackURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

// gatewayModels lists a local gateway's models. Only a loopback address is asked, with no
// proxy and no redirects, so the credentials never leave this machine.
func gatewayModels(ctx context.Context, base, token, key string) []Model {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil {
		return nil
	}
	if path := strings.TrimRight(u.Path, "/"); path == "/v1" {
		u.Path = path + "/models"
	} else {
		u.Path = path + "/v1/models"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		req.Header.Set("x-api-key", key)
	}
	client := &http.Client{
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var list struct {
		Data []struct {
			ID   string `json:"id"`
			Name string `json:"display_name"`
		} `json:"data"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&list) != nil {
		return nil
	}
	var models []Model
	seen := map[string]bool{}
	for _, m := range list.Data {
		if id := strings.TrimSpace(m.ID); id != "" && !seen[id] {
			seen[id] = true
			models = append(models, Model{ID: id, Name: m.Name, Reasoning: ReasoningUnknown})
		}
	}
	return models
}

func (claudeDriver) Sessions() SessionFiles { return claudeSessions{} }

// AttachArgs gives a live background job to the terminal with `claude attach`, so the
// job keeps running under Claude Code. A session this tool ran with -p is not one of
// those jobs, so it opens in the interactive program with --resume.
func (claudeDriver) AttachArgs(ctx context.Context, bin, id string) ([]string, error) {
	if job, ok := claudeJobID(ctx, bin, id); ok {
		return []string{"attach", job}, nil
	}
	return []string{"--resume", id}, nil
}

// claudeJobID returns the name Claude Code gives a running background job for the
// session, which is what attach takes. An older CLI that does not answer leaves the
// session to --resume.
func claudeJobID(ctx context.Context, bin, id string) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, testwait.Budget(2*time.Second))
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "agents", "--json")
	cmd.Env = AgentEnv()
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	var jobs []struct {
		ID        string `json:"id"`
		SessionID string `json:"sessionId"`
		Kind      string `json:"kind"`
	}
	if json.Unmarshal(out, &jobs) != nil {
		return "", false
	}
	for _, job := range jobs {
		if job.SessionID == id && job.Kind == "background" {
			if job.ID != "" {
				return job.ID, true
			}
			return job.SessionID, true
		}
	}
	return "", false
}

func claudeArgs(req Request) []string {
	args := []string{
		"-p",
		"--output-format", "stream-json",
		"--verbose",
	}
	if req.Interactive && !req.NoTools {
		args = append(args, "--permission-mode", "default", "--permission-prompt-tool", "stdio")
	} else {
		mode := "default"
		if req.bypassPermissions() {
			mode = "bypassPermissions"
		}
		if !req.NativePermissions || req.Resume == "" || req.Fork || req.NoTools || req.bypassPermissions() {
			args = append(args, "--permission-mode", mode)
		}
		args = append(args, "--disallowedTools", "AskUserQuestion")
	}
	if req.Resume != "" {
		args = append(args, "--resume", req.Resume)
	}
	if req.Name != "" && (req.Resume == "" || req.Fork) {
		// Claude Code shows the name in its own picker and terminal title, and writes
		// it into the transcript as a custom-title row.
		args = append(args, "--name", req.Name)
	}
	if req.Fork {
		args = append(args, "--fork-session")
	}
	if req.ForkAt != "" {
		// Hidden in the CLI's help, but accepted since at least 2.1.318: the new session
		// keeps the conversation through this message and drops the rest.
		args = append(args, "--resume-session-at", req.ForkAt)
	}
	extra := joinInstructions(req.WorkspaceRules, req.RuntimeContext)
	if (req.SystemPrompt != "" || extra != "") && claudePersistsSystemPrompt(req) {
		// Claude otherwise reuses the first turn's system prompt snapshot on resume,
		// ignoring updated workspace rules and per-turn linked task-group context.
		args = append(args, "--system-prompt-snapshot", "off")
	}
	if req.SystemPrompt != "" {
		args = append(args, "--system-prompt", req.SystemPrompt)
	}
	if extra != "" {
		args = append(args, "--append-system-prompt", extra)
	}
	for _, dir := range req.AdditionalDirs {
		if dir = strings.TrimSpace(dir); dir != "" {
			args = append(args, "--add-dir", dir)
		}
	}
	if req.NoTools {
		args = append(args, "--tools", "", "--strict-mcp-config")
	}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	if req.Effort != "" {
		args = append(args, "--effort", req.Effort)
	}
	if req.Deltas {
		// stream-json reports each partial message as a stream_event.
		args = append(args, "--include-partial-messages")
	}
	return args
}

// Use the same ordered content blocks as pasted Claude Code images.
// Preserve path references for formats the native image block cannot carry.
func claudePrompt(req Request) (any, error) {
	if len(req.Images) == 0 || req.Adopt != nil {
		return req.Prompt, nil
	}
	images, err := inlineImages("claude", req.Images)
	if err != nil {
		if req.NoTools || req.RequireImageContent {
			return nil, fmt.Errorf("%w: cannot attach image: %w", ErrUnsupported, err)
		}
		return MessageWithImages(req.Prompt, req.Images), nil
	}
	blocks := make([]map[string]any, 0, len(images)+1)
	if req.Prompt != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": req.Prompt})
	}
	for _, image := range images {
		blocks = append(blocks, map[string]any{"type": "image", "source": map[string]string{
			"type": "base64", "media_type": image["mimeType"], "data": image["data"],
		}})
	}
	return blocks, nil
}

func (d claudeDriver) Start(ctx context.Context, req Request, sink Sink) (*Turn, error) {
	req.Hold = req.Hold || req.PromptSuggestions
	req, err := checkRequest(d, d.Capabilities(), req)
	if err != nil {
		return nil, err
	}
	if req, err = resolveBin(d, req); err != nil {
		return nil, err
	}
	prompt, err := claudePrompt(req)
	if err != nil {
		return nil, err
	}
	if req.PromptSuggestions {
		// Older CLIs reject the whole invocation on an unknown option.
		check, cancel := context.WithTimeout(ctx, 2*time.Second)
		help := exec.CommandContext(check, req.Bin, "--help")
		help.Env = req.Env
		out, err := help.Output()
		cancel()
		if req.Hold && err == nil && strings.Contains(string(out), "--prompt-suggestions") {
			req.ExtraArgs = append(req.ExtraArgs, "--prompt-suggestions", "true")
		} else {
			req.PromptSuggestions = false
		}
	}
	return claudeStream(ctx, req, sink, prompt, &claudeParser{resume: req.Resume, deltas: req.Deltas})
}

// Compact resumes the session with the prompt /compact. Claude Code 2.1.318 prints a
// compact_boundary with the token counts, then a successful result.
func (d claudeDriver) Compact(ctx context.Context, req Request, sink Sink) (*Turn, error) {
	req, err := checkCompact(d, req)
	if err != nil {
		return nil, err
	}
	if req, err = resolveBin(d, req); err != nil {
		return nil, err
	}
	req.Interactive = false // one-shot compactions have no input channel
	req.Prompt = "/compact"
	if prompt := strings.TrimSpace(req.CompactPrompt); prompt != "" {
		req.Prompt += " " + prompt
	}
	return oneShot(ctx, req, sink, claudeArgs(req), req.Prompt, &claudeParser{resume: req.Resume, compact: true, deltas: req.Deltas})
}

// claudeParser reads `claude -p --output-format stream-json` lines.
type claudeParser struct {
	compact   bool // the turn is /compact, which must show a compact_boundary
	boundary  bool
	resume    string
	sawResult bool
	failure   string
	rejected  bool
	output    string
	model     string
	// deltas turns on --include-partial-messages, whose stream_events carry text.
	deltas bool
	// messageID is the message whose deltas are arriving: content_block_delta lines
	// do not repeat it. streams is the state of each streamed message, keyed by ID.
	// Claude sends one assistant line per content block, all with the same message
	// ID, so blocks are counted across lines rather than by an array index.
	messageID string
	streams   map[string]*claudeMessageStream
	// usageSeen is the message IDs whose API-call usage has been reported. Claude
	// writes one assistant line per content block, repeating the same message.usage
	// on each, so only the first line's usage may count.
	usageSeen     map[string]bool
	contextSample ContextSnapshot
	// replayed counts the user messages Claude echoed back, which is how a message sent
	// on stdin is known to have been taken. results counts the result events.
	replayed int
	results  int
	queued   int // the turns Claude says are still queued behind this result
}

// Finish prefers the CLI's reported failure, since it also exits nonzero on one
// and "exit status 1" says less.
func (c *claudeParser) Finish(procErr error) Result {
	result := Result{Output: c.output, Model: c.model}
	var exitErr *exec.ExitError
	switch {
	case c.failure != "":
		result.Err = errors.New(c.failure)
	case procErr != nil:
		result.Err = procErr
		c.rejected = c.rejected || c.rejects(procErr.Error())
		if !c.sawResult && errors.As(procErr, &exitErr) && exitErr.ExitCode() < 0 {
			result.Err = interrupted(procErr.Error())
		}
	case !c.sawResult:
		result.Err = interrupted("claude exited without a result event")
	case c.compact && !c.boundary:
		result.Err = errors.New("claude did not finish compaction")
	}
	if c.rejected {
		result.Err = sessionInvalid{result.Err}
	} else {
		// Claude has no writer lock of its own, but a wrapped or hosted CLI can
		// report one; classify it here so the whole stack sees ErrSessionBusy.
		result.Err = BusyError(result.Err)
	}
	return result
}

// rejects reports whether text is the CLI refusing the ID this turn resumes. Checked
// against claude 2.1.318, which reports it in the result's errors and on stderr.
func (c *claudeParser) rejects(text string) bool {
	return c.resume != "" && strings.Contains(text, "No conversation found with session ID: "+c.resume)
}

type claudeContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

func (c *claudeParser) Feed(line []byte) (events []Event, native string) {
	var msg struct {
		Type      string `json:"type"`
		Subtype   string `json:"subtype"`
		SessionID string `json:"session_id"`
		// UUID names this message in Claude's own transcript, which is what
		// --resume-session-at takes.
		UUID     string   `json:"uuid"`
		Model    string   `json:"model"`
		Result   string   `json:"result"`
		IsError  bool     `json:"is_error"`
		IsReplay bool     `json:"isReplay"`
		Errors   []string `json:"errors"`
		// TerminalReason says why the turn ended, without relying on the CLI's prose.
		TerminalReason string                      `json:"terminal_reason"`
		Parent         *string                     `json:"parent_tool_use_id"`
		ModelUsage     map[string]claudeModelUsage `json:"modelUsage"`
		Servers        []ContextServer             `json:"mcp_servers"`
		Queued         int                         `json:"queued_turn_count"`
		Compact        struct {
			Before int `json:"pre_tokens"`
			After  int `json:"post_tokens"`
		} `json:"compact_metadata"`
		Message struct {
			// ID is the API message's native ID, shared by every line of that message.
			ID    string `json:"id"`
			Model string `json:"model"`
			// Usage is on every assistant message: one API call's tokens.
			Usage *struct {
				Input      int64 `json:"input_tokens"`
				Output     int64 `json:"output_tokens"`
				CacheRead  int64 `json:"cache_read_input_tokens"`
				CacheWrite int64 `json:"cache_creation_input_tokens"`
			} `json:"usage"`
			// A string for a message typed by a person, a list of blocks otherwise.
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		// StreamEvent is a partial message, sent only with --include-partial-messages.
		StreamEvent struct {
			Type  string `json:"type"` // message_start, content_block_delta, ...
			Index int    `json:"index"`
			// Message is on message_start: the API message the deltas belong to.
			Message struct {
				ID string `json:"id"`
			} `json:"message"`
			Delta struct {
				Type     string `json:"type"` // text_delta, thinking_delta
				Text     string `json:"text"`
				Thinking string `json:"thinking"`
			} `json:"delta"`
		} `json:"event"`
	}
	if json.Unmarshal(line, &msg) != nil {
		return nil, ""
	}
	if msg.Type == "prompt_suggestion" {
		return nil, ""
	}
	native = msg.SessionID
	switch msg.Type {
	case "system":
		if msg.Subtype == "init" {
			c.contextSample.Servers = msg.Servers
		}
		if msg.Model != "" {
			c.model = msg.Model
		}
		if msg.Subtype == "compact_boundary" {
			c.contextSample.Tokens = 0
			c.boundary = true
			events = append(events, Event{Type: TypeNotice, Kind: NoticeCompact, Text: fmt.Sprintf("compacted: %d → %d tokens", msg.Compact.Before, msg.Compact.After)})
		}
	case "stream_event":
		// A subagent's partials are interleaved with the main message's and would
		// reset its stream state, so only the main message is streamed.
		if !c.deltas || (msg.Parent != nil && *msg.Parent != "") {
			break
		}
		stream := msg.StreamEvent
		switch stream.Type {
		case "message_start":
			c.startMessage(stream.Message.ID)
		case "content_block_delta":
			id := c.blockStream(c.messageID, stream.Index)
			switch stream.Delta.Type {
			case "text_delta":
				if stream.Delta.Text != "" {
					events = append(events, Event{Type: TypeAssistantDelta, Text: stream.Delta.Text, StreamID: id})
				}
			case "thinking_delta":
				if stream.Delta.Thinking != "" {
					events = append(events, Event{Type: TypeThinkingDelta, Text: stream.Delta.Thinking, StreamID: id})
				}
			}
		}
	case "assistant", "user":
		if msg.Type == "assistant" && !msg.IsReplay && (msg.Parent == nil || *msg.Parent == "") {
			c.contextSample.Model = msg.Message.Model
			c.contextSample.Tokens = 0
			if u := msg.Message.Usage; u != nil {
				c.contextSample.Tokens = TokenUsage{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite}.ContextTokens()
			}
		}
		if msg.Message.Model != "" {
			c.model = msg.Message.Model
		}
		if msg.IsReplay {
			// The host wrote this one itself and has it in the transcript already.
			c.replayed++
			break
		}
		var blocks []json.RawMessage
		_ = json.Unmarshal(msg.Message.Content, &blocks)
		first := len(events)
		messageID := msg.Message.ID
		for _, raw := range blocks {
			var block claudeContentBlock
			if json.Unmarshal(raw, &block) != nil {
				continue
			}
			// Each assistant line carries one block, so its index in the whole message
			// is the number of blocks already reported for this message ID.
			streamID := c.completeBlock(messageID)
			switch block.Type {
			case "text":
				if msg.Type == "assistant" && block.Text != "" {
					events = append(events, Event{Type: TypeAssistant, Text: block.Text, StreamID: streamID})
				}
			case "image", "document", "file", "resource", "resource_link":
				if msg.Type == "assistant" {
					if text, ok := mediaBlock(raw); ok {
						events = append(events, Event{Type: TypeAssistant, Text: text, StreamID: streamID})
					}
				}
			case "thinking":
				if block.Thinking != "" {
					events = append(events, Event{Type: TypeThinking, Text: block.Thinking, StreamID: streamID})
				}
			case "tool_use":
				events = append(events, toolUseFor(claudeDriver{}, block.Name, block.ID, block.Input))
			case "tool_result":
				events = append(events, Event{Type: TypeToolResult, CallID: block.ToolUseID, Output: flexibleText(block.Content), IsError: block.IsError})
			}
		}
		if u := msg.Message.Usage; u != nil && (u.Input > 0 || u.Output > 0 || u.CacheRead > 0 || u.CacheWrite > 0) && len(events) > first {
			// The counts cover the whole API call behind this message, so they
			// ride on its first event, whatever block kind that is. Claude repeats
			// them on every line for the message, one per content block; count them
			// once. An empty ID (older CLI output) has nothing to deduplicate by.
			if messageID == "" || !c.usageSeen[messageID] {
				events[first].Usage = &TokenUsage{Model: msg.Message.Model, Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite}
				events[first].UsageID = messageID
				if messageID != "" {
					if c.usageSeen == nil {
						c.usageSeen = map[string]bool{}
					}
					c.usageSeen[messageID] = true
				}
			}
		}
		if msg.UUID != "" && len(events) > first {
			// One message can become several events; the ID names the message, so it
			// rides on the first of them.
			events[first].NativeMessageID = msg.UUID
		}
	case "result":
		if msg.Parent != nil && *msg.Parent != "" {
			break // a subagent's result, not this turn's
		}
		c.sawResult = true
		sample := c.contextSample
		sample.Window = int64(claudeContextWindow(msg.ModelUsage, sample.Model))
		if (sample.Window > 0 && sample.Tokens > 0) || len(sample.Servers) > 0 {
			events = append(events, sample.event())
		}
		c.results++
		c.queued = msg.Queued
		c.failure, c.output, c.rejected = "", msg.Result, false
		if msg.TerminalReason == "prompt_too_long" {
			// Compaction failed and the turn ended on a message that may not set is_error.
			c.output = ""
			c.failure = "claude ended the turn with terminal_reason=prompt_too_long: the session's context window is exhausted and compaction could not recover it"
			if detail := strings.TrimSpace(msg.Result); detail != "" {
				c.failure += " (" + detail + ")"
			}
			events = append(events, Event{Type: TypeError, Text: c.failure})
		} else if msg.IsError {
			c.output = ""
			c.failure = msg.Result
			if c.failure == "" {
				c.failure = "claude turn failed: " + msg.Subtype
			}
			c.rejected = c.rejects(strings.Join(msg.Errors, "\n"))
			events = append(events, Event{Type: TypeError, Text: c.failure})
		}
	}
	return events, native
}

// claudeMessageStream follows one API message: how many content blocks its assistant
// lines have reported, and the StreamID of each block's deltas.
type claudeMessageStream struct {
	blocks int
	ids    map[int]string
}

// startMessage begins a message's stream state. A previous message's complete lines
// have arrived by now, so their state is dropped; keeping it would let a later message
// reuse an ID.
func (c *claudeParser) startMessage(id string) {
	if id == "" {
		return
	}
	c.messageID = id
	if c.streams == nil {
		c.streams = map[string]*claudeMessageStream{}
	}
	for existing := range c.streams {
		if existing != id {
			delete(c.streams, existing)
		}
	}
	c.streams[id] = &claudeMessageStream{ids: map[int]string{}}
}

// blockStream is the StreamID of one content block's deltas. Blocks of the same
// message share the message's native ID and differ by index.
func (c *claudeParser) blockStream(messageID string, index int) string {
	state := c.streams[messageID]
	if state == nil {
		return ""
	}
	if id, ok := state.ids[index]; ok {
		return id
	}
	id := fmt.Sprintf("claude:%s:%d", messageID, index)
	state.ids[index] = id
	return id
}

// completeBlock gives the StreamID of the next content block reported whole for a
// message. It is empty when the message was not streamed, as in a subagent message or
// a turn that did not ask for deltas.
func (c *claudeParser) completeBlock(messageID string) string {
	if !c.deltas {
		return ""
	}
	state := c.streams[messageID]
	if state == nil {
		return ""
	}
	index := state.blocks
	state.blocks++
	return c.blockStream(messageID, index)
}
