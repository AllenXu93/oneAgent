//go:build darwin || linux

package session

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/fakecli"
)

func (h *harness) runEngine(engineName, bin string, flags []string, prompt string) Session {
	h.t.Helper()
	p := RunParams{
		Engine: engineName,
		Bin:    bin,
		CWD:    h.dir,
		Turn:   TurnSpec{Prompt: prompt},
	}
	for i := 0; i < len(flags); i += 2 {
		switch flags[i] {
		case "--effort":
			p.Settings.Effort = flags[i+1]
		case "--model":
			p.Settings.Model = flags[i+1]
		}
	}
	started, err := h.manager.Run(context.Background(), p)
	if err != nil {
		h.t.Fatalf("run: %v", err)
	}
	return started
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
	for i := 0; i < 500; i++ {
		if conn, err := connect(h.manager.root, id); err == nil {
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
	finished := h.waitFor(session.ID, StatusCompleted)
	if finished.NativeID != "thr-1" {
		t.Fatalf("native id = %q", finished.NativeID)
	}
	// The mapped effort is in the transcript, once: the next turn runs the same.
	if got := strings.Join(h.texts(session.ID), ","); got != "first,echo first,effort: xhigh (requested max)" {
		t.Fatalf("texts = %s", got)
	}
	if sent, err := h.send(session.ID, "second"); err != nil || sent.Mode != "started" {
		t.Fatalf("send: %+v %v", sent, err)
	}
	h.waitForText(session.ID, "echo second")
	h.waitFor(session.ID, StatusCompleted)
	calls := h.calls()
	if !strings.Contains(calls, "thread/resume thread=thr-1") {
		t.Fatalf("calls = %s", calls)
	}
	// Codex has no max, so the unified scale's top maps to its own top.
	if !strings.Contains(calls, "turn/start thread=thr-1 effort=xhigh") {
		t.Fatalf("calls = %s", calls)
	}
}

func TestCodexServiceTierFollowsEachQueuedTurn(t *testing.T) {
	h := newHarness(t)
	started, err := h.manager.Run(context.Background(), RunParams{
		Engine: "codex", Bin: testBinary(t), CWD: t.TempDir(),
		Turn: TurnSpec{Prompt: "hang", ServiceTier: engine.CodexFast},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.waitForText(started.ID, "ready")
	sent, err := h.manager.Send(context.Background(), SendParams{
		ID: started.ID, Turn: TurnSpec{Prompt: "standard", ServiceTier: engine.CodexStandard},
	})
	if err != nil || sent.Mode != "queued" {
		t.Fatalf("send with tier override = %+v %v, want queued", sent, err)
	}
	if _, err := h.manager.Send(context.Background(), SendParams{
		ID: started.ID, Turn: TurnSpec{Prompt: "unblock", ServiceTier: engine.CodexFast},
	}); err != nil {
		t.Fatal(err)
	}
	h.waitFor(started.ID, StatusCompleted)
	calls := h.calls()
	if !strings.Contains(calls, "turn/start thread=thr-1 effort= tier=priority") ||
		!strings.Contains(calls, "turn/start thread=thr-1 effort= tier=default") {
		t.Fatalf("calls = %s", calls)
	}
}

func TestCodexSendWaitsForWriter(t *testing.T) {
	for _, action := range []string{"release", "recover", "cancel", "expire"} {
		t.Run(action, func(t *testing.T) {
			h := newHarness(t)
			writer := h.args + ".writer"
			t.Setenv("FAKE_CODEX_WRITER", writer)
			if err := os.WriteFile(writer, nil, 0600); err != nil {
				t.Fatal(err)
			}
			session := h.runEngine("codex", testBinary(t), nil, "first")
			t.Cleanup(func() { _, _ = h.manager.Stop(context.Background(), session.ID) })
			h.waitFor(session.ID, StatusCompleted)
			sent, err := h.send(session.ID, "second")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			for {
				current, err := readSession(h.manager.root, session.ID)
				if err != nil {
					t.Fatal(err)
				}
				if current.Active != nil && current.Active.WaitingForWriter && current.Active.Proc.PID == 0 {
					break
				}
				select {
				case <-ctx.Done():
					t.Fatalf("turn never waited for the writer: %+v", current.Active)
				case <-time.After(20 * time.Millisecond):
				}
			}
			if turn, err := h.manager.Turn(ctx, session.ID, sent.TurnID); err != nil || turn.Status != TurnInProgress {
				t.Fatalf("waiting turn = %+v, %v", turn, err)
			}
			if starts := strings.Count(h.calls(), "turn/start thread="); starts != 1 {
				t.Fatalf("turn/start calls while busy = %d, want only the first turn", starts)
			}
			wantStatus, wantStarts := StatusCompleted, 2
			var resumes int
			switch action {
			case "cancel":
				if turn, err := h.manager.Cancel(ctx, session.ID, sent.TurnID); err != nil || turn.Status != StatusCancelled {
					t.Fatalf("cancel returned %+v, %v", turn, err)
				}
				wantStatus, wantStarts = StatusCancelled, 1
			case "recover", "expire":
				h.killWorker(session.ID)
				// A retry can start between observing the wait and killing the worker.
				// Leave a process-free wait on disk for the replacement worker.
				if _, err = update(h.manager.root, session.ID, func(s *Session) error {
					s.Active.Proc.Kill()
					s.Active.Proc = engine.Proc{}
					if action == "expire" {
						s.Active.Started = time.Now().Add(-2 * time.Minute)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if action == "expire" {
					resumes = strings.Count(h.calls(), "thread/resume thread=")
					wantStatus, wantStarts = StatusIncomplete, 1
				}
			}
			if action != "expire" {
				if err := os.Remove(writer); err != nil {
					t.Fatal(err)
				}
			}
			turn, err := h.manager.WaitTurn(ctx, session.ID, sent.TurnID)
			if err != nil || turn.Status != wantStatus {
				t.Fatalf("result = %+v, %v, want %s", turn, err, wantStatus)
			}
			if wantStatus == StatusCompleted && (turn.Output != "echo second" || turn.NativeID != "thr-1") {
				t.Fatalf("resumed turn = %+v", turn)
			}
			if action == "expire" {
				if turn.ErrorKind != ErrorKindBusy || !strings.Contains(turn.Error, "消息未发送") {
					t.Fatalf("expired writer wait = %+v", turn)
				}
				h.waitFor(session.ID, StatusIncomplete)
				if got := strings.Count(h.calls(), "thread/resume thread="); got != resumes {
					t.Fatalf("resume calls after the cutoff = %d, want %d", got, resumes)
				}
			} else {
				h.waitFor(session.ID, StatusCompleted)
			}
			if starts := strings.Count(h.calls(), "turn/start thread="); starts != wantStarts {
				t.Fatalf("turn/start calls = %d, want %d", starts, wantStarts)
			}
			prompts, notices := 0, 0
			for _, event := range h.transcript(session.ID).Events {
				if event.TurnID != sent.TurnID {
					continue
				}
				if event.Type == engine.TypeUser && event.Text == "second" {
					prompts++
				}
				if event.Type == engine.TypeNotice && event.Kind == engine.NoticeWriterBusy {
					notices++
				}
				if event.Type == engine.TypeError && (action != "expire" || !engine.IsWriterConflict(event.Text)) {
					t.Fatalf("unexpected error in the transcript: %s", event.Text)
				}
			}
			if prompts != 1 || notices != 1 {
				t.Fatalf("transcript has %d prompts and %d wait notices, want one each", prompts, notices)
			}
		})
	}
}

func TestCodexSendSteersRunningTurn(t *testing.T) {
	h := newHarness(t)
	session := h.runEngine("codex", testBinary(t), nil, "hang")
	h.waitForText(session.ID, "ready")
	// The turn becomes steerable just after its first event; input before that queues.
	time.Sleep(500 * time.Millisecond)
	sent, err := h.send(session.ID, "go on")
	if err != nil || sent.Mode != "steered" {
		t.Fatalf("send: %+v %v", sent, err)
	}
	h.waitFor(session.ID, StatusCompleted)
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
	h.waitFor(session.ID, StatusCompleted)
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
	if _, err := h.manager.Get(context.Background(), session.ID); err != nil {
		t.Fatalf("show: %v", err)
	}
	h.waitForSocket(session.ID)
	// Long enough for the new worker to replay the output and find the turn.
	time.Sleep(500 * time.Millisecond)
	sent, err := h.send(session.ID, "wake")
	if err != nil || sent.Mode != "steered" {
		t.Fatalf("send: %+v %v", sent, err)
	}
	h.waitForText(session.ID, "steered wake")
	h.waitFor(session.ID, StatusCompleted)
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
	sent, err := h.send(session.ID, "later")
	if err != nil || sent.Mode != "queued" {
		t.Fatalf("send: %+v %v", sent, err)
	}
	if sent, err = h.send(session.ID, "finish"); err != nil {
		t.Fatalf("send: %+v %v", sent, err)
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

func TestCodexWatchNotificationJoinsActiveTurn(t *testing.T) {
	for _, tc := range []struct{ prompt, mode, answer string }{
		{"hang", "steered", "steered watch update"},
		{"hang-no-steer", "queued", "echo watch update"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			h := newHarness(t)
			started := h.runEngine("codex", testBinary(t), nil, tc.prompt)
			h.waitForText(started.ID, "ready")
			// The worker attaches the engine turn just after its first events.
			time.Sleep(500 * time.Millisecond)
			ctx := context.Background()
			send := func() SendResult {
				t.Helper()
				sent, err := h.manager.SendNotification(ctx, started.ID, "watch/key", "watch update")
				if err != nil {
					t.Fatal(err)
				}
				return sent
			}
			sent := send()
			if sent.Mode != tc.mode || (sent.TurnID == started.TurnID) != (tc.mode == "steered") {
				t.Fatalf("delivery: %+v", sent)
			}
			if again := send(); again.TurnID != sent.TurnID {
				t.Fatalf("repeated delivery: %+v, first %+v", again, sent)
			}
			if tc.mode == "queued" {
				items, err := h.manager.Queued(started.ID)
				if err != nil || len(items) != 1 || items[0].TurnID != sent.TurnID {
					t.Fatalf("queue: %+v %v", items, err)
				}
				if slices.Contains(h.texts(started.ID), "watch update") {
					t.Fatal("queued notification already appeared in the transcript")
				}
				if finish, err := h.send(started.ID, "finish"); err != nil || finish.Mode != "steered" {
					t.Fatalf("finish: %+v %v", finish, err)
				}
			}
			h.waitForText(started.ID, tc.answer)
			finished := h.waitFor(started.ID, StatusCompleted)
			if again := send(); again.TurnID != sent.TurnID {
				t.Fatalf("delivery after completion: %+v, first %+v", again, sent)
			}
			turns := 1
			if tc.mode == "queued" {
				turns = 2
			}
			if finished.Turns != turns || len(finished.Queue) != 0 {
				t.Fatalf("finished with %d turns and %d queued messages", finished.Turns, len(finished.Queue))
			}
			count := 0
			for _, event := range h.transcript(started.ID).Events {
				if event.Type == engine.TypeUser && event.Text == "watch update" {
					count++
					if event.TurnID != sent.TurnID {
						t.Fatalf("notification event: %+v", event)
					}
				}
			}
			if count != 1 {
				t.Fatalf("notification appeared %d times", count)
			}
		})
	}
}

func TestSteerSelectedQueuedMessage(t *testing.T) {
	for _, tc := range []struct {
		first   string
		mode    string
		replies []string
	}{
		{"hang", "steered", []string{"ready", "steered B", "echo A", "echo C"}},
		{"hang-no-steer", "queued", []string{"ready", "echo A", "echo B", "echo C"}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			h := newHarness(t)
			started := h.runEngine("codex", testBinary(t), nil, tc.first)
			h.waitForText(started.ID, "ready")
			ctx := context.Background()
			var ids []string
			for _, prompt := range []string{"A", "B", "C"} {
				sent, err := h.manager.Send(ctx, SendParams{ID: started.ID, QueueOnly: true, Turn: TurnSpec{Prompt: prompt}})
				if err != nil || sent.Mode != "queued" {
					t.Fatalf("queue %s: %+v %v", prompt, sent, err)
				}
				ids = append(ids, sent.TurnID)
			}
			snapshot, err := h.manager.Queued(started.ID)
			if err != nil || len(snapshot) != len(ids) {
				t.Fatalf("read queue: %+v %v", snapshot, err)
			}
			for i, item := range snapshot {
				if item.TurnID != ids[i] || item.Text != []string{"A", "B", "C"}[i] || !item.Steerable {
					t.Fatalf("queue item %d: %+v", i, item)
				}
			}
			wantID := started.TurnID
			if tc.mode == "queued" {
				after, err := h.manager.Queued(started.ID)
				if err != nil || !slices.Equal(after, snapshot) {
					t.Fatalf("queue snapshot after refusal: %+v %v", after, err)
				}
				wantID = ids[1]
			}
			sent, err := h.manager.Steer(ctx, started.ID, ids[1])
			if err != nil || sent.Mode != tc.mode || sent.TurnID != wantID {
				t.Fatalf("steer B: %+v %v", sent, err)
			}
			if tc.mode == "queued" {
				current, err := h.manager.Get(ctx, started.ID)
				if err != nil {
					t.Fatal(err)
				}
				var waiting []string
				for _, job := range current.Queue {
					waiting = append(waiting, job.TurnID)
				}
				if !slices.Equal(waiting, ids) {
					t.Fatalf("queue after refusal = %v, want %v", waiting, ids)
				}
				if slices.Contains(h.texts(started.ID), "B") {
					t.Fatal("refused steer appeared in transcript before its turn")
				}
				if sent, err := h.send(started.ID, "finish"); err != nil || sent.Mode != "steered" {
					t.Fatalf("finish: %+v %v", sent, err)
				}
			} else if _, err := h.manager.Steer(ctx, started.ID, ids[1]); err == nil {
				t.Fatal("an already steered message was accepted a second time")
			}
			h.waitFor(started.ID, StatusCompleted)
			var replies []string
			for _, text := range h.texts(started.ID) {
				if text == "ready" || strings.HasPrefix(text, "echo ") || strings.HasPrefix(text, "steered ") {
					replies = append(replies, text)
				}
			}
			if !slices.Equal(replies, tc.replies) {
				t.Fatalf("replies = %v, want %v", replies, tc.replies)
			}
			if after, err := h.manager.Queued(started.ID); err != nil || len(after) != 0 {
				t.Fatalf("queue after completion: %+v %v", after, err)
			}
		})
	}
}

func TestAgyTurnsAndResume(t *testing.T) {
	h := newHarness(t)
	bin := sharedCLI("agy", fakecli.Agy)
	session := h.runEngine("agy", bin, []string{"--effort", "high", "--model", "gemini-3.8-flash-low"}, "first")
	finished := h.waitFor(session.ID, StatusCompleted)
	if finished.NativeID != "conv-1" {
		t.Fatalf("native id = %q", finished.NativeID)
	}
	if finished.Model != "gemini-3.8-flash-low" || finished.ModelUsed != "gemini-3.8-flash" {
		t.Fatalf("requested model = %q, used model = %q", finished.Model, finished.ModelUsed)
	}
	if got := strings.Join(h.texts(session.ID), ","); got != "first,hello,model: gemini-3.8-flash, effort: high" {
		t.Fatalf("texts = %s", got)
	}
	if sent, err := h.send(session.ID, "second"); err != nil {
		t.Fatalf("send: %+v %v", sent, err)
	}
	h.waitForSocketGone(session.ID)
	h.waitFor(session.ID, StatusCompleted)
	lines := strings.Split(strings.TrimSpace(h.calls()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[1], "--conversation conv-1") {
		t.Fatalf("argv = %q", lines)
	}
	for _, line := range lines {
		if !strings.Contains(line, "--model gemini-3.8-flash --effort high") {
			t.Fatalf("argv = %q", line)
		}
	}
}

func TestAgyTurnRecordsFailureOnce(t *testing.T) {
	h := newHarness(t)
	const failure = "User location is not supported for the API use."
	bin := sharedCLI("agy-failing", `#!/bin/sh
echo '{"event":"result","result":{"status":"ERROR","error":"`+failure+`"}}'
exit 3
`)
	session := h.runEngine("agy", bin, nil, "first")
	if finished := h.waitFor(session.ID, StatusFailed); finished.Error != failure {
		t.Fatalf("session error = %q", finished.Error)
	}
	if got := strings.Join(h.texts(session.ID), "\n"); got != "first\n"+failure {
		t.Fatalf("texts = %q", got)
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

func TestCodexSameServiceTierCanJoinActiveTurn(t *testing.T) {
	for _, queued := range []bool{false, true} {
		name := "immediate"
		if queued {
			name = "from queue"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			ctx := t.Context()
			started, err := h.manager.Run(ctx, RunParams{
				Engine: "codex", Bin: testBinary(t), CWD: h.dir,
				Turn: TurnSpec{Prompt: "hang", ServiceTier: engine.CodexFast},
			})
			if err != nil {
				t.Fatal(err)
			}
			h.waitForText(started.ID, "ready")
			sent, err := h.manager.Send(ctx, SendParams{
				ID: started.ID, QueueOnly: queued,
				Turn: TurnSpec{Prompt: "unblock", ServiceTier: engine.CodexFast},
			})
			if err != nil {
				t.Fatal(err)
			}
			if queued {
				items, err := h.manager.Queued(started.ID)
				if err != nil || len(items) != 1 || !items[0].Steerable || items[0].SeparateTurn {
					t.Fatalf("queue = %+v, %v, want one steerable message", items, err)
				}
				sent, err = h.manager.Steer(ctx, started.ID, sent.TurnID)
			}
			if err != nil || sent.Mode != "steered" {
				t.Fatalf("same-tier follow-up = %+v, %v, want steered", sent, err)
			}
			h.waitFor(started.ID, StatusCompleted)
		})
	}
}

func TestCodexInheritedTierDoesNotJoinExplicitFastTurn(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	started, err := h.manager.Run(ctx, RunParams{
		Engine: "codex", Bin: testBinary(t), CWD: h.dir,
		Turn: TurnSpec{Prompt: "hang", ServiceTier: engine.CodexFast},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = h.manager.Stop(context.Background(), started.ID) })
	h.waitForText(started.ID, "ready")
	sent, err := h.manager.Send(ctx, SendParams{ID: started.ID, Turn: TurnSpec{Prompt: "inherit"}})
	if err != nil || sent.Mode != "queued" {
		t.Fatalf("inherited follow-up = %+v, %v, want queued", sent, err)
	}
	if _, err := h.manager.Steer(ctx, started.ID, sent.TurnID); err == nil {
		t.Fatal("queued inherited follow-up joined an explicit Fast turn")
	}
	if _, err := h.manager.Send(ctx, SendParams{
		ID: started.ID, Turn: TurnSpec{Prompt: "unblock", ServiceTier: engine.CodexFast},
	}); err != nil {
		t.Fatal(err)
	}
	h.waitForText(started.ID, "echo inherit")
	if !strings.Contains(h.calls(), "turn/start thread=thr-1 effort=\n") {
		t.Fatalf("queued follow-up did not inherit CLI settings: %s", h.calls())
	}
}
