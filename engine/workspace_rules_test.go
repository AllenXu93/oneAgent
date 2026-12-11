package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewTurnDeliversWorkspaceRulesToCLI(t *testing.T) {
	const rules = "WORKSPACE_RULES_MARKER"
	for _, tt := range []struct {
		name string
		cli  string
		mode string
		wire string
	}{
		{"Codex app-server", "codex", "ok", `"developerInstructions":"WORKSPACE_RULES_MARKER"`},
		{"Claude stream-json", "claude", "ok", `"--append-system-prompt" "WORKSPACE_RULES_MARKER"`},
		{"Pi RPC", "pi", "ok", `"--append-system-prompt" "WORKSPACE_RULES_MARKER"`},
		{"Grok ACP", "grok", "ok", `"rules":"WORKSPACE_RULES_MARKER"`},
		{"AGY ACP", "agy", "ok", `<oneagent-task-context>\nWORKSPACE_RULES_MARKER\n</oneagent-task-context>`},
		{"AGY print fallback", "agy", "legacy", `workspace-rules"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			driver, err := Lookup(tt.cli)
			if err != nil {
				t.Fatal(err)
			}
			h := newHarness(t, driver, tt.mode)
			req := h.request(true)
			req.WorkspaceRules = rules
			if result := h.run(req).result; result.Err != nil {
				t.Fatal(result.Err)
			}
			wire := h.logged()
			// JSON encodes the ACP prompt's angle brackets.
			wire = strings.NewReplacer(`\u003c`, "<", `\u003e`, ">").Replace(wire)
			if !strings.Contains(wire, tt.wire) {
				t.Fatalf("CLI request missing %q in %s", tt.wire, wire)
			}
			if tt.cli == "agy" && tt.mode == "ok" {
				for _, line := range strings.Split(h.logged(), "\n") {
					body, ok := strings.CutPrefix(line, "rpc ")
					if !ok || !strings.Contains(body, `"method":"session/prompt"`) {
						continue
					}
					var prompt struct {
						Params struct {
							Prompt []struct{ Text string }
						}
					}
					if err := json.Unmarshal([]byte(body), &prompt); err != nil || len(prompt.Params.Prompt) != 1 {
						t.Fatalf("invalid ACP prompt: %s", body)
					}
					if got := agyUserText(prompt.Params.Prompt[0].Text); got != req.Prompt {
						t.Fatalf("native transcript user message = %q, want %q", got, req.Prompt)
					}
				}
			}
			if tt.mode == "legacy" {
				data, err := os.ReadFile(filepath.Join(req.Dir, "workspace-rules", "AGENTS.md"))
				if err != nil || string(data) != rules {
					t.Fatalf("print AGENTS.md: %q %v", data, err)
				}
			}
		})
	}
}

func TestResumedTurnDeliversRuntimeContextToAgyAndClaude(t *testing.T) {
	const runtimeCtx = "[oneAgent Task Group]\ntask_root: mac:codex:r1"
	for _, tt := range []struct {
		name string
		cli  string
		mode string
		want []string
	}{
		{"AGY ACP resume", "agy", "ok", []string{`<oneagent-task-context>\n[oneAgent Task Group]\ntask_root: mac:codex:r1\n</oneagent-task-context>`}},
		{"AGY print fallback resume", "agy", "legacy", []string{`<oneagent-task-context>`, `task_root: mac:codex:r1`}},
		{"Claude resume", "claude", "ok", []string{`"--append-system-prompt"`, `task_root: mac:codex:r1`}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			driver, err := Lookup(tt.cli)
			if err != nil {
				t.Fatal(err)
			}
			h := newHarness(t, driver, tt.mode)
			req := h.request(true)
			req.Resume = "existing-session-1"
			req.RuntimeContext = runtimeCtx
			if result := h.run(req).result; result.Err != nil {
				t.Fatal(result.Err)
			}
			wire := strings.NewReplacer(`\u003c`, "<", `\u003e`, ">").Replace(h.logged())
			for _, w := range tt.want {
				if !strings.Contains(wire, w) {
					t.Fatalf("CLI request missing %q in %s", w, wire)
				}
			}
		})
	}
}
