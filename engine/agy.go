package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/AllenXu93/oneAgent/engine/driver/message"
)

func init() { Register(agyDriver{}) }

type agyDriver struct{}

func (agyDriver) MessageCodec() message.Codec {
	c := message.Mentions("agy", "conversation")
	c.Aliases = []string{"antigravity"}
	return c
}

func (agyDriver) ID() string          { return "agy" }
func (agyDriver) DisplayName() string { return "Antigravity CLI" }
func (agyDriver) Command() string     { return "agy" }

// SystemPrompt is off: agy has no argument for it, and writing it into the prompt would
// not be a system prompt. Only the tool-less agent file below can carry one.
func (agyDriver) Capabilities() Capabilities {
	return Capabilities{
		PromptSuggestions: true,

		Steer:       SteerNative,
		Fork:        true,
		NoTools:     true,
		Images:      true,
		Efforts:     []string{"low", "medium", "high", "xhigh", "max"},
		ModelSwitch: true,
		Deltas:      true,
		// agy starts slower than the other CLIs; Senate used 45s for its routing check.
		FirstReplySeconds:       45,
		Priority:                3,
		NativeFileOrder:         true,
		NativeToolCallIDMissing: true,
	}
}

// RequestCapabilities reflects tool-less mode, where an agent file carries the
// system prompt and the CLI does not take ACP image blocks.
func (agyDriver) RequestCapabilities(req Request) Capabilities {
	caps := agyDriver{}.Capabilities()
	caps.SystemPrompt = req.NoTools
	if req.NoTools {
		caps.Images = false
		caps.Steer = SteerQueued
	}
	return caps
}

// Models reads `agy models`, one model per line as ID and name separated by a tab.
func (agyDriver) Models(ctx context.Context, bin string, env []string) Catalog {
	data, err := runCatalog(ctx, bin, env, "models")
	if err != nil {
		return unavailable
	}
	catalog := Catalog{Source: "cli"}
	for _, line := range strings.Split(string(data), "\n") {
		id, name, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if ok && id != "" {
			catalog.Models = append(catalog.Models, Model{ID: id, Name: strings.TrimSpace(name), Reasoning: ReasoningUnknown})
		}
	}
	if len(catalog.Models) == 0 {
		return unavailable
	}
	return catalog
}

func (agyDriver) Sessions() SessionFiles { return agySessions{} }

// AttachArgs reopens the conversation in agy's interactive program.
func (agyDriver) AttachArgs(_ context.Context, _, id string) ([]string, error) {
	return []string{"--conversation", id}, nil
}

func agyArgs(req Request) []string {
	prompt := req.Prompt
	// In print mode, --add-dir AGENTS.md may not refresh on --conversation
	// resume. Carry per-turn RuntimeContext in the same envelope ACP uses and
	// agyUserText strips from the transcript.
	if !req.NoTools {
		prompt = WrapTaskContext(prompt, req.RuntimeContext)
	}
	// agy takes the prompt as an argument. A leading space keeps a prompt that
	// starts with a dash from being read as an option.
	if strings.HasPrefix(prompt, "-") {
		prompt = " " + prompt
	}
	args := []string{"--print", prompt, "--output-format", "stream-json"}
	if req.NoTools {
		args = append(args, "--agent", agyAgentName(req.SystemPrompt), "--disable-slash-commands")
	} else if req.bypassPermissions() {
		args = append(args, "--mode", "accept-edits", "--dangerously-skip-permissions")
	}
	if req.Resume != "" {
		args = append(args, "--conversation", req.Resume)
	}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	if req.Effort != "" {
		args = append(args, "--effort", req.Effort)
	}
	return args
}

func (d agyDriver) Start(ctx context.Context, req Request, sink Sink) (*Turn, error) {
	caps := d.RequestCapabilities(req)
	req, err := checkRequest(d, caps, req)
	if err != nil {
		return nil, err
	}
	if req, err = resolveBin(d, req); err != nil {
		return nil, err
	}
	if req.NoTools && req.Adopt == nil {
		// Keep managed tool-less agents out of the user's project.
		if req.Dir != "" {
			req.CWD = filepath.Join(req.Dir, "agy-agent")
		}
		if extra := joinInstructions(req.WorkspaceRules, req.RuntimeContext); extra != "" {
			req.SystemPrompt = joinInstructions(extra, req.SystemPrompt)
		}
		if err := writeAgyAgent(req); err != nil {
			return nil, err
		}
	}
	// A print fallback with --conversation would write into the parent.
	// Never fall back for a fork, even after a failed ACP handshake.
	if req.Fork {
		turn, err := startAgyACP(ctx, req, sink)
		return turn, BusyError(err)
	}
	parser := &agyParser{started: map[int]bool{}, deltas: req.Deltas}
	// The catalog lists model variants such as gemini-3.8-flash-high. agy
	// rejects a conflicting --effort on a variant, but accepts it on the base model.
	if base, level, ok := agyModelEffort(req.Model); ok && req.Effort != "" && req.Effort != level {
		req.Model, parser.model = base, base
	}
	if req.Adopt != nil {
		// A turn started by print mode has no stdin FIFO to take over.
		_, err = os.Stat(filepath.Join(req.Dir, "stdin.fifo"))
		if err == nil {
			turn, acpErr := startAgyACP(ctx, req, sink)
			return turn, BusyError(acpErr)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	} else if !req.NoTools {
		turn, acpErr := startAgyACP(ctx, req, sink)
		if !errors.Is(acpErr, errAgyACPUnavailable) {
			return turn, BusyError(acpErr)
		}
		if req.Dir != "" {
			if err := os.Remove(filepath.Join(req.Dir, "stdin.fifo")); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
		}
		req, err = acpFallback(req, d.ID(), acpErr)
		if err != nil {
			return nil, err
		}
	}
	args, err := agyWorkspaceArgs(req, agyArgs(req))
	if err != nil {
		return nil, err
	}
	return oneShot(ctx, req, sink, args, "", parser)
}

func agyWorkspaceArgs(req Request, args []string) ([]string, error) {
	if req.NoTools || req.Adopt != nil {
		return args, nil
	}
	for _, dir := range req.AdditionalDirs {
		if dir = strings.TrimSpace(dir); dir != "" {
			args = append(args, "--add-dir", dir)
		}
	}
	rules := strings.TrimSpace(req.WorkspaceRules)
	if rules == "" {
		return args, nil
	}
	if req.Dir == "" {
		return nil, errors.New("agy workspace rules require a managed turn directory")
	}
	dir := filepath.Join(req.Dir, "workspace-rules")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte(rules), 0600); err != nil {
		return nil, err
	}
	return append(args, "--add-dir", dir), nil
}

func agyAgentName(system string) string {
	return fmt.Sprintf("oneagent-notools-%x", sha256.Sum256([]byte(system)))
}

// writeAgyAgent gives a tool-less turn its native custom agent, which holds the system
// role and an empty tool list. It stays in CWD/.agents/agents, so a host should use a
// private CWD. Each distinct system prompt keeps its own immutable file, because
// concurrent turns may share a directory.
func writeAgyAgent(req Request) error {
	if req.CWD == "" {
		return errors.New("agy needs CWD in tools-off mode")
	}
	dir := filepath.Join(req.CWD, ".agents", "agents")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	name := agyAgentName(req.SystemPrompt)
	path := filepath.Join(dir, name+".md")
	body := []byte("---\nname: " + name + "\ndescription: oneagent turn without tools\nmainAgent: true\nsubagent: false\ntools: []\nmcpServers: []\ninheritMcp: false\ninheritCustomizations: false\n---\n" + req.SystemPrompt + "\n")
	if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, body) {
		return nil
	}
	f, err := os.CreateTemp(dir, ".agent-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(body)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// agyParser reads `agy --print --output-format stream-json` lines. Text arrives in
// small deltas, which are joined so the transcript holds whole messages.
type agyParser struct {
	started  map[int]bool
	finished map[int]bool // a step reports DONE more than once; its result is one event
	names    map[int]string
	inputs   map[int]json.RawMessage
	text     strings.Builder
	// conversation is the ID from the init event. Later lines may not repeat it, so
	// without remembering it two conversations would produce the same StreamIDs.
	conversation string
	stream       string // the StreamID of the text being joined
	deltas       bool   // report each text_delta as well as the joined message
	sawText      bool
	sawResult    bool
	failure      string
	output       string
	model        string // base model sent when the requested effort overrides a variant
	// reported is the model agy names in its init event. Without a requested variant it
	// is the only place the resolved model appears: agy's default is its own choice.
	reported string
	// usageSeen keeps a step from writing its token accounting twice: like a tool's
	// DONE, an agent_response step may report DONE more than once.
	usageSeen map[int]bool
}

// modelName is the model a turn ran with: what agy reported, or the requested base
// model when the CLI said nothing.
func (a *agyParser) modelName() string {
	if a.reported != "" {
		return a.reported
	}
	return a.model
}

// toolStep remembers what a step's updates say. A tool's name or parameters can arrive
// in a later update than its first one, and a call without a name is not worth showing.
func (a *agyParser) toolStep(index int, name string, input json.RawMessage) (string, json.RawMessage) {
	if a.names == nil {
		a.names = map[int]string{}
		a.inputs = map[int]json.RawMessage{}
	}
	if name != "" {
		a.names[index] = name
	}
	if len(input) > 0 && string(input) != "null" {
		a.inputs[index] = input
	}
	return a.names[index], a.inputs[index]
}

// agyCommandFailed reports the failure agy puts in a tool's output for a command that
// exits non-zero. It sends no error field for this case.
func agyCommandFailed(output string) bool {
	line, _, _ := strings.Cut(output, "\n")
	line = strings.TrimSpace(line)
	// The two agy builds disagree on the article.
	if code, ok := strings.CutPrefix(line, "Command exited with code "); ok {
		line = code
	} else if code, ok := strings.CutPrefix(line, "The command exited with code "); ok {
		line = code
	} else {
		return false
	}
	code := strings.TrimSuffix(strings.TrimSpace(line), ".")
	return code != "" && code != "0"
}

// agyStream names one text step's deltas. The conversation ID keeps two held sessions
// apart; a step index alone is enough when the CLI has not said it yet.
func agyStream(conversation string, index int) string {
	if conversation == "" {
		return fmt.Sprintf("agy:%d", index)
	}
	return fmt.Sprintf("agy:%s:%d", conversation, index)
}

func (a *agyParser) Finish(procErr error) Result {
	result := Result{Output: a.output, Model: a.modelName()}
	switch {
	case a.failure != "":
		result.Err = BusyError(errors.New(a.failure))
	case procErr != nil:
		result.Err = BusyError(procErr)
	case !a.sawResult:
		result.Err = errors.New("agy did not emit a result event")
	}
	return result
}

func (a *agyParser) flush(events []Event) []Event {
	if a.text.Len() == 0 {
		return events
	}
	// The message was assembled from many delta lines, so none of them owns it.
	events = append(events, Event{Type: TypeAssistant, Text: a.text.String(), StreamID: a.stream, synthetic: true})
	a.text.Reset()
	a.stream = ""
	a.sawText = true
	return events
}

func (a *agyParser) Feed(line []byte) (events []Event, native string) {
	var msg struct {
		Event          string `json:"event"`
		ConversationID string `json:"conversation_id"`
		Init           struct {
			ConversationID string `json:"conversation_id"`
			Model          string `json:"model"`
		} `json:"init"`
		Result struct {
			ConversationID string `json:"conversation_id"`
			Response       string `json:"response"`
			Status         string `json:"status"`
			Error          string `json:"error"`
		} `json:"result"`
		Step struct {
			ConversationID string `json:"conversation_id"`
			Index          int    `json:"step_index"`
			State          string `json:"state"`
			Type           string `json:"step_type"`
			TextDelta      string `json:"text_delta"`
			ToolName       string `json:"tool_name"`
			Usage          *struct {
				InputTokens     int64 `json:"input_tokens"`
				OutputTokens    int64 `json:"output_tokens"`
				CacheReadTokens int64 `json:"cache_read_tokens"`
			} `json:"usage"`
			ToolInfo struct {
				Name       string          `json:"name"`
				Parameters json.RawMessage `json:"parameters"`
				Output     json.RawMessage `json:"output"`
				Error      json.RawMessage `json:"error"`
			} `json:"tool_info"`
		} `json:"step_update"`
	}
	if json.Unmarshal(line, &msg) != nil {
		return nil, ""
	}
	for _, id := range []string{msg.ConversationID, msg.Init.ConversationID, msg.Step.ConversationID, msg.Result.ConversationID} {
		if id != "" {
			native = id
			break
		}
	}
	if native != "" {
		a.conversation = native
	}
	if msg.Init.Model != "" {
		a.reported = msg.Init.Model
	}
	switch msg.Event {
	case "step_update":
		step := msg.Step
		if step.Type == "agent_response" {
			a.text.WriteString(step.TextDelta)
			if a.deltas && step.TextDelta != "" {
				if a.stream == "" {
					a.stream = agyStream(a.conversation, step.Index)
				}
				events = append(events, Event{Type: TypeAssistantDelta, Text: step.TextDelta, StreamID: a.stream})
			}
			// The step's own accounting is what a usage report needs: the model agy
			// ran, and the tokens this call spent.
			if step.State == "DONE" && step.Usage != nil && !a.usageSeen[step.Index] {
				if a.usageSeen == nil {
					a.usageSeen = map[int]bool{}
				}
				a.usageSeen[step.Index] = true
				events = append(events, Event{
					Type:    TypeUsage,
					UsageID: agyStream(a.conversation, step.Index),
					Usage: &TokenUsage{
						Model:     a.modelName(),
						Input:     step.Usage.InputTokens,
						Output:    step.Usage.OutputTokens,
						CacheRead: step.Usage.CacheReadTokens,
					},
				})
			}
			return events, native
		}
		events = a.flush(events)
		if step.Type != "tool" {
			return append(events, Event{Type: TypeNotice, Text: "agy " + step.Type + " " + step.State}), native
		}
		name := step.ToolName
		if name == "" {
			name = step.ToolInfo.Name
		}
		name, input := a.toolStep(step.Index, name, step.ToolInfo.Parameters)
		callID := fmt.Sprintf("step-%d", step.Index)
		// Wait for the name rather than emit a call nobody can identify; a step that
		// ends without one still gets its call so the result has a partner.
		if !a.started[step.Index] && (name != "" || step.State == "DONE") {
			a.started[step.Index] = true
			events = append(events, toolUseFor(agyDriver{}, name, callID, input))
		}
		if step.State == "DONE" && !a.finished[step.Index] {
			if a.finished == nil {
				a.finished = map[int]bool{}
			}
			a.finished[step.Index] = true
			// Some agy builds prefix the result with their own timestamps; the
			// tool block shows only what the tool returned.
			output := agyToolOutput(flexibleText(step.ToolInfo.Output))
			isError := false
			if message := flexibleText(step.ToolInfo.Error); message != "" {
				isError = true
				if output == "" {
					output = message
				}
			}
			if agyCommandFailed(output) {
				isError = true
			}
			events = append(events, Event{Type: TypeToolResult, Tool: name, CallID: callID, Output: output, IsError: isError})
		}
	case "result":
		a.sawResult = true
		events = a.flush(events)
		if !a.sawText && msg.Result.Response != "" {
			events = append(events, Event{Type: TypeAssistant, Text: msg.Result.Response})
		}
		a.failure, a.output = "", msg.Result.Response
		// A turn that ends without a status, or with COMPLETED, is as finished as one
		// that says SUCCESS; an error field always means failure.
		status := strings.ToUpper(msg.Result.Status)
		done := status == "" || status == "SUCCESS" || status == "COMPLETED"
		if !done || msg.Result.Error != "" {
			a.output = ""
			a.failure = msg.Result.Error
			if a.failure == "" {
				a.failure = "agy turn " + strings.TrimSpace(msg.Result.Status)
			}
			events = append(events, Event{Type: TypeError, Text: a.failure})
		}
	}
	return events, native
}

// SkillDirs implements SkillLister.
func (agyDriver) SkillDirs(home string) []string {
	return []string{filepath.Join(home, ".agents", "skills")}
}

// ProjectSkillDirs implements ProjectSkillLister.
func (agyDriver) ProjectSkillDirs(cwd string) []string {
	return []string{filepath.Join(cwd, ".agents", "skills")}
}

// ACP can fork at the current tip. An earlier message still needs
// the transcript copy path because ACP has no message boundary.
func (agyDriver) PlanFork(t ForkTarget, lookup ForkLookup) (ForkPlan, error) {
	switch t.Kind {
	case ForkEnd:
		return ForkPlan{}, nil
	case ForkAfter:
		if t.ID != "" {
			return ForkPlan{CopyThrough: t.ID}, nil
		}
	case ForkBefore:
		if lookup == nil {
			break
		}
		m, err := lookup()
		if err != nil {
			return ForkPlan{}, err
		}
		if m.Role != TypeUser {
			return ForkPlan{}, fmt.Errorf("%w: Agy can only branch at a prompt or reply", ErrUnsupported)
		}
		if m.PreviousReply == "" {
			return ForkPlan{Fresh: true}, nil
		}
		return ForkPlan{CopyThrough: m.PreviousReply}, nil
	}
	return ForkPlan{}, fmt.Errorf("%w: Agy needs a saved assistant reply", ErrUnsupported)
}
