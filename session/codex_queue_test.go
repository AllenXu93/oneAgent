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
	"github.com/AllenXu93/oneAgent/pkg/memory"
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
					waiting, err := h.manager.Send(ctx, SendParams{ID: started.ID, QueueOnly: true, Turn: TurnSpec{Prompt: "wait", Images: []string{img}}})
					if err != nil || waiting.Mode != "queued" {
						t.Fatalf("queue: %+v %v", waiting, err)
					}
					items, err := h.manager.Queued(started.ID)
					if err != nil || len(items) != 1 || items[0].Steerable || !items[0].ExternalWriter || !items[0].HasImages {
						t.Fatalf("external queue: %+v %v", items, err)
					}
					got, err := h.manager.Steer(ctx, started.ID, waiting.TurnID)
					if err != nil || got.Mode != "queued" || got.TurnID != waiting.TurnID || strings.Contains(h.calls(), "turn/steer ") {
						t.Fatalf("external steer: %+v %v", got, err)
					}
					if err := h.manager.RemoveQueued(ctx, started.ID, waiting.TurnID); err != nil {
						t.Fatal(err)
					}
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
	const runtimeCtx = "[oneAgent Task Group]\ntask_root: mac:codex:r1"
	for _, tc := range []struct{ name, prompt, task string }{
		{"task", "second queued", runtimeCtx},
		{"mobile", "手机上看md文件优化下吧", ""},
		{"save", "记住：回答风格=简洁", ""},
		{"external", "first send to an existing thread", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			if _, err := memory.Manage(t.Context(), h.state, memory.Action{Kind: "configure", Project: h.dir, Enabled: true, Policy: memory.Policy{InjectSkill: true, Recall: true, At: "03:00"}}); err != nil {
				t.Fatal(err)
			}
			store, err := memory.Open(h.state, h.dir)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = store.Set(t.Context(), "private", "core-note-marker", true); err != nil {
				t.Fatal(err)
			}
			writer := filepath.Join(h.dir, "writer")
			queue := filepath.Join(h.dir, "native-queue")
			t.Setenv("FAKE_CODEX_WRITER", writer)
			t.Setenv("FAKE_CODEX_NATIVE_QUEUE", queue)

			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			var started Session
			if tc.name != "external" {
				started = h.runEngine("codex", testBinary(t), nil, "first")
				h.waitFor(started.ID, StatusCompleted)
			}
			if err := os.WriteFile(writer, nil, 0600); err != nil {
				t.Fatal(err)
			}
			turn := TurnSpec{Prompt: tc.prompt, RuntimeContext: tc.task}
			var turnID string
			if tc.name == "external" {
				// The first managed turn can already hit another writer. Its core notes
				// and Skill must stay out of thread/queue/add just like a continuation.
				started, err = h.manager.Run(ctx, RunParams{Engine: "codex", Bin: testBinary(t), CWD: h.dir, Resume: "thr-1", Turn: turn})
				turnID = started.TurnID
			} else {
				sent, e := h.manager.Send(ctx, SendParams{ID: started.ID, Turn: turn})
				turnID, err = sent.TurnID, e
			}
			t.Cleanup(func() { _, _ = h.manager.Stop(context.Background(), started.ID) })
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
			if want := engine.WrapTaskContext(tc.prompt, tc.task); text != want {
				t.Fatalf("queued input contains unexpected context: got %d bytes, want %d", len(text), len(want))
			}
			if tc.name == "save" {
				b, err := store.Read()
				if err != nil || len(b.Search("回答风格")) != 1 {
					t.Fatal("missing explicit save", err)
				}
			}
			if res, err := h.manager.Cancel(ctx, started.ID, turnID); err != nil || res.Status != StatusCancelled {
				t.Fatalf("cancel = %+v, %v", res, err)
			}
		})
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

func TestCodexSteerImages(t *testing.T) {
	h := newHarness(t)
	request := filepath.Join(h.dir, "steer.json")
	t.Setenv("FAKE_CODEX_STEER_REQUEST", request)
	ctx := context.Background()
	started := h.runEngine("codex", testBinary(t), nil, "hang")
	t.Cleanup(func() { _, _ = h.manager.Stop(ctx, started.ID) })
	h.waitForText(started.ID, "ready")
	images := []string{filepath.Join(h.dir, "b.png"), filepath.Join(h.dir, "a.png")}
	for _, path := range images {
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	sent, err := h.manager.Send(ctx, SendParams{ID: started.ID, QueueOnly: true, Turn: TurnSpec{Prompt: "look", Images: images}})
	if err != nil || sent.Mode != "queued" {
		t.Fatalf("queue: %+v %v", sent, err)
	}
	items, err := h.manager.Queued(started.ID)
	if err != nil || len(items) != 1 || !items[0].Steerable || !items[0].HasImages || items[0].SeparateTurn {
		t.Fatalf("queue: %+v %v", items, err)
	}
	result, err := h.manager.Steer(ctx, started.ID, sent.TurnID)
	if err != nil || result.Mode != "steered" || result.TurnID != started.TurnID {
		t.Fatalf("steer: %+v %v", result, err)
	}
	h.waitFor(started.ID, StatusCompleted)
	data, err := os.ReadFile(request)
	if err != nil {
		t.Fatal(err)
	}
	var rpc struct {
		Params struct {
			ExpectedTurnID, ThreadID, ClientUserMessageID string
			Input                                         []struct{ Type, Text, Path string }
		}
	}
	if err := json.Unmarshal(data, &rpc); err != nil {
		t.Fatal(err)
	}
	p := rpc.Params
	if p.ExpectedTurnID != "turn-1" || p.ThreadID != "thr-1" || p.ClientUserMessageID == "" ||
		len(p.Input) != 3 || p.Input[0].Text != "look" || p.Input[1].Type != "localImage" || p.Input[1].Path != images[0] ||
		p.Input[2].Type != "localImage" || p.Input[2].Path != images[1] {
		t.Fatalf("wrong steer payload: %+v", p)
	}
	if got := h.texts(started.ID); len(got) != 4 || got[2] != engine.MessageWithImages("look", images) || got[3] != "steered look" {
		t.Fatalf("unexpected transcript: %v", got)
	}
}

func TestCodexQueuePromptSuggestion(t *testing.T) {
	for _, mode := range []string{"ready", "unsupported", "stale", "hang", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t)
			writer, queue := filepath.Join(h.dir, "writer"), filepath.Join(h.dir, "queue")
			touch := func(path string) {
				t.Helper()
				if err := os.WriteFile(path, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("FAKE_CODEX_WRITER", writer)
			t.Setenv("FAKE_CODEX_NATIVE_QUEUE", queue)
			t.Setenv("FAKE_CODEX_DRAFT", mode)
			s := h.runEngine("codex", testBinary(t), nil, "first")
			defer func() { _, _ = h.manager.Stop(context.Background(), s.ID) }()
			h.waitFor(s.ID, StatusCompleted)
			touch(writer)
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			sent, err := h.manager.Send(ctx, SendParams{ID: s.ID, Turn: TurnSpec{Prompt: "second", PromptSuggestions: mode != "disabled"}})
			if err != nil {
				t.Fatal(err)
			}
			h.waitForText(s.ID, "已加入 Codex 队列，等待原会话执行。将沿用原会话的设置。")
			result := make(chan string, 1)
			go func() { result <- h.manager.PromptSuggestion(ctx, s.ID, sent.TurnID) }()
			touch(queue + ".start")
			h.waitForText(s.ID, "Codex 已在原会话开始执行。")
			touch(queue + ".finish")
			if mode == "hang" {
				for !strings.Contains(h.calls(), "turn/start thread=draft-only") {
					if ctx.Err() != nil {
						t.Fatalf("draft never began: %s", h.calls())
					}
					time.Sleep(10 * time.Millisecond)
				}
				h.waitFor(s.ID, StatusCompleted)
				cancel()
			}
			got := <-result
			want := ""
			if mode == "ready" {
				want = "继续验证这次改动"
			}
			if got != want || (mode != "hang" && ctx.Err() != nil) {
				t.Fatalf("got %q, want %q; calls %s", got, want, h.calls())
			}
			h.waitFor(s.ID, StatusCompleted)
			calls := h.calls()
			if strings.Count(calls, "thread/queue/add ") != 1 || strings.Contains(calls, "thread/sample ") || strings.Count(calls, "turn/start thread=thr-1 ") != 1 {
				t.Fatalf("replayed or sampled the original: %s", calls)
			}
			data, err := os.ReadFile(queue + ".draft")
			if mode == "unsupported" || mode == "disabled" {
				if !os.IsNotExist(err) {
					t.Fatal("unexpected inference")
				}
			} else if err != nil || string(data) != `{"assistant":"queued second","user":"second"}` {
				t.Fatalf("unexpected draft input %s: %v", data, err)
			}
			if strings.Contains(strings.Join(h.texts(s.ID), ","), "继续验证这次改动") {
				t.Fatal("suggestion entered history")
			}
		})
	}
}
