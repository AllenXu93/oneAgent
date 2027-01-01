//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/daemon"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/daemonentry"
	"github.com/AllenXu93/oneAgent/internal/fakecli"
	sess "github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/postgres"
)

// The CLI spawns os.Executable, which is this test binary.
func TestMain(m *testing.M) {
	OpenStore = func(ctx context.Context, url string) (store.Store, error) { return postgres.Open(ctx, url) }
	if len(os.Args) > 2 && os.Args[1] == "embedded" {
		os.Exit(Main(os.Args[2:], os.Stdout, os.Stderr))
	}
	// A worker is this program started again; it exits from here.
	sess.ServeWorkerIfRequested()
	daemonentry.ServeIfRequested(OpenStore)
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "new", "session":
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
	// read/follow can launch a collector. Keep managed fixtures away from the
	// developer's actual CLI archives, while preserving a withHome fixture.
	home := os.Getenv("HOME")
	rel, err := filepath.Rel(os.TempDir(), home)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		t.Setenv("HOME", filepath.Join(dir, "home"))
		t.Setenv("XDG_CONFIG_HOME", "")
		t.Setenv("CLAUDE_CONFIG_DIR", "")
		t.Setenv("ONEAGENT_DATABASE_URL", "")
	}
	h := &harness{t: t, state: filepath.Join(dir, "state"), args: filepath.Join(dir, "args"), fake: filepath.Join(dir, "claude")}
	// A command such as follow starts a detached daemon, which would outlive
	// the test and its state directory. Asking it to stop keeps the machine
	// from filling with daemons for state directories that no longer exist.
	t.Cleanup(func() {
		// Remove the state directory first: a daemon that is still starting has
		// no lock to stop yet, and one whose directory is gone exits on its own.
		// spawnDaemon refuses to start into a missing directory, so a goroutine
		// left over from the test cannot bring one back. Stop handles a daemon
		// that already took the lock and survived the removal.
		_ = os.RemoveAll(dir)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := daemon.Stop(ctx, h.state); err != nil {
			t.Logf("stopping daemon: %v", err)
		}
		_ = os.RemoveAll(dir)
	})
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
	if args[0] == "session" || args[0] == "workspace" {
		words = 2
	}
	full := append(append(slices.Clone(args[:words]), "--state-dir", h.state, "--json"), args[words:]...)
	code := Main(full, &stdout, &stderr)
	return stdout.String() + stderr.String(), code
}

func (h *harness) run(prompt string) sess.Session {
	h.t.Helper()
	out, code := h.cli("new", "--engine", "claude", "--bin", h.fake, "--cwd", filepath.Dir(h.fake), "--", prompt)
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
	out, code := h.cli("session", "read", "--full", id)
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
	finished := h.waitFor(session.ID, sess.StatusCompleted)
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
	h.waitFor(session.ID, sess.StatusInProgress)
	out, code := h.cli("session", "stop", session.ID)
	if code != 0 || !strings.Contains(out, sess.StatusCancelled) {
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
	h.waitFor(session.ID, sess.StatusInProgress)
	// The worker listens before it records its PID, so this send reaches it.
	for i := 0; i < 500 && h.waitFor(session.ID, sess.StatusInProgress).WorkerPID == 0; i++ {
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
	h.waitFor(session.ID, sess.StatusInProgress)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		out, _ := h.cli("session", "show", session.ID)
		if strings.Contains(out, "native-1") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	out, code := h.cli("new", "--engine", "claude", "--bin", h.fake, "--resume", "native-1", "--", "x")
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

// A host passes its subcommand's arguments to Main; a worker started for it finds its
// way back through ServeWorkerIfRequested.
func TestEmbeddedInAnotherProgram(t *testing.T) {
	h := newHarness(t)
	session := h.run("first")
	if finished := h.waitFor(session.ID, sess.StatusCompleted); finished.NativeID != "native-1" {
		t.Fatalf("native id = %q", finished.NativeID)
	}
}

func TestEffortIsPassedOnEveryTurn(t *testing.T) {
	h := newHarness(t)
	out, code := h.cli("new", "--engine", "claude", "--bin", h.fake, "--effort", "xhigh", "--", "first")
	if code != 0 {
		t.Fatalf("run: %s", out)
	}
	var session sess.Session
	if err := json.Unmarshal([]byte(out), &session); err != nil {
		t.Fatal(err)
	}
	h.waitFor(session.ID, sess.StatusCompleted)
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
	if out, code = h.cli("new", "--engine", "claude", "--bin", h.fake, "--effort", "extreme", "--", "x"); code == 0 {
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
	args := []string{"new", "--engine", "claude", "--bin", h.fake, "--resume", "manual-1"}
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
	out, code = h.cli("new", "--engine", "claude", "--bin", h.fake, "--resume", finished.NativeID, "--", "fail")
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
	out, code = h2.cli(append([]string{"new", "--engine", "claude", "--bin", h2.fake, "--resume", "manual-1", "--force"}, "--", "fail")...)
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

func TestApprovalBypassIsLocalOnly(t *testing.T) {
	h := newHarness(t)
	for _, flag := range []string{"--machine=other", "--no-tools"} {
		out, code := h.cli("new", "--engine", "claude", flag, "--approval=bypass", "--", "first")
		if code == 0 || !strings.Contains(out, "requires a local session") {
			t.Fatalf("unsafe combination %s: %s", flag, out)
		}
	}
	out, code := h.cli("new", "--engine", "claude", "--bin", h.fake, "--approval=bypass", "--", "first")
	var started sess.Session
	if code != 0 || json.Unmarshal([]byte(out), &started) != nil || !started.UnsafeBypass {
		t.Fatalf("explicit bypass: %s", out)
	}
	h.waitFor(started.ID, sess.StatusCompleted)
}

func TestApprovalCanBeChangedForIdleLocalSession(t *testing.T) {
	h := newHarness(t)
	s := h.run("hello")
	h.waitFor(s.ID, sess.StatusCompleted)
	for _, mode := range []string{"interactive", "no-tools", "default"} {
		out, code := h.cli("session", "set", "--approval", mode, s.ID)
		var changed sess.Session
		if code != 0 || json.Unmarshal([]byte(out), &changed) != nil || changed.ApprovalMode() != mode {
			t.Fatalf("set %s: %s", mode, out)
		}
	}
}

func TestApprovalRejectsUnknownMode(t *testing.T) {
	h := newHarness(t)
	if out, code := h.cli("new", "--engine", "claude", "--bin", h.fake, "--approval", "ask", "--", "x"); code == 0 {
		t.Fatalf("approval accepted: %s", out)
	}
}

func jsonInt(n int64) string {
	data, _ := json.Marshal(n)
	return string(data)
}

func TestSessionCommandLayout(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Main([]string{"session"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "Available Commands:") {
		t.Fatalf("session without a command: %d %s", code, stdout.String())
	}
	// The old top-level commands are gone, with no alias.
	for _, args := range [][]string{{"list"}, {"show", "x"}, {"read", "x"}, {"send", "x", "y"}, {"stop", "x"}, {"session", "nope"}} {
		stderr.Reset()
		if code := Main(args, &stdout, &stderr); code == 0 || !strings.Contains(stderr.String(), "unknown command") {
			t.Fatalf("%v accepted: %d %s", args, code, stderr.String())
		}
	}
}

func TestHelpIsLayered(t *testing.T) {
	h := newHarness(t)
	// The root help lists commands, not flags.
	root, code := h.main("help")
	if code != 0 || !strings.Contains(root, "list, inspect and control sessions") || strings.Contains(root, "--limit") {
		t.Fatalf("root help: %d %s", code, root)
	}
	// A group lists its subcommands.
	group, code := h.main("session", "--help")
	if code != 0 || !strings.Contains(group, "Available Commands:") || strings.Contains(group, "--limit") {
		t.Fatalf("session help: %d %s", code, group)
	}
	// A leaf lists its own flags, and "help <path>" reaches the same page.
	leaf, code := h.main("session", "list", "-h")
	if code != 0 || !strings.Contains(leaf, "--limit int") || strings.Contains(leaf, "Available Commands:") {
		t.Fatalf("session list help: %d %s", code, leaf)
	}
	if same, code := h.main("help", "session", "list"); code != 0 || same != leaf {
		t.Fatalf("help session list: %d %s", code, same)
	}
	if same, code := h.main("session", "help"); code != 0 || same != group {
		t.Fatalf("session help: %d %s", code, same)
	}
	if same, code := h.main("session", "help", "list"); code != 0 || same != leaf {
		t.Fatalf("session help list: %d %s", code, same)
	}
	// An argument error says how the command is used.
	if out, code := h.main("session", "send"); code == 0 || !strings.Contains(out, "usage: oneagent session send S TEXT") {
		t.Fatalf("send without arguments: %d %s", code, out)
	}
	if out, code := h.main("cli", "install", "--help"); code != 0 || !strings.Contains(out, "--dry-run") {
		t.Fatalf("cli install help: %d %s", code, out)
	}
	// Leaf help is usage and flags only: the long prose lives in the docs.
	if out, code := h.main("new", "-h"); code != 0 || !strings.Contains(out, "--fork") || strings.Contains(out, "one scale for every CLI") {
		t.Fatalf("new help: %d %s", code, out)
	}
}

func TestForkBranchesTheNativeSession(t *testing.T) {
	h := newHarness(t)
	out, code := h.cli("new", "--engine", "claude", "--bin", h.fake, "--resume", "parent-1", "--fork", "--", "again")
	if code != 0 {
		t.Fatalf("fork: %s", out)
	}
	var forked sess.Session
	if err := json.Unmarshal([]byte(out), &forked); err != nil {
		t.Fatalf("fork output %q: %v", out, err)
	}
	if forked.ForkedFrom != "parent-1" || forked.ResumedFrom != "" {
		t.Fatalf("fork provenance: %s", out)
	}
	h.waitFor(forked.ID, sess.StatusCompleted)

	// The first turn forks and reports the new native ID; later turns resume it
	// without forking again.
	if out, code := h.cli("session", "send", forked.ID, "more"); code != 0 {
		t.Fatalf("send: %s", out)
	}
	h.waitFor(forked.ID, sess.StatusCompleted)
	lines := strings.Split(strings.TrimSpace(h.argv()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "--resume parent-1") || !strings.Contains(lines[0], "--fork-session") {
		t.Fatalf("argv = %q", lines)
	}
	if !strings.Contains(lines[1], "--resume native-1") || strings.Contains(lines[1], "--fork-session") {
		t.Fatalf("second turn argv = %q", lines[1])
	}

	// Forking needs a native session, and an engine that can branch.
	if out, code := h.cli("new", "--engine", "claude", "--bin", h.fake, "--fork", "--", "x"); code == 0 {
		t.Fatalf("fork without --resume accepted: %s", out)
	}
	if out, code := h.cli("new", "--engine", "agy", "--bin", h.fake, "--resume", "x", "--fork-at", "message", "--", "x"); code == 0 || !strings.Contains(out, "does not support forking at a message") {
		t.Fatalf("agy fork: %d %s", code, out)
	}
}

// --fork-at chooses the message the branch starts at, and asks for the fork it belongs to.
func TestForkAtChoosesTheMessage(t *testing.T) {
	h := newHarness(t)
	out, code := h.cli("new", "--engine", "claude", "--bin", h.fake, "--resume", "parent-1", "--fork-at", "message-7", "--", "again")
	if code != 0 {
		t.Fatalf("fork at: %s", out)
	}
	var forked sess.Session
	if err := json.Unmarshal([]byte(out), &forked); err != nil {
		t.Fatalf("fork output %q: %v", out, err)
	}
	if forked.ForkedFrom != "parent-1" || forked.ForkAt != "message-7" {
		t.Fatalf("fork provenance: %s", out)
	}
	h.waitFor(forked.ID, sess.StatusCompleted)
	if argv := h.argv(); !strings.Contains(argv, "--fork-session") || !strings.Contains(argv, "--resume-session-at message-7") {
		t.Fatalf("argv = %q", argv)
	}

	// The flag implies --fork but still needs a native session to branch from.
	if out, code := h.cli("new", "--engine", "claude", "--bin", h.fake, "--fork-at", "m1", "--", "x"); code == 0 {
		t.Fatalf("fork point without --resume accepted: %s", out)
	}
	// An engine that can only fork the whole session says so rather than ignoring the point.
	if out, code := h.cli("new", "--engine", "pi", "--bin", h.fake, "--resume", "x", "--fork-at", "m1", "--", "x"); code == 0 || !strings.Contains(out, "does not support forking at a message") {
		t.Fatalf("pi fork at: %d %s", code, out)
	}
}

// A message that starts with - is text, not an option. Without SetInterspersed(false)
// "send S --help" would print help and exit 0 without sending anything.
func TestSendTreatsLeadingDashAsText(t *testing.T) {
	h := newHarness(t)
	session := h.run("first")
	h.waitFor(session.ID, sess.StatusCompleted)
	if out, code := h.cli("session", "send", session.ID, "--help"); code != 0 {
		t.Fatalf("send: %s", out)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		for _, event := range h.transcript(session.ID).Events {
			if event.Text == "echo --help" {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("message was not sent: %+v", h.transcript(session.ID).Events)
}

func TestSetAndSendSwitchFromTheCommandLine(t *testing.T) {
	h := newHarness(t)
	session := h.run("first")
	h.waitFor(session.ID, sess.StatusCompleted)

	if out, code := h.cli("session", "set", session.ID); code == 0 {
		t.Fatalf("set with nothing to set: %s", out)
	}
	if out, code := h.cli("session", "set", "--name", "renamed", session.ID); code != 0 || !strings.Contains(out, `"name":"renamed"`) {
		t.Fatalf("set --name: %s", out)
	}
	if out, code := h.cli("session", "list", "--all"); code != 0 || !strings.Contains(out, `"title":"renamed"`) {
		t.Fatalf("list after rename: %s", out)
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

// clearClaudeEnv hides the gateway settings of the machine running the tests, so the
// model catalog comes from the builtin list rather than a live /v1/models call or the
// aliases this machine's settings point at.
func clearClaudeEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_MODEL",
		"ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL",
		"ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_FABLE_MODEL",
	} {
		t.Setenv(key, "")
	}
}

func TestCLIModelsCommand(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	clearClaudeEnv(t)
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
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil || got.CLI != "claude" || got.Source != "builtin" {
		t.Fatalf("models = %s (%v)", stdout.String(), err)
	}
	// The snapshot of known names grows with each Claude release, so check that both a
	// pinned ID and the aliases are there instead of pinning the count.
	seen := map[string]bool{}
	for _, model := range got.Models {
		seen[model.ID] = true
	}
	for _, id := range []string{"claude-sonnet-5", "opus", "sonnet", "haiku", "fable"} {
		if !seen[id] {
			t.Fatalf("builtin catalog has no %q: %s", id, stdout.String())
		}
	}
	stdout.Reset()
	if code := Main([]string{"cli", "models", "claude"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "source: builtin") || !strings.Contains(stdout.String(), "haiku") {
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
	h.waitFor(session.ID, sess.StatusCompleted)
	out, code := h.cli("session", "compact", session.ID)
	if code != 0 || !strings.Contains(out, "started") {
		t.Fatalf("compact: %s", out)
	}
	h.waitForText(session.ID, "compacted: 900 → 90 tokens")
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
	t.Setenv("ONEAGENT_BIN_CODEX", filepath.Join(t.TempDir(), "codex"))
	// The config may name a binary per CLI. Without a home of its own, this
	// test would see the machine's real config and ignore the fake PATH.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	marks := filepath.Join(t.TempDir(), "marks")
	t.Setenv("MARKS", marks)
	tools := fakeTools(t, map[string]string{
		"npm":    `echo "$@" >> "$MARKS"`,
		"pi":     `if [ "$1" = "--version" ]; then echo "pi 1.5.0"; else echo "$0 $@" >> "$MARKS"; fi`,
		"claude": `if [ "$1" = "--version" ]; then echo "claude 2.1.0"; exit 0; fi; printf '%s\n' '{"type":"control_response","response":{"subtype":"success","request_id":"quota","response":{"subscription_type":"subscription","rate_limits":{"five_hour":{"utilization":35}}}}}'`,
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
	if out, code = call("cli", "list", "--all"); code != 0 || !strings.Contains(out, "npm install -g @openai/codex") || !strings.Contains(out, "2.1.0") {
		t.Fatalf("list --all: %s", out)
	}

	// A dry run says what it would do and does nothing.
	if out, code = call("cli", "install", "--dry-run", "codex"); code != 0 || !strings.Contains(out, "run: npm install -g @openai/codex") || marked() != "" {
		t.Fatalf("install --dry-run: %s (marks %q)", out, marked())
	}
	// The updater runs the binary the engine resolved, not a bare name from PATH.
	if out, code = call("cli", "upgrade", "--dry-run", "pi"); code != 0 || !strings.Contains(out, "run: "+filepath.Join(tools, "pi")+" update") || marked() != "" {
		t.Fatalf("upgrade --dry-run: %s (marks %q)", out, marked())
	}
	if out, code = call("cli", "install", "pi"); code == 0 || !strings.Contains(out, "already installed") {
		t.Fatalf("installing an installed CLI: %s", out)
	}
	// For real, the command runs and its output reaches the terminal.
	if out, code = call("cli", "install", "codex"); code != 0 || !strings.Contains(out, "run: npm install -g @openai/codex") || marked() != "install -g @openai/codex\n" {
		t.Fatalf("install: %s (marks %q)", out, marked())
	}
	if out, code = call("cli", "install", "--json", "--dry-run", "codex"); code != 0 || !strings.Contains(out, `"dry_run":true`) || strings.Contains(out, "run:") {
		t.Fatalf("install --json: %s", out)
	}

	out, code = call("cli", "usage")
	if code != 0 || !strings.Contains(out, "claude: subscription") || !strings.Contains(out, "Current session: 35% used") || !strings.Contains(out, "pi: unsupported") {
		t.Fatalf("usage: %s", out)
	}
	if out, code = call("cli", "usage", "--json", "claude"); code != 0 || !strings.Contains(out, `"used_percent":35`) {
		t.Fatalf("usage --json: %s", out)
	}
	if out, code = call("cli", "usage", "codex"); code != 0 || !strings.Contains(out, "failed: not installed") {
		t.Fatalf("usage of a missing CLI: %s", out)
	}

	// Without npm there is nothing to install with, and the message says why.
	fakeTools(t, nil)
	if out, code = call("cli", "install", "pi"); code == 0 || !strings.Contains(out, "Node.js") {
		t.Fatalf("no npm: %s", out)
	}
}

// The cli group does not create a Manager, so it must read [bin] itself; otherwise the
// docs' recommended configuration would be ignored by the command that needs it most.
func TestCLICommandsReadBinConfig(t *testing.T) {
	t.Setenv("ONEAGENT_BIN_CODEX", filepath.Join(t.TempDir(), "codex"))
	t.Cleanup(func() { engine.SetBinOverrides(nil) })
	h := newHarness(t)
	other := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(other, []byte("#!/bin/sh\necho 'other 1.0.0'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(other))
	cfg := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfg, []byte("[bin]\nclaude = \""+h.fake+"\"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := Main([]string{"cli", "list", "--config", cfg, "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("list: %s%s", stdout.String(), stderr.String())
	}
	var infos []struct {
		CLI  string `json:"cli"`
		Path string `json:"path"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &infos); err != nil {
		t.Fatal(err)
	}
	if len(infos) != 1 || infos[0].CLI != "claude" || infos[0].Path != h.fake {
		t.Fatalf("infos = %+v; PATH has %q", infos, other)
	}
}

// new launches and prints the id alone, so it can be used as $(oneagent new ...).
func TestNewPrintsOnlyTheID(t *testing.T) {
	h := newHarness(t)
	var stdout, stderr bytes.Buffer
	code := Main([]string{"new", "--state-dir", h.state, "--engine", "claude", "--bin", h.fake, "--cwd", filepath.Dir(h.fake), "--", "first"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("new: %d %s", code, stderr.String())
	}
	id := strings.TrimSpace(stdout.String())
	if !regexp.MustCompile(`^[0-9a-f]{24}$`).MatchString(id) {
		t.Fatalf("stdout is not one id: %q", stdout.String())
	}
	h.waitFor(id, sess.StatusCompleted)

	// send answers with the receipt alone, so a script can read the mode.
	stdout.Reset()
	stderr.Reset()
	if code := Main([]string{"session", "send", "--state-dir", h.state, id, "second"}, &stdout, &stderr); code != 0 {
		t.Fatalf("send: %d %s", code, stderr.String())
	}
	fields := strings.Fields(stdout.String())
	if len(fields) != 2 || fields[0] != id || !slices.Contains([]string{"started", "queued", "steered"}, fields[1]) {
		t.Fatalf("send stdout is not one receipt: %q", stdout.String())
	}
	h.waitFor(id, sess.StatusCompleted)
}

// --name names the session in oneagent, and reaches a CLI that can show a name itself.
func TestNewName(t *testing.T) {
	h := newHarness(t)
	out, code := h.cli("new", "--engine", "claude", "--bin", h.fake, "--cwd", filepath.Dir(h.fake), "--name", "my job", "--", "hello")
	if code != 0 {
		t.Fatalf("new: %s", out)
	}
	var started sess.Session
	if err := json.Unmarshal([]byte(out), &started); err != nil {
		t.Fatalf("output %q: %v", out, err)
	}
	h.waitFor(started.ID, sess.StatusCompleted)
	if argv := strings.Split(strings.TrimSpace(h.argv()), "\n"); !strings.Contains(argv[0], "--name my job") {
		t.Fatalf("argv = %q", argv)
	}
	if out, code = h.cli("session", "show", started.ID); code != 0 || !strings.Contains(out, `"name":"my job"`) {
		t.Fatalf("show: %s", out)
	}
}

func TestFollowStreamsUntilDone(t *testing.T) {
	h := newHarness(t)
	session := h.run("slow")
	var stdout, stderr bytes.Buffer
	code := Main([]string{"session", "follow", "--state-dir", h.state, "--timeout", "10s", session.ID}, &stdout, &stderr)
	out := stdout.String()
	if code != 0 || !strings.Contains(out, "part one") || !strings.Contains(out, "part two") || !strings.Contains(out, "-- status=completed") {
		t.Fatalf("follow = %d\n%s\n%s", code, out, stderr.String())
	}

	// JSON is one view event per line, with a final summary line.
	stdout.Reset()
	stderr.Reset()
	if code := Main([]string{"session", "follow", "--json", "--state-dir", h.state, "--timeout", "10s", session.ID}, &stdout, &stderr); code != 0 {
		t.Fatalf("follow --json: %d %s", code, stderr.String())
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	var summary map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &summary); err != nil || summary["status"] != sess.StatusCompleted || summary["session"] != session.ID {
		t.Fatalf("summary line = %q, %v", lines[len(lines)-1], err)
	}
	if !strings.Contains(stdout.String(), `"type":"assistant"`) {
		t.Fatalf("follow --json has no assistant event: %s", stdout.String())
	}
}

// follow starts at the most recent task, so a send does not replay the earlier turns.
func TestFollowStartsAtTheLastUserMessage(t *testing.T) {
	h := newHarness(t)
	session := h.run("first")
	h.waitFor(session.ID, sess.StatusCompleted)
	if out, code := h.cli("session", "send", session.ID, "second"); code != 0 {
		t.Fatalf("send: %s", out)
	}
	h.waitFor(session.ID, sess.StatusCompleted)

	follow := func(args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := Main(append([]string{"session", "follow", "--state-dir", h.state, "--timeout", "10s"}, append(args, session.ID)...), &stdout, &stderr)
		if code != 0 {
			t.Fatalf("follow %v: %d %s", args, code, stderr.String())
		}
		return stdout.String()
	}
	if out := follow(); !strings.Contains(out, "echo second") || strings.Contains(out, "echo first") {
		t.Fatalf("default start:\n%s", out)
	}
	if out := follow("--all"); !strings.Contains(out, "echo first") || !strings.Contains(out, "echo second") {
		t.Fatalf("--all:\n%s", out)
	}
}

func TestWaitPrintsOnlyTheLastReply(t *testing.T) {
	h := newHarness(t)
	session := h.run("slow")
	var stdout, stderr bytes.Buffer
	code := Main([]string{"session", "wait", "--state-dir", h.state, "--timeout", "10s", session.ID}, &stdout, &stderr)
	if code != 0 || strings.TrimSpace(stdout.String()) != "part two" {
		t.Fatalf("wait = %d %q %s", code, stdout.String(), stderr.String())
	}
}

func TestFollowAndWaitTimeOut(t *testing.T) {
	h := newHarness(t)
	session := h.run("hang")
	t.Cleanup(func() { h.cli("session", "stop", session.ID) })
	for _, command := range []string{"follow", "wait"} {
		var stdout, stderr bytes.Buffer
		code := Main([]string{"session", command, "--state-dir", h.state, "--timeout", "100ms", session.ID}, &stdout, &stderr)
		if code != 124 || !strings.Contains(stderr.String(), "did not finish") {
			t.Fatalf("%s = %d %q", command, code, stderr.String())
		}
	}
}

// --raw shows the stored events as JSON, with the tool call and its result separate.
func TestReadRawJSON(t *testing.T) {
	h := newHarness(t)
	session := h.run("tools")
	h.waitFor(session.ID, sess.StatusCompleted)
	var stdout, stderr bytes.Buffer
	code := Main([]string{"session", "read", "--raw", "--state-dir", h.state, session.ID}, &stdout, &stderr)
	out := stdout.String()
	if code != 0 || !strings.Contains(out, `"type":"tool_use"`) || !strings.Contains(out, `"type":"tool_result"`) || !strings.Contains(out, `"type":"thinking"`) || !strings.Contains(out, `"input"`) {
		t.Fatalf("raw = %d\n%s\n%s", code, out, stderr.String())
	}
	// The limit counts stored events here too, so one event is the last one only.
	stdout.Reset()
	if code = Main([]string{"session", "read", "--raw", "--limit", "1", "--state-dir", h.state, session.ID}, &stdout, &stderr); code != 0 {
		t.Fatalf("raw limit: %s", stderr.String())
	}
	var got store.Transcript
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil || len(got.Events) != 1 {
		t.Fatalf("raw limit = %d events, %v\n%s", len(got.Events), err, stdout.String())
	}
	if out, code := h.main("session", "read", "--chat", "--raw", "--state-dir", h.state, session.ID); code == 0 {
		t.Fatalf("--chat with --raw: %s", out)
	}
}

func TestPreviewShortensOneMessageAtATime(t *testing.T) {
	long := strings.Repeat("x", previewChars+50)
	if got := previewText(long); !strings.HasSuffix(got, "(50 chars omitted, use --full)") {
		t.Fatalf("preview = %q", got)
	}
	lines := strings.Repeat("a line\n", previewLines+3) + "tail"
	if got := previewText(lines); strings.Contains(got, "tail") || !strings.Contains(got, "omitted") {
		t.Fatalf("line preview = %q", got)
	}
	if got := previewText("short"); got != "short" {
		t.Fatalf("short = %q", got)
	}
}

func TestReadViewsFromTheCommandLine(t *testing.T) {
	h := newHarness(t)
	session := h.run("tools")
	h.waitFor(session.ID, sess.StatusCompleted)
	read := func(args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		full := append([]string{"session", "read", "--state-dir", h.state}, args...)
		if code := Main(append(full, session.ID), &stdout, &stderr); code != 0 {
			t.Fatalf("read %v: %s", args, stderr.String())
		}
		return stdout.String()
	}

	// The default is the conversation: no tool lines and no thinking.
	out := read()
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) < 3 || !strings.Contains(lines[0], "user  tools") {
		t.Fatalf("default view:\n%s", out)
	}
	if strings.Contains(out, "  tool  ") || strings.Contains(out, "hm") || strings.Contains(out, "git log --oneline") {
		t.Fatalf("default view is not chat only:\n%s", out)
	}
	if !strings.Contains(out, "assistant  all done") || !strings.HasSuffix(out, "\n") || !strings.Contains(lines[len(lines)-1], "-- status=completed next_cursor=") {
		t.Fatalf("default view:\n%s", out)
	}

	chat := read("--chat")
	if strings.Contains(chat, "  tool  ") || !strings.Contains(chat, "user  tools") || !strings.Contains(chat, "assistant  all done") {
		t.Fatalf("chat view:\n%s", chat)
	}
	if one := read("--chat", "--limit", "1"); !strings.Contains(one, "assistant  all done") || strings.Contains(one, "  user  ") {
		t.Fatalf("chat limit:\n%s", one)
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
	if strings.Contains(stdout.String(), `"input"`) || strings.Contains(stdout.String(), `"summary"`) || strings.Contains(stdout.String(), "thinking") || strings.Contains(stdout.String(), "a line of the tool output") || !strings.Contains(stdout.String(), `"text":"all done"`) {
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

// new --from opens the target engine with the source session's conversation.
func TestNewFromImportsTheConversation(t *testing.T) {
	h := newHarness(t)
	first := h.run("remember the word pineapple")
	h.waitFor(first.ID, sess.StatusCompleted)

	out, code := h.cli("new", "--engine", "claude", "--bin", h.fake, "--cwd", filepath.Dir(h.fake), "--from", first.ID, "--", "what was the word?")
	if code != 0 {
		t.Fatalf("new --from: %s", out)
	}
	var next sess.Session
	if err := json.Unmarshal([]byte(out), &next); err != nil || next.ImportedFrom != first.ID {
		t.Fatalf("session = %s, %v", out, err)
	}
	h.waitFor(next.ID, sess.StatusCompleted)
	if out, code = h.cli("session", "read", next.ID); code != 0 || !strings.Contains(out, `"imported":true`) || !strings.Contains(out, "pineapple") {
		t.Fatalf("read: %d %s", code, out)
	}
	if out, code = h.main("new", "--state-dir", h.state, "--engine", "claude", "--bin", h.fake, "--cwd", filepath.Dir(h.fake), "--from", first.ID, "--resume", "x", "--", "t"); code == 0 {
		t.Fatalf("--from with --resume accepted: %s", out)
	}
}

// --json changes the format, not the exit code.
func TestFollowAndWaitJSONExitWithTheStatus(t *testing.T) {
	h := newHarness(t)
	failed := h.run("fail")
	h.waitFor(failed.ID, sess.StatusFailed)
	cancelled := h.run("hang")
	if _, code := h.cli("session", "stop", cancelled.ID); code != 0 {
		t.Fatal("stop failed")
	}
	done := h.run("first")
	h.waitFor(done.ID, sess.StatusCompleted)
	for _, command := range []string{"follow", "wait"} {
		for id, want := range map[string]int{failed.ID: 1, cancelled.ID: 130, done.ID: 0} {
			var stdout, stderr bytes.Buffer
			code := Main([]string{"session", command, "--json", "--state-dir", h.state, "--timeout", "10s", id}, &stdout, &stderr)
			if code != want || !strings.Contains(stdout.String(), `"status":"`) {
				t.Fatalf("%s %s = %d, want %d: %s %s", command, id, code, want, stdout.String(), stderr.String())
			}
		}
	}
}

// wait reports the latest turn: a turn that failed before replying has no result, even
// when an earlier turn or the imported conversation has a reply.
func TestWaitIgnoresRepliesOfOtherTurns(t *testing.T) {
	h := newHarness(t)
	wait := func(id string) (string, int) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := Main([]string{"session", "wait", "--state-dir", h.state, "--timeout", "10s", id}, &stdout, &stderr)
		return stdout.String(), code
	}
	first := h.run("first")
	h.waitFor(first.ID, sess.StatusCompleted)
	if out, code := wait(first.ID); code != 0 || !strings.Contains(out, "first") {
		t.Fatalf("first turn: %d %q", code, out)
	}
	// The fake CLI answers the rendered prompt, so this one fails by exiting at once.
	broken := filepath.Join(filepath.Dir(h.fake), "broken")
	if err := os.WriteFile(broken, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if out, code := h.cli("new", "--engine", "claude", "--bin", broken, "--cwd", filepath.Dir(h.fake), "--from", first.ID, "--", "next"); code != 0 {
		t.Fatalf("new --from: %s", out)
	} else {
		var imported sess.Session
		if err := json.Unmarshal([]byte(out), &imported); err != nil {
			t.Fatal(err)
		}
		h.waitFor(imported.ID, sess.StatusFailed)
		if out, code := wait(imported.ID); code != 1 || out != "" {
			t.Fatalf("imported reply passed as the result: %d %q", code, out)
		}
		// A worker can fail before it writes the task, leaving only the imported events.
		path := filepath.Join(h.state, imported.ID, "events.jsonl")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var kept []byte
		for _, line := range bytes.SplitAfter(data, []byte("\n")) {
			if bytes.Contains(line, []byte(`"imported":true`)) {
				kept = append(kept, line...)
			}
		}
		if !bytes.Contains(kept, []byte(`"type":"assistant"`)) {
			t.Fatalf("no imported reply in %s", data)
		}
		if err = os.WriteFile(path, kept, 0600); err != nil {
			t.Fatal(err)
		}
		if out, code := wait(imported.ID); code != 1 || out != "" {
			t.Fatalf("imported reply passed as the result with no task: %d %q", code, out)
		}
	}
	if out, code := h.cli("session", "send", first.ID, "fail"); code != 0 {
		t.Fatalf("send: %s", out)
	}
	h.waitFor(first.ID, sess.StatusFailed)
	if out, code := wait(first.ID); code != 1 || out != "" {
		t.Fatalf("earlier reply passed as the result: %d %q", code, out)
	}
}

// Reading on from a cursor loses nothing, however much arrived since.
func TestReadAfterACursorHasNoDefaultLimit(t *testing.T) {
	h := newHarness(t)
	session := h.run("first")
	h.waitFor(session.ID, sess.StatusCompleted)
	path := filepath.Join(h.state, session.ID, "events.jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	const added = 120
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < added; i++ {
		fmt.Fprintf(f, `{"type":"assistant","text":"line %d"}`+"\n", i)
	}
	f.Close()
	out, code := h.cli("session", "read", "--after", jsonInt(info.Size()), session.ID)
	if code != 0 {
		t.Fatalf("read: %s", out)
	}
	var got store.Transcript
	if err = json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Events) != added || got.Events[0].Text != "line 0" {
		t.Fatalf("read %d events after the cursor, first %+v", len(got.Events), got.Events[0])
	}
	if out, code = h.cli("session", "read", "--after", "0", "--limit", "5", session.ID); code == 0 || !strings.Contains(out, "--after") {
		t.Fatalf("--limit with --after: %d %s", code, out)
	}
	if out, code = h.cli("session", "read", "--after", "0", "--limit", "0", session.ID); code != 0 {
		t.Fatalf("--limit 0 with --after: %s", out)
	}
}

// Everything after S is the message, with or without a -- in front of it.
func TestSendTakesDashAfterTheSession(t *testing.T) {
	h := newHarness(t)
	session := h.run("first")
	h.waitFor(session.ID, sess.StatusCompleted)
	for _, args := range [][]string{{session.ID, "--", "-x"}, {session.ID, "--", "--"}, {"--", session.ID, "-y"}, {session.ID, "--json"}} {
		if out, code := h.main(append([]string{"session", "send", "--state-dir", h.state}, args...)...); code != 0 {
			t.Fatalf("send %q: %s", args, out)
		}
		h.waitFor(session.ID, sess.StatusCompleted)
		want := "echo " + args[len(args)-1]
		deadline := time.Now().Add(15 * time.Second)
		for !slices.ContainsFunc(h.transcript(session.ID).Events, func(e engine.Event) bool { return e.Text == want }) {
			if time.Now().After(deadline) {
				t.Fatalf("%q never arrived: %+v", want, h.transcript(session.ID).Events)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	if out, code := h.main("session", "send", "--state-dir", h.state, session.ID, "--", "a", "b"); code == 0 || !strings.Contains(out, "usage:") {
		t.Fatalf("too many arguments: %d %s", code, out)
	}
}

// A note in Long must not push out what the command does.
func TestHelpKeepsTheDescription(t *testing.T) {
	h := newHarness(t)
	for args, want := range map[string]string{"new": "start a session", "session send": "send a message and print its receipt"} {
		out, code := h.main(append(strings.Fields(args), "--help")...)
		if code != 0 || !strings.HasPrefix(out, want) {
			t.Fatalf("%s --help: %d %s", args, code, out)
		}
	}
}

func TestGroupHelpRefusesAnUnknownTopic(t *testing.T) {
	h := newHarness(t)
	for _, group := range []string{"session", "cli"} {
		if out, code := h.main(group, "help", "bogus"); code == 0 || !strings.Contains(out, "unknown help topic") {
			t.Fatalf("%s help bogus: %d %s", group, code, out)
		}
		if out, code := h.main(group, "help"); code != 0 {
			t.Fatalf("%s help: %d %s", group, code, out)
		}
	}
	if out, code := h.main("session", "help", "send"); code != 0 || !strings.Contains(out, "send a message") {
		t.Fatalf("session help send: %d %s", code, out)
	}
}
