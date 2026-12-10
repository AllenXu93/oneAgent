package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// versionScript is a stand-in CLI that answers --version and does nothing else.
func versionScript(t *testing.T, path, output string) string {
	t.Helper()
	body := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then printf '%s\\n' '" + output + "'; fi\n"
	if err := os.WriteFile(path, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestClaudeSystemPromptSnapshotByVersion adds the flag only where the CLI knows it.
// The check is cached per binary: changing the file and its modification time is what
// an upgrade looks like.
func TestClaudeSystemPromptSnapshotByVersion(t *testing.T) {
	dir := t.TempDir()
	path := versionScript(t, filepath.Join(dir, "claude"), "2.1.257 (Claude Code)")
	req := Request{Bin: path, SystemPrompt: "rules"}
	if args := claudeArgs(req); !slices.Contains(args, "--system-prompt-snapshot") {
		t.Fatalf("args = %q", args)
	}

	// The same binary, upgraded to one without the flag.
	versionScript(t, path, "2.1.256 (Claude Code)")
	upgrade := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(path, upgrade, upgrade); err != nil {
		t.Fatal(err)
	}
	if args := claudeArgs(req); slices.Contains(args, "--system-prompt-snapshot") {
		t.Fatalf("an old CLI got the flag: %q", args)
	}

	// A CLI that will not say gets the old behavior, not a flag it may reject.
	unknown := versionScript(t, filepath.Join(dir, "unknown"), "development build")
	if args := claudeArgs(Request{Bin: unknown, SystemPrompt: "rules"}); slices.Contains(args, "--system-prompt-snapshot") {
		t.Fatalf("an unknown version got the flag: %q", args)
	}
	// No system prompt, workspace rules, or runtime context means no flag at all.
	if args := claudeArgs(Request{Bin: unknown}); slices.Contains(args, "--system-prompt-snapshot") {
		t.Fatalf("an unused flag: %q", args)
	}

	// Resumed sessions carrying only RuntimeContext or WorkspaceRules must also
	// disable the first-turn system prompt snapshot on supporting CLIs.
	fresh := versionScript(t, filepath.Join(dir, "claude-new"), "2.1.257 (Claude Code)")
	for _, tc := range []struct {
		name string
		req  Request
		want bool
	}{
		{"runtime context only", Request{Bin: fresh, Resume: "s1", RuntimeContext: "[oneAgent Task Group]"}, true},
		{"workspace rules only", Request{Bin: fresh, Resume: "s1", WorkspaceRules: "Always test"}, true},
		{"none", Request{Bin: fresh, Resume: "s1"}, false},
	} {
		args := claudeArgs(tc.req)
		has := slices.Contains(args, "--system-prompt-snapshot")
		if has != tc.want {
			t.Fatalf("%s: --system-prompt-snapshot present=%v, want %v (args=%q)", tc.name, has, tc.want, args)
		}
	}
}

func TestVersionAtLeast(t *testing.T) {
	for _, c := range []struct {
		version string
		want    bool
	}{
		{"2.1.257", true},
		{"2.1.258", true},
		{"2.2.0", true},
		{"10.0.0", true},
		{"2.1.256", false},
		{"2.0.999", false},
		{"1.9.9", false},
		{"", false},
		{"development", false},
		{"2.1", false},
	} {
		if got := versionAtLeast(c.version, "2.1.257"); got != c.want {
			t.Errorf("%q newer than 2.1.257 = %v", c.version, got)
		}
	}
}

// A tool timeout loads Pi's bash extension, and the file goes away with the turn.
func TestPiToolTimeoutExtension(t *testing.T) {
	d, _ := Lookup("pi")
	h := newHarness(t, d, "ok")
	req := h.request(false)
	req.ToolTimeout = time.Minute
	if o := h.run(req); o.result.Err != nil {
		t.Fatal(o.result.Err)
	}
	log := h.logged()
	marker := `"--extension" "`
	i := strings.Index(log, marker)
	if i < 0 {
		t.Fatalf("no extension in:\n%s", log)
	}
	rest := log[i+len(marker):]
	path := rest[:strings.IndexByte(rest, '"')]
	if !strings.HasSuffix(path, ".mjs") {
		t.Fatalf("extension = %q", path)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the extension outlived the turn: %v", err)
	}

	// Tools-off mode loads no extensions at all.
	h = newHarness(t, d, "ok")
	req = h.request(false)
	req.NoTools, req.ToolTimeout = true, time.Minute
	if o := h.run(req); o.result.Err != nil {
		t.Fatal(o.result.Err)
	}
	if log = h.logged(); !strings.Contains(log, `"--no-extensions"`) || strings.Contains(log, marker) {
		t.Fatalf("tools-off args:\n%s", log)
	}
}

func TestPiToolTimeoutExtensionRemovedOnStartFailure(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	d, _ := Lookup("pi")
	req := Request{Bin: filepath.Join(tmp, "missing"), CWD: t.TempDir(), Prompt: "hello", ToolTimeout: time.Minute}
	if _, err := d.Start(context.Background(), req, Sink{}); err == nil {
		t.Fatal("a missing binary should fail")
	}
	files, err := os.ReadDir(tmp)
	if err != nil || len(files) != 0 {
		t.Fatalf("the extension was left behind: %v, %v", files, err)
	}
}

// The embedded extension keeps Pi's timeout unless the model set one.
func TestPiBashTimeoutArguments(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable")
	}
	path, err := preparePiBashTimeoutExtension(90)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	script := `
import assert from 'node:assert/strict';
import {pathToFileURL} from 'node:url';
const {default: extension} = await import(pathToFileURL(process.argv[1]));
let hook;
extension({on(name, fn) { assert.equal(name, 'tool_call'); hook = fn; }});
const missing = {toolName:'bash', input:{command:'sleep 100'}};
hook(missing); assert.equal(missing.input.timeout, 90);
const explicit = {toolName:'bash', input:{command:'sleep 100', timeout:180}};
hook(explicit); assert.equal(explicit.input.timeout, 180);
const other = {toolName:'read', input:{path:'notes.md'}};
hook(other); assert.equal(other.input.timeout, undefined);
// An invalid value the user gave stays for Pi's own validation to report.
const invalid = {toolName:'bash', input:{command:'pwd', timeout:0}};
hook(invalid); assert.equal(invalid.input.timeout, 0);
`
	cmd := exec.CommandContext(ctx, node, "--input-type=module", "-e", script, path)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("timeout arguments: %v\n%s", err, output)
	}
}

func TestDegradeUnsupportedRequest(t *testing.T) {
	d, _ := Lookup("agy")
	caps := d.Capabilities()
	base := Request{Prompt: "hello"}
	req := base
	req.SystemPrompt = "rules"
	if err := Check(d, req); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("system prompt without Degrade: %v", err)
	}
	req.Degrade = true
	got, err := checkRequest(d, caps, req)
	if err != nil || got.SystemPrompt != "" || got.Prompt != "[system]\nrules\n[/system]\n\nhello" {
		t.Fatalf("system prompt = %+v, %v", got, err)
	}

	// A resumed conversation already has its own history; the prompt is dropped, not
	// repeated as new input.
	req.Resume = "old"
	got, err = checkRequest(d, caps, req)
	if err != nil || got.SystemPrompt != "" || got.Prompt != "hello" {
		t.Fatalf("resumed system prompt = %+v, %v", got, err)
	}

	req = base
	req.Images, req.NoTools = []string{"/tmp/a.png", "/tmp/b.png"}, true
	if err := Check(d, req); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("tool-less images without Degrade: %v", err)
	}
	req.Degrade = true
	got, err = checkRequest(d, CapabilitiesFor(d, req), req)
	if err != nil || len(got.Images) != 0 || got.Prompt != "hello\n\nLocal image files:\n- /tmp/a.png\n- /tmp/b.png" {
		t.Fatalf("images = %+v, %v", got, err)
	}
}

// The degraded prompt reaches the CLI, not just checkRequest's copy of the request.
func TestDegradeReachesTheAgyPrompt(t *testing.T) {
	d, _ := Lookup("agy")
	h := newHarness(t, d, "acp-no-images")
	req := h.request(false)
	req.SystemPrompt, req.Images, req.Degrade = "rules", []string{"/tmp/a.png"}, true
	if o := h.run(req); o.result.Err != nil {
		t.Fatal(o.result.Err)
	}
	log := h.logged()
	if !strings.Contains(log, "[system]") || !strings.Contains(log, "rules") || !strings.Contains(log, "/tmp/a.png") {
		t.Fatalf("args:\n%s", log)
	}
}

func TestStderrTailKeepsLastLines(t *testing.T) {
	var text strings.Builder
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&text, "line %d\n", i)
	}
	got := lastLines(strings.TrimSpace(text.String()), stderrLines)
	lines := strings.Split(got, "\n")
	if len(lines) != stderrLines || lines[0] != "line 10" || lines[len(lines)-1] != "line 29" {
		t.Fatalf("tail = %q", got)
	}
	var buffer tailBuffer
	_, _ = buffer.Write([]byte(strings.Repeat("x", tailBytes+100)))
	if len(buffer.data) != tailBytes {
		t.Fatalf("buffer kept %d bytes", len(buffer.data))
	}
}

func TestAgyRequiresImageContentForCopiedHistory(t *testing.T) {
	d, _ := Lookup("agy")
	h := newHarness(t, d, "acp-no-images")
	req := h.request(false)
	req.Images = []string{"/tmp/saved-image.png"}
	req.RequireImageContent, req.Degrade = true, true
	if _, err := d.Start(context.Background(), req, Sink{}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("fallback with copied image bytes required: %v", err)
	}
	if strings.Contains(h.logged(), req.Images[0]) {
		t.Fatal("substituted the file path for unavailable image support")
	}
	req.NoTools = true
	if err := Check(d, req); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("validated image history in text-only mode: %v", err)
	}
}
