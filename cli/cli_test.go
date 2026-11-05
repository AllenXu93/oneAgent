//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/internal/fakecli"
	sess "github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/postgres"
)

// The CLI spawns os.Executable, which is this test binary.
func TestMain(m *testing.M) {
	OpenStore = func(ctx context.Context, url string) (store.Store, error) { return postgres.Open(ctx, url) }
	if len(os.Args) > 2 && os.Args[1] == "embedded" {
		SelfArgs = []string{"embedded"}
		os.Exit(Main(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "__worker", "run", "session":
			os.Exit(Main(os.Args[1:], os.Stdout, os.Stderr))
		}
	}
	os.Exit(m.Run())
}

type harness struct {
	t           *testing.T
	state, args string
	fake        string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	// The socket directory comes from TMPDIR, so keep it short.
	dir, err := os.MkdirTemp("", "oa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	h := &harness{t: t, state: filepath.Join(dir, "state"), args: filepath.Join(dir, "args"), fake: filepath.Join(dir, "claude")}
	if err = os.WriteFile(h.fake, []byte(fakecli.Claude), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_ARGS", h.args)
	return h
}

// main runs a command exactly as written, with no added options.
func (h *harness) main(args ...string) (string, int) {
	h.t.Helper()
	var stdout, stderr bytes.Buffer
	code := Main(args, &stdout, &stderr)
	return stdout.String() + stderr.String(), code
}

func (h *harness) cli(args ...string) (string, int) {
	h.t.Helper()
	var stdout, stderr bytes.Buffer
	words := 1
	if args[0] == "session" {
		words = 2
	}
	full := append(append(slices.Clone(args[:words]), "--state-dir", h.state, "--json"), args[words:]...)
	code := Main(full, &stdout, &stderr)
	return stdout.String() + stderr.String(), code
}

func (h *harness) run(prompt string) sess.Session {
	h.t.Helper()
	out, code := h.cli("run", "--engine", "claude", "--bin", h.fake, "--cwd", filepath.Dir(h.fake), "--", prompt)
	if code != 0 {
		h.t.Fatalf("run: %s", out)
	}
	var session sess.Session
	if err := json.Unmarshal([]byte(out), &session); err != nil {
		h.t.Fatalf("run output %q: %v", out, err)
	}
	return session
}

func (h *harness) waitFor(id, status string) sess.Session {
	h.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		out, code := h.cli("session", "show", id)
		if code != 0 {
			h.t.Fatalf("show: %s", out)
		}
		var session sess.Session
		if err := json.Unmarshal([]byte(out), &session); err != nil {
			h.t.Fatal(err)
		}
		if session.Status == status {
			return session
		}
		last = out
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatalf("session never reached %s, last: %s", status, last)
	return sess.Session{}
}

func (h *harness) transcript(id string) store.Transcript {
	h.t.Helper()
	out, code := h.cli("session", "read", id)
	if code != 0 {
		h.t.Fatalf("read: %s", out)
	}
	var got store.Transcript
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		h.t.Fatal(err)
	}
	return got
}

func TestRunReadSendResume(t *testing.T) {
	h := newHarness(t)
	session := h.run("first")
	finished := h.waitFor(session.ID, sess.StatusDone)
	if finished.NativeID != "native-1" {
		t.Fatalf("native id = %q", finished.NativeID)
	}
	got := h.transcript(session.ID)
	if len(got.Events) != 2 || got.Events[0].Text != "first" || got.Events[1].Text != "echo first" {
		t.Fatalf("events = %+v", got.Events)
	}

	if out, code := h.cli("session", "send", session.ID, "second"); code != 0 || !strings.Contains(out, "started") {
		t.Fatalf("send: %s", out)
	}
	deadline := time.Now().Add(15 * time.Second)
	var after []byte
	for time.Now().Before(deadline) {
		out, _ := h.cli("session", "read", "--after", jsonInt(got.Next), session.ID)
		if strings.Contains(out, "echo second") {
			after = []byte(out)
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if after == nil {
		t.Fatal("second turn never appeared after the cursor")
	}
	args, err := os.ReadFile(h.args)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSpace(string(args)), "\n"); len(lines) != 2 || !strings.Contains(lines[1], "--resume native-1") {
		t.Fatalf("argv = %q", args)
	}
}

func TestStopEndsRunningTurn(t *testing.T) {
	h := newHarness(t)
	session := h.run("hang")
	h.waitFor(session.ID, sess.StatusWorking)
	out, code := h.cli("session", "stop", session.ID)
	if code != 0 || !strings.Contains(out, sess.StatusStopped) {
		t.Fatalf("stop: %s", out)
	}
	if out, code = h.cli("session", "send", session.ID, "more"); code == 0 {
		t.Fatalf("send after stop succeeded: %s", out)
	}
}

// Claude takes a message into the running turn, unless the message switches the model:
// that can only apply to the next turn.
func TestSendWhileWorkingIsSteeredOrQueued(t *testing.T) {
	h := newHarness(t)
	session := h.run("hang")
	h.waitFor(session.ID, sess.StatusWorking)
	// The worker listens before it records its PID, so this send reaches it.
	for i := 0; i < 500 && h.waitFor(session.ID, sess.StatusWorking).WorkerPID == 0; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	// The turn takes steers once the CLI has printed its first line, which names the session.
	for i := 0; i < 500; i++ {
		if out, _ := h.cli("session", "show", session.ID); strings.Contains(out, "native-1") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	out, code := h.cli("session", "send", session.ID, "now")
	if code != 0 || !strings.Contains(out, "steered") {
		t.Fatalf("send: %s", out)
	}
	out, code = h.cli("session", "send", "--model", "haiku", session.ID, "later")
	if code != 0 || !strings.Contains(out, "queued") {
		t.Fatalf("send with a model: %s", out)
	}
	if _, code = h.cli("session", "stop", session.ID); code != 0 {
		t.Fatal("stop failed")
	}
}

func TestFailedTurnIsReported(t *testing.T) {
	h := newHarness(t)
	session := h.run("fail")
	failed := h.waitFor(session.ID, sess.StatusFailed)
	if failed.Error != "boom" {
		t.Fatalf("error = %q", failed.Error)
	}
}

func TestResumeRefusedWhileLive(t *testing.T) {
	h := newHarness(t)
	session := h.run("hang")
	h.waitFor(session.ID, sess.StatusWorking)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		out, _ := h.cli("session", "show", session.ID)
		if strings.Contains(out, "native-1") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	out, code := h.cli("run", "--engine", "claude", "--bin", h.fake, "--resume", "native-1", "--", "x")
	if code == 0 || !strings.Contains(out, session.ID) {
		t.Fatalf("resume: %s", out)
	}
	_, _ = h.cli("session", "stop", session.ID)
}

// waitForText polls until a transcript event carries the text.
func (h *harness) waitForText(id, text string) {
	h.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		for _, event := range h.transcript(id).Events {
			if event.Text == text {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatalf("transcript never showed %q", text)
}

// A host passes its subcommand's arguments to Main; workers must find their way back.
func TestEmbeddedInAnotherProgram(t *testing.T) {
	SelfArgs = []string{"embedded"}
	defer func() { SelfArgs = nil }()
	h := newHarness(t)
	session := h.run("first")
	if finished := h.waitFor(session.ID, sess.StatusDone); finished.NativeID != "native-1" {
		t.Fatalf("native id = %q", finished.NativeID)
	}
}

func TestEffortIsPassedOnEveryTurn(t *testing.T) {
	h := newHarness(t)
	out, code := h.cli("run", "--engine", "claude", "--bin", h.fake, "--effort", "xhigh", "--", "first")
	if code != 0 {
		t.Fatalf("run: %s", out)
	}
	var session sess.Session
	if err := json.Unmarshal([]byte(out), &session); err != nil {
		t.Fatal(err)
	}
	h.waitFor(session.ID, sess.StatusDone)
	if out, code = h.cli("session", "send", session.ID, "second"); code != 0 {
		t.Fatalf("send: %s", out)
	}
	h.waitForText(session.ID, "echo second")
	args, err := os.ReadFile(h.args)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(args), "--effort xhigh") != 2 {
		t.Fatalf("argv = %q", args)
	}
	if out, code = h.cli("run", "--engine", "claude", "--bin", h.fake, "--effort", "extreme", "--", "x"); code == 0 {
		t.Fatalf("bad effort accepted: %s", out)
	}
}

func TestResumeRefusedWhenFileWasJustWritten(t *testing.T) {
	h := newHarness(t)
	claudeDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	path := filepath.Join(claudeDir, "projects", "p", "manual-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"run", "--engine", "claude", "--bin", h.fake, "--resume", "manual-1"}
	out, code := h.cli(append(args, "--", "x")...)
	if code == 0 || !strings.Contains(out, "--force") {
		t.Fatalf("recent file accepted: %s", out)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	out, code = h.cli(append(args, "--", "fail")...)
	if code != 0 {
		t.Fatalf("quiet file refused: %s", out)
	}
	var first sess.Session
	if err := json.Unmarshal([]byte(out), &first); err != nil {
		t.Fatal(err)
	}
	finished := h.waitFor(first.ID, sess.StatusFailed)
	// Our own finished session now owns its native ID, so a fresh write is no reason
	// to refuse. The fake CLI answers with its own ID, as a resumed Claude can.
	nativePath := filepath.Join(filepath.Dir(path), finished.NativeID+".jsonl")
	if err := os.WriteFile(nativePath, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out, code = h.cli("run", "--engine", "claude", "--bin", h.fake, "--resume", finished.NativeID, "--", "fail")
	if code != 0 {
		t.Fatalf("own finished session refused: %s", out)
	}
	var second sess.Session
	if err := json.Unmarshal([]byte(out), &second); err != nil {
		t.Fatal(err)
	}
	h.waitFor(second.ID, sess.StatusFailed)
	if err := os.Chtimes(path, time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	h2 := newHarness(t)
	out, code = h2.cli(append([]string{"run", "--engine", "claude", "--bin", h2.fake, "--resume", "manual-1", "--force"}, "--", "fail")...)
	if code != 0 {
		t.Fatalf("--force refused: %s", out)
	}
	var third sess.Session
	if err := json.Unmarshal([]byte(out), &third); err != nil {
		t.Fatal(err)
	}
	h2.waitFor(third.ID, sess.StatusFailed)
}

func TestVersion(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Main([]string{"version"}, &stdout, &stderr); code != 0 || !strings.HasPrefix(stdout.String(), "oneagent ") {
		t.Fatalf("version: %d %s %s", code, stdout.String(), stderr.String())
	}
}

func TestApprovalOnlyAcceptsBypass(t *testing.T) {
	h := newHarness(t)
	if out, code := h.cli("run", "--engine", "claude", "--bin", h.fake, "--approval", "ask", "--", "x"); code == 0 {
		t.Fatalf("approval accepted: %s", out)
	}
}

func jsonInt(n int64) string {
	data, _ := json.Marshal(n)
	return string(data)
}

func TestSessionCommandLayout(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Main([]string{"session"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "oneagent session list") {
		t.Fatalf("session without a command: %d %s", code, stdout.String())
	}
	// The old top-level commands are gone, with no alias.
	for _, args := range [][]string{{"list"}, {"show", "x"}, {"read", "x"}, {"send", "x", "y"}, {"stop", "x"}, {"session", "nope"}} {
		stderr.Reset()
		if code := Main(args, &stdout, &stderr); code == 0 || !strings.Contains(stderr.String(), "未知命令") {
			t.Fatalf("%v accepted: %d %s", args, code, stderr.String())
		}
	}
}

func TestSetAndSendSwitchFromTheCommandLine(t *testing.T) {
	h := newHarness(t)
	session := h.run("first")
	h.waitFor(session.ID, sess.StatusDone)

	if out, code := h.cli("session", "set", session.ID); code == 0 {
		t.Fatalf("set with nothing to set: %s", out)
	}
	out, code := h.cli("session", "set", "--model", "haiku", "--effort", "high", session.ID)
	var set sess.Session
	if code != 0 || json.Unmarshal([]byte(out), &set) != nil || set.Model != "haiku" || set.Effort != "high" {
		t.Fatalf("set: %d %s", code, out)
	}
	if out, code = h.cli("session", "send", "--model", "sonnet", session.ID, "second"); code != 0 || !strings.Contains(out, "started") {
		t.Fatalf("send: %s", out)
	}
	h.waitForText(session.ID, "echo second")
	lines := strings.Split(strings.TrimSpace(h.argv()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[1], "--model sonnet") || !strings.Contains(lines[1], "--effort high") {
		t.Fatalf("argv = %q", lines)
	}
	if out, code = h.cli("session", "send", "--effort", "extreme", session.ID, "third"); code == 0 {
		t.Fatalf("bad effort accepted: %s", out)
	}
}

func (h *harness) argv() string {
	data, err := os.ReadFile(h.args)
	if err != nil {
		h.t.Fatal(err)
	}
	return string(data)
}

func TestCLIModelsCommand(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	var stdout, stderr bytes.Buffer
	if code := Main([]string{"cli", "models", "--json", "claude"}, &stdout, &stderr); code != 0 {
		t.Fatalf("models: %s", stderr.String())
	}
	var got struct {
		CLI    string `json:"cli"`
		Source string `json:"source"`
		Models []struct {
			ID string `json:"id"`
		} `json:"models"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil || got.CLI != "claude" || got.Source != "builtin" || len(got.Models) != 4 || got.Models[0].ID != "opus" {
		t.Fatalf("models = %s (%v)", stdout.String(), err)
	}
	stdout.Reset()
	if code := Main([]string{"cli", "models", "claude"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "来源: builtin") || !strings.Contains(stdout.String(), "haiku") {
		t.Fatalf("table: %s", stdout.String())
	}
	for _, args := range [][]string{{"cli", "models"}, {"cli", "models", "nope"}, {"cli", "nope"}} {
		stderr.Reset()
		if code := Main(args, &stdout, &stderr); code == 0 {
			t.Fatalf("%v accepted", args)
		}
	}
}

func TestCompactFromTheCommandLine(t *testing.T) {
	h := newHarness(t)
	session := h.run("first")
	h.waitFor(session.ID, sess.StatusDone)
	out, code := h.cli("session", "compact", session.ID)
	if code != 0 || !strings.Contains(out, "started") {
		t.Fatalf("compact: %s", out)
	}
	h.waitForText(session.ID, "压缩完成: 900 → 90 tokens")
	if out, code = h.cli("session", "compact"); code == 0 {
		t.Fatalf("compact without a session: %s", out)
	}
	if out, code = h.cli("session", "compact", "not-a-valid-id"); code == 0 {
		t.Fatalf("compact of nothing: %s", out)
	}
}

// fakeTools puts fake CLIs on a PATH of their own and returns it. A fake npm leaves a
// mark when it is run, which no dry run may do.
func fakeTools(t *testing.T, tools map[string]string) (dir string) {
	t.Helper()
	dir = t.TempDir()
	for name, body := range tools {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	return dir
}

func TestCLIListInstallUpgradeUsage(t *testing.T) {
	marks := filepath.Join(t.TempDir(), "marks")
	t.Setenv("MARKS", marks)
	fakeTools(t, map[string]string{
		"npm":    `echo "$@" >> "$MARKS"`,
		"pi":     `if [ "$1" = "--version" ]; then echo "pi 1.5.0"; else echo "$0 $@" >> "$MARKS"; fi`,
		"claude": `if [ "$1" = "--version" ]; then echo "claude 2.1"; exit 0; fi; printf '%s\n' '{"is_error":false,"result":"You are currently using your subscription to power it\n\nCurrent session: 35% used · resets Nov 5, 11:39am (Asia/Singapore)"}'`,
	})
	call := func(args ...string) (string, int) {
		var stdout, stderr bytes.Buffer
		code := Main(args, &stdout, &stderr)
		return stdout.String() + stderr.String(), code
	}
	marked := func() string { data, _ := os.ReadFile(marks); return string(data) }

	out, code := call("cli", "list")
	if code != 0 || !strings.Contains(out, "pi") || strings.Contains(out, "codex") {
		t.Fatalf("list: %s", out)
	}
	if out, code = call("cli", "list", "--all"); code != 0 || !strings.Contains(out, "未安装") || !strings.Contains(out, "npm install -g @openai/codex") || !strings.Contains(out, "claude 2.1") {
		t.Fatalf("list --all: %s", out)
	}

	// A dry run says what it would do and does nothing.
	if out, code = call("cli", "install", "--dry-run", "codex"); code != 0 || !strings.Contains(out, "运行: npm install -g @openai/codex") || marked() != "" {
		t.Fatalf("install --dry-run: %s (marks %q)", out, marked())
	}
	if out, code = call("cli", "upgrade", "--dry-run", "pi"); code != 0 || !strings.Contains(out, "运行: pi update") || marked() != "" {
		t.Fatalf("upgrade --dry-run: %s (marks %q)", out, marked())
	}
	if out, code = call("cli", "install", "--dry-run", "pi"); code == 0 || !strings.Contains(out, "已安装") {
		t.Fatalf("installing an installed CLI: %s", out)
	}
	// For real, the command runs and its output reaches the terminal.
	if out, code = call("cli", "install", "codex"); code != 0 || !strings.Contains(out, "运行: npm install -g @openai/codex") || marked() != "install -g @openai/codex\n" {
		t.Fatalf("install: %s (marks %q)", out, marked())
	}
	if out, code = call("cli", "install", "--json", "--dry-run", "codex"); code != 0 || !strings.Contains(out, `"dry_run":true`) || strings.Contains(out, "运行:") {
		t.Fatalf("install --json: %s", out)
	}

	out, code = call("cli", "usage")
	if code != 0 || !strings.Contains(out, "claude: subscription") || !strings.Contains(out, "Current session: 已用 35%") || !strings.Contains(out, "pi: 不支持") {
		t.Fatalf("usage: %s", out)
	}
	if out, code = call("cli", "usage", "--json", "claude"); code != 0 || !strings.Contains(out, `"used_percent":35`) {
		t.Fatalf("usage --json: %s", out)
	}
	if out, code = call("cli", "usage", "codex"); code != 0 || !strings.Contains(out, "失败: 没有安装") {
		t.Fatalf("usage of a missing CLI: %s", out)
	}

	// Without npm there is nothing to install with, and the message says why.
	fakeTools(t, nil)
	if out, code = call("cli", "install", "--dry-run", "pi"); code == 0 || !strings.Contains(out, "Node.js") {
		t.Fatalf("no npm: %s", out)
	}
}

func TestReadViewsFromTheCommandLine(t *testing.T) {
	h := newHarness(t)
	session := h.run("tools")
	h.waitFor(session.ID, sess.StatusDone)
	read := func(args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		full := append([]string{"session", "read", "--state-dir", h.state}, args...)
		if code := Main(append(full, session.ID), &stdout, &stderr); code != 0 {
			t.Fatalf("read %v: %s", args, stderr.String())
		}
		return stdout.String()
	}

	out := read()
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) < 6 || !strings.Contains(lines[0], "用户  tools") {
		t.Fatalf("default view:\n%s", out)
	}
	if !strings.Contains(out, "工具  Bash") || !strings.Contains(out, "git log --oneline") || !regexp.MustCompile(`ok  \d+\.\d KB`).MatchString(out) {
		t.Fatalf("a call that worked is one line with its size:\n%s", out)
	}
	if !regexp.MustCompile(`工具  Read\s+docs/x\.md\s+失败  29 B`).MatchString(out) {
		t.Fatalf("a failed call says so:\n%s", out)
	}
	// Only the failure shows output, indented under its line.
	if !strings.Contains(out, "\n                  --- FAIL: TestX\n                  exit status 1\n") || strings.Contains(out, "a line of the tool output") {
		t.Fatalf("output:\n%s", out)
	}
	if !strings.Contains(out, "助手  all done") || strings.Contains(out, "hm") || !strings.HasSuffix(out, "\n") || !strings.Contains(lines[len(lines)-1], "-- status=done next_cursor=") {
		t.Fatalf("default view:\n%s", out)
	}

	chat := read("--chat")
	if strings.Contains(chat, "工具") || !strings.Contains(chat, "用户  tools") || !strings.Contains(chat, "助手  all done") {
		t.Fatalf("chat view:\n%s", chat)
	}
	if tail := read("--chat", "--tail", "1"); !strings.Contains(tail, "助手  all done") || strings.Contains(tail, "用户") {
		t.Fatalf("chat tail:\n%s", tail)
	}
	full := read("--full")
	for _, want := range []string{"[thinking] hm", "[tool_use] Bash {", "[tool_result] a line of the tool output", "[tool_result] --- FAIL: TestX"} {
		if !strings.Contains(full, want) {
			t.Fatalf("full view lacks %q:\n%s", want, full)
		}
	}

	// JSON takes the view too, and the default carries no input, thinking or output of
	// a call that worked.
	var stdout, stderr bytes.Buffer
	if code := Main([]string{"session", "read", "--json", "--state-dir", h.state, session.ID}, &stdout, &stderr); code != 0 {
		t.Fatal(stderr.String())
	}
	if strings.Contains(stdout.String(), `"input"`) || strings.Contains(stdout.String(), "thinking") || strings.Contains(stdout.String(), "a line of the tool output") || !strings.Contains(stdout.String(), `"summary":"git log --oneline"`) {
		t.Fatalf("json default: %s", stdout.String())
	}
	stdout.Reset()
	if code := Main([]string{"session", "read", "--json", "--full", "--state-dir", h.state, session.ID}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), `"input"`) {
		t.Fatalf("json full: %d %s", code, stdout.String())
	}
	if out, code := h.main("session", "read", "--chat", "--full", "--state-dir", h.state, session.ID); code == 0 {
		t.Fatalf("--chat with --full: %s", out)
	}
}
