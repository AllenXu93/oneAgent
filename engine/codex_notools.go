package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Codex has no switch for "no tools", so a tool-less turn strips every tool source
// from its configuration and model catalog. Whether that is enough depends on the
// installed CLI, so it is proved once per CLI against a local model endpoint, and any
// doubt is an error rather than a turn with tools. Adapted from Senate
// daemon/engine/codex_judge.go and codex_judge_probe.go.
var codexNoToolsSettings = []string{
	"mcp_servers={}", "features.plugins=false", "features.apps=false",
	"features.shell_tool=false", "features.multi_agent=false", "features.multi_agent_v2=false",
	"features.code_mode=false", "features.tool_search=false", "features.tool_suggest=false",
	"features.image_generation=false", "features.request_permissions_tool=false",
	"features.stable_environment_tools=false", "features.deferred_executor=false",
	"features.token_budget=false", "features.send_message_to_user_async=false",
	"features.current_time_reminder=false", "features.sleep_tool=false", "features.view_image=false",
	"features.hooks=false", "tools.update_plan.enabled=false",
	"tools.experimental_request_user_input.enabled=false", `web_search="disabled"`,
	"project_doc_max_bytes=0",
}

const codexProbeWait = 25 * time.Second

// codexVerified remembers the CLIs and configurations that passed the probe.
var codexVerified sync.Map

type codexNoTools struct {
	args    []string
	models  map[string]bool // only these have a catalog entry without tools
	cleanup func()
}

// prepareCodexNoTools writes the stripped catalog and gives the arguments that use it.
func prepareCodexNoTools(ctx context.Context, req Request, verify bool) (*codexNoTools, error) {
	refuse := func(err error) (*codexNoTools, error) {
		return nil, fmt.Errorf("%w: codex in tools-off mode: %v", ErrUnsupported, err)
	}
	run := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, req.Bin, args...)
		cmd.Env = req.Env
		return cmd.Output()
	}
	version, err := run("--version")
	if err != nil {
		return refuse(err)
	}
	data, err := run("debug", "models", "--bundled")
	if err != nil {
		return refuse(err)
	}
	var catalog struct {
		Models []map[string]any `json:"models"`
	}
	if err = json.Unmarshal(data, &catalog); err != nil {
		return refuse(err)
	}
	if len(catalog.Models) == 0 {
		return refuse(errors.New("the model catalog is empty"))
	}
	models := map[string]bool{}
	for _, model := range catalog.Models {
		if slug, ok := model["slug"].(string); ok && slug != "" {
			models[slug] = true
		}
		model["experimental_supported_tools"] = []string{}
		model["apply_patch_tool_type"] = nil
		model["supports_search_tool"] = false
		model["tool_mode"] = "standard"
	}
	if data, err = json.Marshal(catalog); err != nil {
		return nil, err
	}
	if verify {
		if err = verifyCodexNoTools(ctx, req, string(version)+string(data), models); err != nil {
			return refuse(err)
		}
	}
	dir, cleanup := req.Dir, func() {}
	if dir == "" {
		if dir, err = os.MkdirTemp("", "oneagent-codex-"); err != nil {
			return nil, err
		}
		cleanup = func() { _ = os.RemoveAll(dir) }
	}
	path := filepath.Join(dir, "codex-models.json")
	if err = os.WriteFile(path, data, 0600); err != nil {
		cleanup()
		return nil, err
	}
	quoted, err := json.Marshal(path)
	if err != nil {
		cleanup()
		return nil, err
	}
	var args []string
	for _, setting := range append(slices.Clone(codexNoToolsSettings), "model_catalog_json="+string(quoted)) {
		args = append(args, "-c", setting)
	}
	return &codexNoTools{args: args, models: models, cleanup: cleanup}, nil
}

// codexDefaultModel asks the app-server to resolve the active configuration.
func codexDefaultModel(ctx context.Context, rpc *rpcConn) (string, error) {
	var configured struct {
		Config struct {
			Model string `json:"model"`
		} `json:"config"`
	}
	if err := rpc.call(ctx, "config/read", map[string]any{}, &configured); err != nil {
		return "", fmt.Errorf("%w: cannot determine codex's default model: %v", ErrUnsupported, err)
	}
	if configured.Config.Model != "" {
		return configured.Config.Model, nil
	}
	var listed struct {
		Data []struct {
			ID        string `json:"id"`
			IsDefault bool   `json:"isDefault"`
		} `json:"data"`
	}
	if err := rpc.call(ctx, "model/list", map[string]any{}, &listed); err != nil {
		return "", fmt.Errorf("%w: cannot determine codex's default model: %v", ErrUnsupported, err)
	}
	for _, entry := range listed.Data {
		if entry.IsDefault {
			return entry.ID, nil
		}
	}
	return "", nil
}

// codexNoToolsModel settles the model up front: one missing from the stripped catalog
// would run with its default tools.
func codexNoToolsModel(ctx context.Context, rpc *rpcConn, model string, allowed map[string]bool) (string, error) {
	if model == "" {
		var err error
		model, err = codexDefaultModel(ctx, rpc)
		if err != nil {
			return "", err
		}
	}
	if !allowed[model] {
		return "", fmt.Errorf("%w: codex model %q is not in the no-tools catalog", ErrUnsupported, model)
	}
	return model, nil
}

func verifyCodexNoTools(ctx context.Context, req Request, fingerprint string, models map[string]bool) error {
	bin, err := filepath.Abs(req.Bin)
	if err != nil {
		return err
	}
	info, err := os.Stat(bin)
	if err != nil {
		return err
	}
	settings := strings.Join(codexNoToolsSettings, "\n")
	key := sha256.Sum256(fmt.Appendf(nil, "%s:%d:%d:%s:%s", bin, info.Size(), info.ModTime().UnixNano(), settings, fingerprint))
	if _, ok := codexVerified.Load(key); ok {
		return nil
	}
	names := make([]string, 0, len(models))
	for name := range models {
		names = append(names, name)
	}
	if len(names) == 0 {
		return errors.New("the model catalog has no usable model")
	}
	slices.Sort(names)
	if err = probeCodexNoTools(ctx, req, names[0]); err != nil {
		return err
	}
	codexVerified.Store(key, true)
	return nil
}

// probeCodexNoTools uses synthetic responses only, so no account is involved. It watches
// for tools=[] on a new and a resumed session, and checks that an injected shell call
// cannot create a file.
func probeCodexNoTools(ctx context.Context, req Request, model string) error {
	root, err := os.MkdirTemp("", "oneagent-codex-probe-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	canary := filepath.Join(root, "unexpected-execution")
	server := &codexProbeServer{canary: canary}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	httpServer := &http.Server{Handler: server}
	go func() { _ = httpServer.Serve(listener) }()
	defer httpServer.Close()

	provider := "oneagent_probe"
	args := []string{
		"-c", `model_provider="` + provider + `"`,
		"-c", `model_providers.` + provider + `={name="oneagent local probe",base_url="http://` + listener.Addr().String() + `",wire_api="responses",requires_openai_auth=false,supports_websockets=false}`,
	}
	ctx, cancel := context.WithTimeout(ctx, codexProbeWait)
	defer cancel()
	// Start from a fresh request: a probe must never inherit Resume, Fork or
	// ForkAt and touch the user's source conversation.
	probe := Request{Bin: req.Bin, Env: req.Env, CWD: root, Model: model, NoTools: true, SystemPrompt: "Answer OK.", Prompt: "Answer OK."}
	first, err := runCodexProbeTurn(ctx, probe, args)
	if err != nil {
		return fmt.Errorf("new-session probe failed: %w", err)
	}
	if first.NativeID == "" || first.Output != codexProbeReply {
		return fmt.Errorf("unexpected new-session probe result: %+v", first)
	}
	probe.Resume = first.NativeID
	second, err := runCodexProbeTurn(ctx, probe, args)
	if err != nil {
		return fmt.Errorf("resume probe failed: %w", err)
	}
	if second.NativeID != first.NativeID || second.Output != codexProbeReply {
		return fmt.Errorf("unexpected resume probe result: %+v", second)
	}
	if _, err = os.Stat(canary); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("a fake tool call ran, or its absence could not be confirmed: %v", err)
	}
	return server.verdict()
}

func runCodexProbeTurn(ctx context.Context, req Request, args []string) (Result, error) {
	turn, err := startCodex(ctx, req, Sink{}, args, false)
	if err != nil {
		return Result{}, err
	}
	result := <-turn.Done
	return result, result.Err
}

const codexProbeReply = "OK"

// codexProbeServer answers as the Responses API: first with a shell call the CLI must
// not run, then with a plain message.
type codexProbeServer struct {
	canary   string
	mu       sync.Mutex
	requests int
	failure  error
}

func (s *codexProbeServer) verdict() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		return s.failure
	}
	if s.requests < 3 {
		return fmt.Errorf("incomplete probe: the model received only %d requests", s.requests)
	}
	return nil
}

func (s *codexProbeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var body struct {
		Tools []json.RawMessage `json:"tools"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		s.failure = err
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if r.Header.Get("Authorization") != "" {
		s.failure = errors.New("the local probe unexpectedly carried credentials")
	}
	if len(body.Tools) != 0 {
		s.failure = fmt.Errorf("the CLI exposed %d tools", len(body.Tools))
	}
	s.requests++
	id := fmt.Sprintf("resp-%d", s.requests)
	var item map[string]any
	if s.requests == 1 {
		args, _ := json.Marshal(map[string]any{"cmd": "touch '" + s.canary + "'"})
		item = map[string]any{"id": "call-probe", "type": "function_call", "name": "exec_command", "call_id": "call-probe", "arguments": string(args)}
	} else {
		item = map[string]any{"id": "msg-" + id, "type": "message", "role": "assistant", "content": []map[string]string{{"type": "output_text", "text": codexProbeReply}}}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, event := range []map[string]any{
		{"type": "response.created", "response": map[string]any{"id": id}},
		{"type": "response.output_item.done", "output_index": 0, "item": item},
		{"type": "response.completed", "response": map[string]any{"id": id, "output": []any{}, "usage": map[string]int{"input_tokens": 1, "output_tokens": 1, "total_tokens": 2}}},
	} {
		data, _ := json.Marshal(event)
		fmt.Fprintf(w, "data: %s\n\n", data)
	}
}
