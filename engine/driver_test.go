package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestCodexWriterConflictIsBusy: when the Codex app owns a thread, the send is
// refused, not the conversation. The ID stays valid and the error says why.
func TestCodexWriterConflictIsBusy(t *testing.T) {
	d, err := Lookup("codex")
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, d, "busy")
	req := h.request(false)
	req.Resume = "thread-1"
	o := h.run(req)
	if !errors.Is(o.result.Err, ErrSessionBusy) {
		t.Fatalf("Err = %v, want ErrSessionBusy", o.result.Err)
	}
	if errors.Is(o.result.Err, ErrSessionInvalid) {
		t.Fatal("a held writer must not condemn the session ID")
	}
	if !strings.Contains(o.result.Err.Error(), "active writer") {
		t.Fatalf("Err = %v, want the server's message kept", o.result.Err)
	}
}

func TestRegistry(t *testing.T) {
	ids := IDs()
	if !slices.IsSorted(ids) || !slices.Contains(ids, "claude") || !slices.Contains(ids, "codex") || !slices.Contains(ids, "agy") {
		t.Fatalf("IDs = %q", ids)
	}
	if len(All()) != len(ids) {
		t.Fatalf("All = %d drivers", len(All()))
	}
	if _, err := Lookup("nope"); err == nil || !strings.Contains(err.Error(), strings.Join(ids, ", ")) {
		t.Fatalf("err = %v", err)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("registering an ID twice must panic")
		}
	}()
	Register(claudeDriver{})
}

func TestDetect(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	d, err := Lookup("claude")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_CLI", "version")
	found, err := Detect(d, DetectParams{Override: bin})
	if err != nil {
		t.Fatal(err)
	}
	if found.Path != bin || found.Version != "1.2.3" {
		t.Fatalf("detection = %+v", found)
	}
	if _, err = Detect(d, DetectParams{Override: filepath.Join(t.TempDir(), "missing")}); err == nil {
		t.Fatal("a missing CLI must be an error")
	}
}

func TestClaudeRequestFields(t *testing.T) {
	d, _ := Lookup("claude")
	h := newHarness(t, d, "ok")
	req := h.request(false)
	req.Resume, req.Fork, req.SystemPrompt, req.NoTools = "old", true, "be brief", true
	if o := h.run(req); o.result.Err != nil || o.result.NativeID != fakeForkID {
		t.Fatalf("result = %+v", o.result)
	}
	for _, want := range []string{`"--resume" "old" "--fork-session"`, `"--system-prompt" "be brief"`, `"--tools" "" "--strict-mcp-config"`} {
		if !strings.Contains(h.logged(), want) {
			t.Fatalf("missing %s in:\n%s", want, h.logged())
		}
	}

	h = newHarness(t, d, "ok")
	req = h.request(true)
	missing := filepath.Join(t.TempDir(), "unavailable.png")
	req.Images = []string{missing}
	if o := h.run(req); o.result.Err != nil {
		t.Fatal(o.result.Err)
	}
	if !strings.Contains(h.logged(), missing) {
		t.Fatalf("the prompt does not name the image:\n%s", h.logged())
	}

	// A missing image cannot fall back to the Read tool in tools-off mode.
	h = newHarness(t, d, "ok")
	req = h.request(false)
	req.Images, req.NoTools = []string{missing}, true
	if _, err := d.Start(context.Background(), req, Sink{}); !errors.Is(err, ErrUnsupported) || h.logged() != "" {
		t.Fatalf("err = %v, log:\n%s", err, h.logged())
	}
}

func TestClaudeResumeRejectedOnlyOnStderr(t *testing.T) {
	p := claudeParser{resume: "old"}
	result := p.Finish(errors.New("exit status 1: No conversation found with session ID: old"))
	if !errors.Is(result.Err, ErrSessionInvalid) || !strings.HasPrefix(result.Err.Error(), "exit status 1") {
		t.Fatalf("Err = %v", result.Err)
	}
	// Someone else's ID in the text proves nothing about this one.
	p = claudeParser{resume: "old"}
	if result = p.Finish(errors.New("No conversation found with session ID: other")); errors.Is(result.Err, ErrSessionInvalid) {
		t.Fatalf("Err = %v", result.Err)
	}
}

func TestAgyNoToolsUsesAgentFile(t *testing.T) {
	d, _ := Lookup("agy")
	h := newHarness(t, d, "ok")
	req := h.request(false)
	req.NoTools, req.SystemPrompt = true, "be brief"
	if o := h.run(req); o.result.Err != nil {
		t.Fatal(o.result.Err)
	}
	name := agyAgentName("be brief")
	if !strings.Contains(h.logged(), `"--agent" "`+name+`"`) || strings.Contains(h.logged(), "dangerously") {
		t.Fatalf("args:\n%s", h.logged())
	}
	body, err := os.ReadFile(filepath.Join(h.cwd, ".agents", "agents", name+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "tools: []") || !strings.Contains(string(body), "be brief") {
		t.Fatalf("agent file:\n%s", body)
	}
}

func TestCodexRequestFields(t *testing.T) {
	d, _ := Lookup("codex")
	h := newHarness(t, d, "ok")
	req := h.request(false)
	req.SystemPrompt, req.Images = "be brief", []string{"/tmp/a.png"}
	if o := h.run(req); o.result.Err != nil {
		t.Fatal(o.result.Err)
	}
	for _, want := range []string{`"developerInstructions":"be brief"`, `"type":"localImage"`, `"path":"/tmp/a.png"`, `"sandbox":"workspace-write"`, `"approvalPolicy":"never"`} {
		if !strings.Contains(h.logged(), want) {
			t.Fatalf("missing %s in:\n%s", want, h.logged())
		}
	}
}

func TestCodexEffortIsMappedInResult(t *testing.T) {
	d, _ := Lookup("codex")
	h := newHarness(t, d, "ok")
	req := h.request(false)
	req.Effort = "max"
	if o := h.run(req); o.result.Effort != "xhigh" {
		t.Fatalf("result = %+v", o.result)
	}
}

func TestCodexNoToolsIsProvedFirst(t *testing.T) {
	codexVerified.Clear()
	d, _ := Lookup("codex")
	h := newHarness(t, d, "ok")
	req := h.request(false)
	req.NoTools, req.SystemPrompt = true, "be brief"
	if o := h.run(req); o.result.Err != nil || o.result.Output != fakeReply {
		t.Fatalf("result = %+v", o.result)
	}
	log := h.logged()
	for _, want := range []string{`"features.shell_tool=false"`, `model_catalog_json=`, `model_providers.oneagent_probe`, `"sandbox":"read-only"`, `"baseInstructions":"be brief"`, `"model":"` + fakeModel + `"`} {
		if !strings.Contains(log, want) {
			t.Fatalf("missing %s in:\n%s", want, log)
		}
	}
	if strings.Contains(log, "developerInstructions") {
		t.Fatalf("the system prompt went in twice:\n%s", log)
	}

	// A proved CLI is not probed again.
	h = newHarness(t, d, "ok")
	req = h.request(true)
	req.NoTools = true
	if o := h.run(req); o.result.Err != nil {
		t.Fatal(o.result.Err)
	}
	if strings.Contains(h.logged(), "oneagent_probe") {
		t.Fatalf("probed twice:\n%s", h.logged())
	}

	// A model with no stripped catalog entry would run with its default tools.
	h = newHarness(t, d, "ok")
	req = h.request(false)
	req.NoTools, req.Model = true, "other-model"
	if o := h.run(req); !errors.Is(o.result.Err, ErrUnsupported) {
		t.Fatalf("result = %+v", o.result)
	}
	if strings.Contains(h.logged(), "turn/start") {
		t.Fatalf("a turn started:\n%s", h.logged())
	}
}

func TestCodexNoToolsFailsClosedWhenToolsRemain(t *testing.T) {
	codexVerified.Clear()
	d, _ := Lookup("codex")
	h := newHarness(t, d, "tools")
	req := h.request(false)
	req.NoTools = true
	if o := h.run(req); !errors.Is(o.result.Err, ErrUnsupported) || !strings.Contains(o.result.Err.Error(), "tools") {
		t.Fatalf("result = %+v", o.result)
	}
	if h.logged() == "" {
		t.Fatal("the probe did not run")
	}
	for _, line := range strings.Split(h.logged(), "\n") {
		if strings.Contains(line, "args") && !strings.Contains(line, "oneagent_probe") {
			t.Fatalf("a real turn started after a failed probe:\n%s", line)
		}
	}
}

func TestAttachedCLIWithLingeringChildFinishes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script")
	}
	script := filepath.Join(t.TempDir(), "cli")
	body := "#!/bin/sh\nsleep 30 &\necho '{\"type\":\"result\",\"session_id\":\"s\",\"result\":\"done\"}'\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	d, _ := Lookup("claude")
	turn, err := d.Start(context.Background(), Request{Bin: script, Prompt: "hi"}, Sink{})
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	if result := waitResult(t, turn); result.Err != nil || result.Output != "done" {
		t.Fatalf("result = %+v", result)
	}
	if time.Since(began) > 2*pipeGrace {
		t.Fatalf("waited %v for a pipe the child still held", time.Since(began))
	}
}

func TestCodexServiceTier(t *testing.T) {
	codex, _ := Lookup("codex")
	h := newHarness(t, codex, "ok")
	req := h.request(false)
	req.ServiceTier = CodexFast
	if o := h.run(req); o.result.Err != nil {
		t.Fatalf("fast turn failed: %+v", o.result)
	}
	if !strings.Contains(h.logged(), `"serviceTierForTurn":"priority"`) {
		t.Fatalf("missing serviceTierForTurn in log:\n%s", h.logged())
	}

	req.ServiceTier = "turbo"
	if err := Check(codex, req); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("invalid tier err = %v, want ErrUnsupported", err)
	}
	claude, _ := Lookup("claude")
	req.ServiceTier = CodexFast
	if err := Check(claude, req); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("non-codex tier err = %v, want ErrUnsupported", err)
	}
}

func TestPermissionBypassRequiresExplicitLocalOptIn(t *testing.T) {
	for _, tc := range []struct {
		args func(Request) []string
		flag string
	}{
		{claudeArgs, "bypassPermissions"}, {agyArgs, "--dangerously-skip-permissions"}, {grokArgs, "--always-approve"},
	} {
		for _, req := range []Request{{}, {UnsafeBypass: true}, {UnsafeBypass: true, Interactive: true}, {UnsafeBypass: true, NoTools: true}} {
			got := slices.Contains(tc.args(req), tc.flag)
			if want := req.UnsafeBypass && !req.Interactive && !req.NoTools; got != want {
				t.Errorf("%s bypass=%v want %v", tc.flag, got, want)
			}
		}
	}
}

func TestCodexExplicitBypass(t *testing.T) {
	d, _ := Lookup("codex")
	h := newHarness(t, d, "ok")
	req := h.request(false)
	req.UnsafeBypass = true
	if o := h.run(req); o.result.Err != nil {
		t.Fatal(o.result.Err)
	}
	if !strings.Contains(h.logged(), `"sandbox":"danger-full-access"`) {
		t.Fatal("explicit local bypass was not applied")
	}
}
