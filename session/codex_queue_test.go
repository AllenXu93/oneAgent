//go:build darwin || linux

package session

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

func TestCodexNativeQueueOnWriterConflict(t *testing.T) {
	for _, action := range []string{"recover", "cancel", "missing receipt", "handoff gap", "lost submission"} {
		t.Run(action, func(t *testing.T) {
			h := newHarness(t)
			writer := filepath.Join(h.dir, "writer")
			queue := filepath.Join(h.dir, "native-queue")
			write := func(path string) {
				t.Helper()
				if err := os.WriteFile(path, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("FAKE_CODEX_WRITER", writer)
			t.Setenv("FAKE_CODEX_NATIVE_QUEUE", queue)
			if action == "missing receipt" {
				t.Setenv("FAKE_CODEX_QUEUE_NO_RECEIPT", "1")
			}
			started := h.runEngine("codex", testBinary(t), nil, "first")
			t.Cleanup(func() { _, _ = h.manager.Stop(context.Background(), started.ID) })
			h.waitFor(started.ID, StatusCompleted)
			write(writer)
			img := filepath.Join(h.dir, "sample.png")
			write(img)
			spec := TurnSpec{Prompt: "second"}
			if action == "recover" {
				spec.Images = []string{img}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			events := func() []engine.Event {
				t.Helper()
				got, err := h.manager.Read(ctx, ReadParams{ID: started.ID, Raw: true})
				if err != nil {
					t.Fatal(err)
				}
				return got.Events
			}
			sent, err := h.manager.Send(ctx, SendParams{ID: started.ID, Turn: spec})
			if err != nil {
				t.Fatal(err)
			}
			h.waitForText(started.ID, "已加入 Codex 队列，等待原会话执行。将沿用原会话的设置。")
			data, err := os.ReadFile(queue + ".request")
			if err != nil {
				t.Fatal(err)
			}
			var rpc struct {
				Params struct {
					Thread string `json:"threadId"`
					Client string `json:"clientUserMessageId"`
					Input  []struct {
						Type string `json:"type"`
						Text string `json:"text"`
						Path string `json:"path"`
					} `json:"input"`
				} `json:"params"`
			}
			if err := json.Unmarshal(data, &rpc); err != nil {
				t.Fatal(err)
			}
			p := rpc.Params
			if p.Thread != "thr-1" || p.Client != "oneagent-"+sent.TurnID || len(p.Input) != 1+len(spec.Images) ||
				p.Input[0].Type != "text" || p.Input[0].Text != "second" {
				t.Fatalf("unexpected queued request: %+v", p)
			}
			if len(spec.Images) > 0 && (p.Input[1].Type != "localImage" || p.Input[1].Path != img) {
				t.Fatalf("unexpected queued image: %+v", p.Input[1])
			}

			if action == "lost submission" {
				if err := os.Remove(queue); err != nil {
					t.Fatal(err)
				}
				result, err := h.manager.WaitTurn(ctx, started.ID, sent.TurnID)
				if err != nil || result.Status != StatusIncomplete || result.Error != engine.CodexQueueUnconfirmed {
					t.Fatalf("lost submission = %+v, %v", result, err)
				}
				h.waitFor(started.ID, StatusIncomplete)
				if calls := strings.Count(h.calls(), "thread/queue/add thread="); calls != 1 {
					t.Fatalf("lost submission was sent %d times, want once", calls)
				}
				return
			}
			if action == "cancel" {
				result, err := h.manager.Cancel(ctx, started.ID, sent.TurnID)
				if err != nil || result.Status != StatusCancelled {
					t.Fatalf("cancel = %+v, %v", result, err)
				}
				if _, err := os.Stat(queue); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("native queue item still exists: %v", err)
				}
			} else {
				if action == "handoff gap" {
					write(queue + ".handoff")
					h.killWorker(started.ID)
					if _, err := h.manager.Get(ctx, started.ID); err != nil {
						t.Fatal(err)
					}
					prior := strings.Count(h.calls(), "thread/turns/list thread=")
					deadline := time.Now().Add(3 * time.Second)
					for strings.Count(h.calls(), "thread/turns/list thread=") < prior+5 {
						got, err := h.manager.Turn(ctx, started.ID, sent.TurnID)
						if err != nil || got.Status != TurnInProgress {
							t.Fatalf("confirmed submission ended during native handoff: %+v, %v", got, err)
						}
						if time.Now().After(deadline) {
							t.Fatal("observer did not continue polling")
						}
						time.Sleep(10 * time.Millisecond)
					}
				}
				write(queue + ".start")
				h.waitForText(started.ID, "Codex 已在原会话开始执行。")
				if turn, err := h.manager.Turn(ctx, started.ID, sent.TurnID); err != nil || turn.Status != TurnInProgress {
					t.Fatalf("external running turn = %+v, %v", turn, err)
				}
				if action == "recover" {
					deadline := time.Now().Add(2 * time.Second)
					for {
						var thinking, toolResult bool
						for _, event := range events() {
							if event.TurnID != sent.TurnID {
								continue
							}
							thinking = thinking || event.Type == engine.TypeThinking && event.Text == "examining the request"
							toolResult = toolResult || event.Type == engine.TypeToolResult && event.Output == "working directory"
						}
						if thinking && toolResult {
							break
						}
						if !time.Now().Before(deadline) {
							t.Fatalf("queued image turn is still running but lacks progress: thinking=%v tool result=%v", thinking, toolResult)
						}
						time.Sleep(10 * time.Millisecond)
					}
					h.killWorker(started.ID)
				}
				write(queue + ".finish")
				result, err := h.manager.WaitTurn(ctx, started.ID, sent.TurnID)
				if err != nil || result.Status != StatusCompleted || result.NativeID != "thr-1" || result.Output != "queued second" {
					t.Fatalf("queued turn = %+v, %v", result, err)
				}
			}
			h.waitFor(started.ID, StatusCompleted)
			calls := h.calls()
			if starts, adds := strings.Count(calls, "turn/start thread="), strings.Count(calls, "thread/queue/add thread="); starts != 1 || adds != 1 {
				t.Fatalf("expected one normal turn start and one native queue add, got %d and %d\n%s", starts, adds, calls)
			}
			var userMessages, queueNotices, starts, replies, reasoning, toolUses, toolResults int
			for _, event := range events() {
				if event.TurnID != sent.TurnID {
					continue
				}
				switch {
				case event.Type == engine.TypeUser:
					userMessages++
					if event.ClientMessageID != p.Client {
						t.Fatalf("journal message ID = %q, sent %q", event.ClientMessageID, p.Client)
					}
				case event.Kind == engine.NoticeWriterBusy:
					queueNotices++
				case event.Text == "Codex 已在原会话开始执行。":
					starts++
				case event.Type == engine.TypeAssistant && event.Text == "queued second":
					replies++
				case event.Type == engine.TypeThinking && event.Text == "examining the request":
					reasoning++
				case event.Type == engine.TypeToolUse && event.CallID == "shell-1":
					toolUses++
				case event.Type == engine.TypeToolResult && event.CallID == "shell-1":
					toolResults++
				}
			}
			wantRan := 1
			if action == "cancel" {
				wantRan = 0
			}
			if userMessages != 1 || queueNotices != 1 || starts != wantRan || replies != wantRan ||
				reasoning != wantRan || toolUses != wantRan || toolResults != wantRan {
				t.Fatalf("unexpected transcript counts: users=%d queued=%d starts=%d replies=%d thinking=%d tool uses=%d results=%d",
					userMessages, queueNotices, starts, replies, reasoning, toolUses, toolResults)
			}
		})
	}
}

func TestCodexNativeQueueDeliversRuntimeContext(t *testing.T) {
	h := newHarness(t)
	writer := filepath.Join(h.dir, "writer")
	queue := filepath.Join(h.dir, "native-queue")
	t.Setenv("FAKE_CODEX_WRITER", writer)
	t.Setenv("FAKE_CODEX_NATIVE_QUEUE", queue)

	started := h.runEngine("codex", testBinary(t), nil, "first")
	t.Cleanup(func() { _, _ = h.manager.Stop(context.Background(), started.ID) })
	h.waitFor(started.ID, StatusCompleted)

	if err := os.WriteFile(writer, nil, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	const runtimeCtx = "[oneAgent Task Group]\ntask_root: mac:codex:r1"
	sent, err := h.manager.Send(ctx, SendParams{
		ID:   started.ID,
		Turn: TurnSpec{Prompt: "second queued", RuntimeContext: runtimeCtx},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.waitForText(started.ID, "已加入 Codex 队列，等待原会话执行。将沿用原会话的设置。")
	data, err := os.ReadFile(queue + ".request")
	if err != nil {
		t.Fatal(err)
	}
	var rpc struct {
		Params struct {
			Input []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"input"`
		} `json:"params"`
	}
	if err := json.Unmarshal(data, &rpc); err != nil {
		t.Fatal(err)
	}
	if len(rpc.Params.Input) != 1 {
		t.Fatalf("unexpected queued input: %+v", rpc.Params.Input)
	}
	text := rpc.Params.Input[0].Text
	if !strings.Contains(text, "<oneagent-task-context>\n"+runtimeCtx+"\n</oneagent-task-context>") ||
		engine.StripTaskContext(text) != "second queued" {
		t.Fatalf("queued text did not carry clean task context envelope: %q", text)
	}
	if res, err := h.manager.Cancel(ctx, started.ID, sent.TurnID); err != nil || res.Status != StatusCancelled {
		t.Fatalf("cancel = %+v, %v", res, err)
	}
}

func TestCodexWaitsForWriterWithExplicitServiceTier(t *testing.T) {
	h := newHarness(t)
	writer := filepath.Join(h.dir, "writer")
	t.Setenv("FAKE_CODEX_WRITER", writer)
	t.Setenv("FAKE_CODEX_NATIVE_QUEUE", filepath.Join(h.dir, "native-queue"))
	started := h.runEngine("codex", testBinary(t), nil, "first")
	t.Cleanup(func() { _, _ = h.manager.Stop(context.Background(), started.ID) })
	h.waitFor(started.ID, StatusCompleted)
	if err := os.WriteFile(writer, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.manager.Send(t.Context(), SendParams{
		ID: started.ID, Turn: TurnSpec{Prompt: "second", ServiceTier: engine.CodexFast},
	}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(4 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if strings.Contains(h.calls(), "thread/queue/add thread=") {
			t.Fatal("explicit Fast request was submitted to an external queue without its tier")
		}
		current, err := readSession(h.manager.root, started.ID)
		if err != nil {
			t.Fatal(err)
		}
		if current.Active != nil && current.Active.WaitingForWriter {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("never waited for the native writer")
		}
	}
	if err := os.Remove(writer); err != nil {
		t.Fatal(err)
	}
	h.waitForText(started.ID, "echo second")
	if calls := h.calls(); !strings.Contains(calls, "turn/start thread=thr-1 effort= tier=priority") ||
		strings.Contains(calls, "thread/queue/add thread=") {
		t.Fatalf("expected the requested tier on turn/start after resume: %s", calls)
	}
}
