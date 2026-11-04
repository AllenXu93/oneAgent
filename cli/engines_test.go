//go:build darwin || linux

package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeCodex speaks enough of `codex app-server` over stdio to run real turns. The test
// binary re-enters here because the engine runs it as `<bin> app-server ...`.
func fakeCodex() {
	var mu sync.Mutex
	write := func(value map[string]any) {
		data, _ := json.Marshal(value)
		mu.Lock()
		defer mu.Unlock()
		_, _ = os.Stdout.Write(append(data, '\n'))
	}
	notify := func(method string, params map[string]any) { write(map[string]any{"method": method, "params": params}) }
	logCall := func(text string) {
		f, err := os.OpenFile(os.Getenv("FAKE_ARGS"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		if err == nil {
			fmt.Fprintln(f, text)
			_ = f.Close()
		}
	}
	logCall("app-server started")
	thread, turn := "thr-1", "turn-1"
	refuseSteer := 0
	message := func(text string) {
		notify("item/completed", map[string]any{"threadId": thread, "turnId": turn, "item": map[string]any{"type": "agentMessage", "text": text}})
	}
	complete := func() {
		notify("turn/completed", map[string]any{"threadId": thread, "turn": map[string]any{"id": turn, "status": "completed"}})
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
			Params struct {
				ThreadID string `json:"threadId"`
				Effort   string `json:"effort"`
				Input    []struct {
					Text string `json:"text"`
				} `json:"input"`
			} `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			continue
		}
		text := ""
		if len(req.Params.Input) > 0 {
			text = req.Params.Input[0].Text
		}
		logCall(req.Method + " thread=" + req.Params.ThreadID + " effort=" + req.Params.Effort)
		switch req.Method {
		case "initialize":
			write(map[string]any{"id": req.ID, "result": map[string]any{"userAgent": "fake"}})
		case "thread/start":
			write(map[string]any{"id": req.ID, "result": map[string]any{"thread": map[string]any{"id": thread}}})
		case "thread/resume":
			thread = req.Params.ThreadID
			write(map[string]any{"id": req.ID, "result": map[string]any{}})
		case "turn/start":
			write(map[string]any{"id": req.ID, "result": map[string]any{"turn": map[string]any{"id": turn}}})
			notify("turn/started", map[string]any{"threadId": thread, "turn": map[string]any{"id": turn}})
			// A subthread's traffic shares this connection and must be ignored.
			notify("item/completed", map[string]any{"threadId": "child", "turnId": "turn-9", "item": map[string]any{"type": "agentMessage", "text": "child noise"}})
			switch text {
			case "hang":
				// Waits for turn/steer.
				message("ready")
			case "hang-no-steer":
				message("ready")
				refuseSteer = 1
			case "slow":
				message("part one")
				go func() {
					time.Sleep(time.Second)
					message("part two")
					complete()
				}()
			default:
				message("echo " + text)
				complete()
			}
		case "turn/steer":
			// The first refusal mimics a turn that moved on; the next steer ends the turn.
			if refuseSteer == 1 {
				refuseSteer = 2
				write(map[string]any{"id": req.ID, "error": map[string]any{"code": -32600, "message": "turn is not steerable"}})
				continue
			}
			write(map[string]any{"id": req.ID, "result": map[string]any{}})
			if refuseSteer == 2 {
				complete()
				continue
			}
			message("steered " + text)
			complete()
		}
	}
}

func (h *harness) runEngine(engineName, bin string, flags []string, prompt string) Session {
	h.t.Helper()
	args := append([]string{"run", "--engine", engineName, "--bin", bin, "--cwd", filepath.Dir(h.fake)}, flags...)
	out, code := h.cli(append(args, "--", prompt)...)
	if code != 0 {
		h.t.Fatalf("run: %s", out)
	}
	var session Session
	if err := json.Unmarshal([]byte(out), &session); err != nil {
		h.t.Fatalf("run output %q: %v", out, err)
	}
	return session
}

func (h *harness) texts(id string) []string {
	h.t.Helper()
	got := []string{}
	for _, event := range h.transcript(id).Events {
		got = append(got, event.Text)
	}
	return got
}

func (h *harness) waitForSocket(id string) {
	h.t.Helper()
	root, err := stateDir(h.state)
	if err != nil {
		h.t.Fatal(err)
	}
	for i := 0; i < 500; i++ {
		if conn, err := connect(root, id); err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.t.Fatal("worker socket never appeared")
}

func (h *harness) calls() string {
	h.t.Helper()
	data, err := os.ReadFile(h.args)
	if err != nil {
		h.t.Fatal(err)
	}
	return string(data)
}

func testBinary(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

func TestCodexTurnsAndResume(t *testing.T) {
	h := newHarness(t)
	session := h.runEngine("codex", testBinary(t), []string{"--effort", "max"}, "first")
	finished := h.waitFor(session.ID, statusDone)
	if finished.NativeID != "thr-1" {
		t.Fatalf("native id = %q", finished.NativeID)
	}
	if got := strings.Join(h.texts(session.ID), ","); got != "first,echo first" {
		t.Fatalf("texts = %s", got)
	}
	if out, code := h.cli("session", "send", session.ID, "second"); code != 0 || !strings.Contains(out, "started") {
		t.Fatalf("send: %s", out)
	}
	h.waitForText(session.ID, "echo second")
	h.waitFor(session.ID, statusDone)
	calls := h.calls()
	if !strings.Contains(calls, "thread/resume thread=thr-1") {
		t.Fatalf("calls = %s", calls)
	}
	// Codex has no max, so the unified scale's top maps to its own top.
	if !strings.Contains(calls, "turn/start thread=thr-1 effort=xhigh") {
		t.Fatalf("calls = %s", calls)
	}
}

func TestCodexSendSteersRunningTurn(t *testing.T) {
	h := newHarness(t)
	session := h.runEngine("codex", testBinary(t), nil, "hang")
	h.waitForText(session.ID, "ready")
	// The turn becomes steerable just after its first event; input before that queues.
	time.Sleep(500 * time.Millisecond)
	out, code := h.cli("session", "send", session.ID, "go on")
	if code != 0 || !strings.Contains(out, "steered") {
		t.Fatalf("send: %s", out)
	}
	h.waitFor(session.ID, statusDone)
	if got := strings.Join(h.texts(session.ID), ","); got != "hang,ready,go on,steered go on" {
		t.Fatalf("texts = %s", got)
	}
}

func waitForCall(h *harness, text string) {
	h.t.Helper()
	for i := 0; i < 1000; i++ {
		if data, err := os.ReadFile(h.args); err == nil && strings.Contains(string(data), text) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.t.Fatalf("%s never happened", text)
}

func TestCodexSurvivesKilledWorker(t *testing.T) {
	h := newHarness(t)
	session := h.runEngine("codex", testBinary(t), nil, "slow")
	h.waitForText(session.ID, "part one")
	h.killWorker(session.ID)
	h.waitFor(session.ID, statusDone)
	if got := strings.Join(h.texts(session.ID), ","); got != "slow,part one,part two" {
		t.Fatalf("texts = %s", got)
	}
	if n := strings.Count(h.calls(), "app-server started"); n != 1 {
		t.Fatalf("server started %d times", n)
	}
}

// The new worker must be able to talk to the same server, not only read from it.
func TestCodexCanBeSteeredAfterTakeover(t *testing.T) {
	h := newHarness(t)
	session := h.runEngine("codex", testBinary(t), nil, "hang")
	h.waitForText(session.ID, "ready")
	h.killWorker(session.ID)
	if out, code := h.cli("session", "show", session.ID); code != 0 {
		t.Fatalf("show: %s", out)
	}
	h.waitForSocket(session.ID)
	// Long enough for the new worker to replay the output and find the turn.
	time.Sleep(500 * time.Millisecond)
	out, code := h.cli("session", "send", session.ID, "wake")
	if code != 0 || !strings.Contains(out, "steered") {
		t.Fatalf("send: %s", out)
	}
	h.waitForText(session.ID, "steered wake")
	h.waitFor(session.ID, statusDone)
	if n := strings.Count(h.calls(), "app-server started"); n != 1 {
		t.Fatalf("server started %d times", n)
	}
	if got := strings.Join(h.texts(session.ID), ","); got != "hang,ready,wake,steered wake" {
		t.Fatalf("texts = %s", got)
	}
}

// A steer that fails becomes the next turn, and its text must appear only once.
func TestFailedSteerIsQueuedAndLoggedOnce(t *testing.T) {
	h := newHarness(t)
	session := h.runEngine("codex", testBinary(t), nil, "hang-no-steer")
	h.waitForText(session.ID, "ready")
	time.Sleep(500 * time.Millisecond)
	out, code := h.cli("session", "send", session.ID, "later")
	if code != 0 || !strings.Contains(out, "queued") {
		t.Fatalf("send: %s", out)
	}
	if out, code = h.cli("session", "send", session.ID, "finish"); code != 0 {
		t.Fatalf("send: %s", out)
	}
	h.waitForText(session.ID, "echo later")
	counts := map[string]int{}
	for _, text := range h.texts(session.ID) {
		counts[text]++
	}
	if counts["later"] != 1 {
		t.Fatalf("texts = %v", h.texts(session.ID))
	}
}

// fakeAgy prints agy's stream-json, joining nothing itself.
const fakeAgy = `#!/bin/sh
echo "$@" >> "$FAKE_ARGS"
echo '{"event":"init","init":{"conversation_id":"conv-1"}}'
echo '{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"hel"}}'
echo '{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"lo"}}'
echo '{"event":"result","result":{"conversation_id":"conv-1","response":"hello","status":"SUCCESS"}}'
`

func TestAgyTurnsAndResume(t *testing.T) {
	h := newHarness(t)
	bin := filepath.Join(filepath.Dir(h.fake), "agy")
	if err := os.WriteFile(bin, []byte(fakeAgy), 0700); err != nil {
		t.Fatal(err)
	}
	session := h.runEngine("agy", bin, []string{"--effort", "high", "--model", "m1"}, "first")
	finished := h.waitFor(session.ID, statusDone)
	if finished.NativeID != "conv-1" {
		t.Fatalf("native id = %q", finished.NativeID)
	}
	if got := strings.Join(h.texts(session.ID), ","); got != "first,hello" {
		t.Fatalf("texts = %s", got)
	}
	if out, code := h.cli("session", "send", session.ID, "second"); code != 0 {
		t.Fatalf("send: %s", out)
	}
	h.waitForSocketGone(session.ID)
	h.waitFor(session.ID, statusDone)
	lines := strings.Split(strings.TrimSpace(h.calls()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[1], "--conversation conv-1") || !strings.Contains(lines[1], "--effort high") {
		t.Fatalf("argv = %q", lines)
	}
}

// waitForSocketGone waits for a just-started turn to run, by its second CLI call.
func (h *harness) waitForSocketGone(string) {
	h.t.Helper()
	for i := 0; i < 1000; i++ {
		if strings.Count(h.calls(), "\n") >= 2 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.t.Fatal("second turn never started")
}
