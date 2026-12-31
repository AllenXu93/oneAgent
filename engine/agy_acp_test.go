package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const agyRegionFailure = "FAILED_PRECONDITION (code 400): User location is not supported for the API use."

func fakeAgyACP() {
	var active int64
	var replayOnPrompt bool
	sid := fakeNewID
	ready := func() {
		fakePrint(fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":"tool_call","toolCallId":"t1","name":"run_command","title":"sleep","status":"in_progress"}}}`, sid))
	}
	chunk := func(text string) {
		fakePrint(fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":%q}}}}`, sid, text))
	}
	reply := func(id int64, result string) {
		fakePrint(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":%s}`, id, result))
	}
	fail := func(id int64, code int, message string) {
		fakePrint(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"error":{"code":%d,"message":%q}}`, id, code, message))
	}
	const end = `{"stopReason":"end_turn","usage":{"inputTokens":7,"outputTokens":3,"cachedReadTokens":2}}`
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		fakeLog("rpc %s", scanner.Text())
		var m struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
			Params struct {
				Session string `json:"sessionId"`
				Prompt  []struct {
					Text string `json:"text"`
				} `json:"prompt"`
			} `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &m) != nil {
			continue
		}
		switch m.Method {
		case "initialize":
			if strings.HasPrefix(fakeMode(), "fork-") {
				reply(m.ID, `{"protocolVersion":1,"agentCapabilities":{"loadSession":true,"sessionCapabilities":{"fork":{}}}}`)
			} else if fakeMode() == "acp-no-images" {
				reply(m.ID, `{"protocolVersion":1}`)
			} else if fakeMode() == "acp-replays-history" {
				reply(m.ID, `{"protocolVersion":1,"agentInfo":{"version":"1.5.18"},"agentCapabilities":{"loadSession":true,"promptCapabilities":{"image":true}}}`)
			} else if fakeMode() == "acp-early-load-reply" {
				reply(m.ID, `{"protocolVersion":1,"agentInfo":{"version":"1.5.14"},"agentCapabilities":{"loadSession":true,"promptCapabilities":{"image":true}}}`)
			} else {
				reply(m.ID, `{"protocolVersion":1,"agentCapabilities":{"promptCapabilities":{"image":true}}}`)
			}
		case "session/fork":
			switch fakeMode() {
			case "fork-error":
				fail(m.ID, -32602, "cannot fork")
				continue
			case "fork-parent":
				sid = m.Params.Session
			case "fork-empty":
				sid = ""
			default:
				sid = fakeForkID
			}
			chunk("old reply")
			reply(m.ID, fmt.Sprintf(`{"sessionId":%q,"models":{"currentModelId":"gemini-4-neon"},"configOptions":[{"id":"model","currentValue":"gemini-4-neon"},{"id":"thought_level","currentValue":"high"},{"id":"mode","currentValue":"default"}]}`, sid))
		case "session/new", "session/resume", "session/load":
			if m.Params.Session != "" {
				sid = m.Params.Session
			}
			if fakeMode() == "acp-replays-history" {
				if m.Method == "session/load" {
					chunk("old reply")
					ready()
				}
				replayOnPrompt = m.Method == "session/resume"
			}
			if fakeMode() == "acp-early-load-reply" {
				replayOnPrompt = m.Method == "session/load"
			}
			reply(m.ID, fmt.Sprintf(`{"sessionId":%q,"models":{"currentModelId":%q},"configOptions":[{"id":"thought_level","currentValue":"high"},{"id":"mode","currentValue":"accept-edits"}]}`, sid, fakeModel))
		case "session/prompt":
			if fakeMode() == "suggestion" {
				chunk(fakeReply)
				reply(m.ID, end)
				fakeACPSuggestions(sid)
				continue
			}
			if active != 0 {
				text := m.Params.Prompt[0].Text
				if text == "refused" {
					fail(m.ID, -32602, "invalid steer")
					continue
				}
				if text == "refused after completion" {
					chunk(fakeReply)
					reply(active, end)
					fail(m.ID, -32602, "invalid steer")
					continue
				}
				reply(active, end)
				active = m.ID
				fakePrint(fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":{"sessionUpdate":"usage_update","used":12}}}`, sid))
				if text == "take over" {
					fakeWaitGate()
				}
				if text != "keep working" {
					chunk("steered " + text)
					reply(active, end)
					active = 0
				}
				continue
			}
			active = m.ID
			if strings.HasPrefix(fakeMode(), "fork-") {
				if m.Params.Session != fakeForkID || len(m.Params.Prompt) != 1 || m.Params.Prompt[0].Text != "hello" {
					fail(m.ID, -32602, "wrong prompt or session")
					continue
				}
				chunk(fakeReply)
				reply(active, end)
				continue
			}
			if replayOnPrompt {
				chunk("old reply")
				ready()
			}
			switch fakeMode() {
			case "crash":
				fakeCrash()
			case "fail", "reject":
				fail(active, -32603, "boom")
			case "provider-failure", "provider-failure-after-text":
				if fakeMode() == "provider-failure-after-text" {
					chunk("partial answer")
				}
				chunk("\n⚠ ")
				chunk(agyRegionFailure + "\n")
				reply(active, end)
			case "noresult":
				chunk(fakeProcess)
				ready()
				return
			case "steer":
				chunk(fakeProcess)
				ready()
			default:
				chunk(fakeProcess)
				ready()
				if fakeMode() == "hold" || fakeMode() == "acp-replays-history" {
					fakeWaitGate()
				}
				chunk(fakeReply)
				reply(active, end)
			}
		}
	}
}

func TestAgyACPProviderFailureIsNotAnAnswer(t *testing.T) {
	for _, tc := range []struct{ mode, output string }{
		{"provider-failure", ""},
		{"provider-failure-after-text", "partial answer"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			h := newHarness(t, agyDriver{}, tc.mode)
			out := h.run(h.request(false))
			if out.result.Err == nil || out.result.Err.Error() != agyRegionFailure || out.result.Output != tc.output {
				t.Fatalf("result = %+v", out.result)
			}
			for _, event := range out.events {
				if event.Type == TypeAssistant && event.Text != tc.output {
					t.Fatalf("persisted an error as a reply: %+v", event)
				}
			}
		})
	}
}

func TestAgyACPResumeDoesNotPublishHistory(t *testing.T) {
	for _, mode := range []string{"acp-replays-history", "acp-early-load-reply"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t, agyDriver{}, mode)
			req := h.request(false)
			req.Resume, req.Deltas = "existing-session", true
			if err := os.WriteFile(h.gate, nil, 0600); err != nil {
				t.Fatal(err)
			}
			out := h.run(req)
			if out.result.Err != nil || out.result.Output != fakeReply || out.result.NativeID != req.Resume {
				t.Fatalf("result = %+v", out.result)
			}
			var toolCalls int
			for _, event := range out.events {
				if event.Text == "old reply" {
					t.Fatalf("history was published as a live %s", event.Type)
				}
				if event.Type == TypeToolUse {
					toolCalls++
				}
			}
			if toolCalls != 1 || !out.hasText(fakeProcess) || !out.hasText(fakeReply) {
				t.Fatalf("live events = %+v", out.events)
			}
		})
	}
}

func TestAgyACPTakeoverDoesNotPublishHistory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("managed mode is macOS and Linux only")
	}
	h := newHarness(t, agyDriver{}, "acp-replays-history")
	req := h.request(true)
	req.Resume, req.Deltas = "existing-session", true
	started := make(chan Proc, 1)
	ready := make(chan struct{}, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	turn, err := h.driver.Start(ctx, req, Sink{
		Proc: func(p Proc) { started <- p },
		Event: func(e Event) {
			if e.Type == TypeToolUse {
				ready <- struct{}{}
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal("the first worker never reached the live tool call")
	}
	proc := <-started
	req.Adopt = &proc
	var out outcome
	adopted, err := h.driver.Start(ctx, req, out.sink(nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.gate, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if result := waitResult(t, adopted); result.Err != nil || result.Output != fakeReply {
		t.Fatalf("takeover result = %+v", result)
	}
	waitResult(t, turn)
	for _, event := range out.events {
		if event.Text == "old reply" {
			t.Fatalf("takeover published history as a live %s", event.Type)
		}
	}
	if !out.hasText(fakeProcess) {
		t.Fatalf("takeover lost live progress: %+v", out.events)
	}
}

func TestAgyACPSteering(t *testing.T) {
	h := newHarness(t, agyDriver{}, "steer")
	turn, ready := startAgySteeringTest(t, h, h.request(false))
	<-ready
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := turn.Steer(ctx, "refused"); err == nil {
		t.Fatal("a rejected prompt was accepted")
	}
	if err := turn.Steer(ctx, "keep working"); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-turn.Done:
		t.Fatalf("the first prompt's early reply ended the turn: %+v", result)
	default:
	}
	if err := turn.Steer(ctx, "finish"); err != nil {
		t.Fatal(err)
	}
	if result := waitResult(t, turn); result.Err != nil || result.Output != "steered finish" {
		t.Fatalf("result = %+v", result)
	}
	if err := turn.Steer(ctx, "too late"); err == nil {
		t.Fatal("an ended turn accepted new input")
	}
}

func TestAgyACPRejectionAfterEarlierReply(t *testing.T) {
	h := newHarness(t, agyDriver{}, "steer")
	turn, ready := startAgySteeringTest(t, h, h.request(false))
	<-ready
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := turn.Steer(ctx, "refused after completion"); err == nil {
		t.Fatal("the original prompt reply was mistaken for a steering receipt")
	}
	if result := waitResult(t, turn); result.Err != nil || result.Output != fakeReply {
		t.Fatalf("result = %+v", result)
	}
}

func TestAgyACPTakeoverAfterSteer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("managed mode is macOS and Linux only")
	}
	h := newHarness(t, agyDriver{}, "steer")
	req := h.request(true)
	started := make(chan Proc, 1)
	ready := make(chan struct{}, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	turn, err := h.driver.Start(ctx, req, Sink{
		Proc: func(p Proc) { started <- p },
		Event: func(e Event) {
			if e.Type == TypeToolUse {
				ready <- struct{}{}
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	<-ready
	if err := turn.Steer(ctx, "take over"); err != nil {
		t.Fatal(err)
	}
	proc := <-started
	req.Adopt = &proc
	adopted, err := h.driver.Start(ctx, req, Sink{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.gate, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if result := waitResult(t, adopted); result.Err != nil || result.Output != "steered take over" {
		t.Fatalf("takeover result = %+v", result)
	}
	waitResult(t, turn)
}

func TestAgyLegacyPrintFallback(t *testing.T) {
	h := newHarness(t, agyDriver{}, "legacy")
	managed := runtime.GOOS != "windows"
	req := h.request(managed)
	o := h.run(req)
	if o.result.Err != nil || o.result.Output != fakeReply || o.turn.Steer != nil {
		t.Fatalf("legacy result = %+v", o.result)
	}
	if managed {
		if _, err := os.Stat(filepath.Join(req.Dir, "stdin.fifo")); !os.IsNotExist(err) {
			t.Fatalf("print fallback kept an ACP FIFO: %v", err)
		}
	}
}

func startAgySteeringTest(t *testing.T, h *harness, req Request) (*Turn, <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	ready := make(chan struct{})
	turn, err := h.driver.Start(ctx, req, Sink{Event: func(e Event) {
		if e.Type == TypeToolUse {
			close(ready)
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	return turn, ready
}

func TestAgyACPAsideFork(t *testing.T) {
	h := newHarness(t, agyDriver{}, "fork-ok")
	req := h.request(true)
	req.Fork, req.Resume, req.NoTools, req.Model = true, "parent", true, "gemini-4-neon-high"
	out := h.run(req)
	log := h.logged()
	if out.result.Err != nil || out.result.NativeID != fakeForkID || out.result.Output != fakeReply || out.hasText("old reply") {
		t.Fatalf("result %+v log %s", out.result, log)
	}
	if !strings.Contains(log, `"--agent" "oneagent-notools-`) || strings.Contains(log, "--dangerously") || strings.Contains(log, "--print") || strings.Count(log, `"method":"session/fork"`) != 1 || strings.Count(log, `"method":"session/prompt"`) != 1 || strings.Count(log, `"sessionId":"parent"`) != 1 || strings.Contains(log, "session/set_config_option") {
		t.Fatal(log)
	}
	if _, err := os.Stat(filepath.Join(req.CWD, ".agents")); !os.IsNotExist(err) {
		t.Fatal("wrote a private agent to the project")
	}
}

func TestAgyForkNeverFallsBackToParent(t *testing.T) {
	for _, mode := range []string{"legacy", "ok", "fork-error", "fork-parent", "fork-empty"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t, agyDriver{}, mode)
			req := h.request(false)
			req.Fork, req.Resume, req.NoTools = true, "parent", true
			out := h.run(req)
			log := h.logged()
			if out.result.Err == nil || out.result.NativeID != "" || len(out.natives) > 0 || strings.Contains(log, "session/prompt") || strings.Contains(log, "--print") || strings.Contains(log, "session/resume") || strings.Contains(log, "session/load") {
				t.Fatalf("%+v %s", out.result, log)
			}
		})
	}
}
