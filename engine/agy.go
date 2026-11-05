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
)

func init() { Register(agyDriver{}) }

type agyDriver struct{}

func (agyDriver) ID() string          { return "agy" }
func (agyDriver) DisplayName() string { return "Antigravity CLI" }
func (agyDriver) Command() string     { return "agy" }

// SystemPrompt is off: agy has no argument for it, and writing it into the prompt would
// not be a system prompt. Only the tool-less agent file below can carry one.
func (agyDriver) Capabilities() Capabilities {
	return Capabilities{
		Steer:       SteerQueued,
		NoTools:     true,
		Efforts:     []string{"low", "medium", "high", "xhigh", "max"},
		ModelSwitch: true,
	}
}

// Models reads `agy models`, one model per line as ID and name separated by a tab. That
// layout comes from Senate's adapter; it has not been checked against a real agy.
func (agyDriver) Models(ctx context.Context, bin string, env []string) Catalog {
	data, err := runCatalog(ctx, bin, env, "models")
	if err != nil {
		return unavailable
	}
	catalog := Catalog{Source: "cli"}
	for _, line := range strings.Split(string(data), "\n") {
		id, name, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if ok && id != "" {
			catalog.Models = append(catalog.Models, Model{ID: id, Name: strings.TrimSpace(name)})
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
	// agy takes the prompt as an argument. A leading space keeps a prompt that
	// starts with a dash from being read as an option.
	if strings.HasPrefix(prompt, "-") {
		prompt = " " + prompt
	}
	args := []string{"--print", prompt, "--output-format", "stream-json"}
	if req.NoTools {
		args = append(args, "--agent", agyAgentName(req.SystemPrompt), "--disable-slash-commands")
	} else {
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
	caps := d.Capabilities()
	caps.SystemPrompt = req.NoTools
	req, err := checkRequest(d, caps, req)
	if err != nil {
		return nil, err
	}
	if req.NoTools && req.Adopt == nil {
		if err := writeAgyAgent(req); err != nil {
			return nil, err
		}
	}
	return oneShot(ctx, req, sink, agyArgs(req), "", &agyParser{started: map[int]bool{}})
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
	started   map[int]bool
	text      strings.Builder
	sawText   bool
	sawResult bool
	failure   string
	output    string
}

func (a *agyParser) Finish(procErr error) Result {
	result := Result{Output: a.output}
	switch {
	case a.failure != "":
		result.Err = errors.New(a.failure)
	case procErr != nil:
		result.Err = procErr
	case !a.sawResult:
		result.Err = errors.New("agy did not emit a result event")
	}
	return result
}

func (a *agyParser) flush(events []Event) []Event {
	if a.text.Len() == 0 {
		return events
	}
	events = append(events, Event{Type: TypeAssistant, Text: a.text.String()})
	a.text.Reset()
	a.sawText = true
	return events
}

func (a *agyParser) Feed(line []byte) (events []Event, native string) {
	var msg struct {
		Event          string `json:"event"`
		ConversationID string `json:"conversation_id"`
		Init           struct {
			ConversationID string `json:"conversation_id"`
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
			ToolInfo       struct {
				Name       string          `json:"name"`
				Parameters json.RawMessage `json:"parameters"`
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
	switch msg.Event {
	case "step_update":
		step := msg.Step
		if step.Type == "agent_response" {
			a.text.WriteString(step.TextDelta)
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
		callID := fmt.Sprintf("step-%d", step.Index)
		if !a.started[step.Index] {
			a.started[step.Index] = true
			events = append(events, Event{Type: TypeToolUse, Tool: name, CallID: callID, Input: step.ToolInfo.Parameters})
		}
		if step.State == "DONE" {
			events = append(events, Event{Type: TypeToolResult, Tool: name, CallID: callID})
		}
	case "result":
		a.sawResult = true
		events = a.flush(events)
		if !a.sawText && msg.Result.Response != "" {
			events = append(events, Event{Type: TypeAssistant, Text: msg.Result.Response})
		}
		a.failure, a.output = "", msg.Result.Response
		if msg.Result.Status != "SUCCESS" {
			a.output = ""
			a.failure = msg.Result.Error
			if a.failure == "" {
				a.failure = "agy turn " + msg.Result.Status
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
