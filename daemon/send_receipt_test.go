//go:build darwin || linux

package daemon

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
	"github.com/AllenXu93/oneAgent/internal/fakecli"
	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

func TestFleetLocalPlainSendHasOneDurableTurn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	if err := os.WriteFile(bin, []byte(fakecli.Claude), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONEAGENT_BIN_CLAUDE", bin)
	t.Setenv("FAKE_ARGS", filepath.Join(dir, "args"))
	f, db := newTestFleet(t, nil)
	ctx := t.Context()

	newRequest := FleetNewSession{Engine: "claude", Dir: dir, Text: "first", RequestID: "create_request_id_1"}
	started, err := f.NewSession(ctx, newRequest)
	if err != nil || started.Key == "" || started.TurnID == "" {
		t.Fatalf("start = %+v %v", started, err)
	}
	defer func() { _, _ = f.manager.Stop(ctx, started.ManagedID) }()
	newRequest.PromptSuggestions = true // Changing a display preference must not resubmit a turn.
	if replay, err := f.NewSession(ctx, newRequest); err != nil || replay != started {
		t.Fatalf("create retry = %+v %v, want %+v", replay, err, started)
	}
	waitFor(t, ctx, "first turn started", func() bool {
		_, _ = f.List(ctx)
		_, _, ok := f.lookup(started.Key)
		return ok
	})
	f.forgetFleetRows([]string{started.Key})
	req := FleetSend{Key: started.Key, Text: "second", RequestID: "text_request_id_2", Queue: true}
	sent, err := f.Send(ctx, req)
	if err != nil || sent.TurnID == "" || sent.TurnID == started.TurnID {
		t.Fatalf("send = %+v %v", sent, err)
	}
	req.PromptSuggestions = true
	if replay, err := f.Send(ctx, req); err != nil || replay != sent {
		t.Fatalf("send retry = %+v %v, want %+v", replay, err, sent)
	}
	if receipt, err := db.SendReceipt(ctx, req.Key, req.RequestID); err != nil || receipt.State != store.SendAccepted {
		t.Fatalf("durable receipt = %+v %v", receipt, err)
	}
	req.Text = "different"
	if _, err = f.Send(ctx, req); !errors.Is(err, store.ErrRequestConflict) {
		t.Fatalf("reused ID for a different payload: %v", err)
	}
	waitFor(t, ctx, "accepted turn completed", func() bool {
		current, err := f.manager.Get(ctx, started.Key)
		return err == nil && current.TurnID == sent.TurnID && session.Terminal(current.Status)
	})
	tr, err := f.manager.Read(ctx, session.ReadParams{ID: started.Key})
	if err != nil {
		t.Fatal(err)
	}
	var count int
	for _, event := range tr.Events {
		if event.Type == engine.TypeUser && event.Text == "second" && event.TurnID == sent.TurnID {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("send produced %d user messages: %+v", count, tr.Events)
	}
}

func TestKeyedCreateReportsWorkerStartupFailure(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	if err := os.WriteFile(bin, []byte(fakecli.Claude), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONEAGENT_BIN_CLAUDE", bin)
	f, db := newTestFleet(t, nil)
	// The worker opens this file before it can take the first turn.
	if err := os.Mkdir(filepath.Join(f.manager.Root(), ".socket-root.lock"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	req := FleetNewSession{Engine: "claude", Dir: dir, Text: "first", RequestID: "worker-startup-failure"}
	_, localErr := f.NewSession(ctx, req)
	if localErr == nil || !strings.Contains(localErr.Error(), "failed to start") {
		t.Fatalf("local create = %v", localErr)
	}
	if _, err := f.NewSession(ctx, req); err == nil || err.Error() != localErr.Error() {
		t.Fatalf("local retry = %v; want %v", err, localErr)
	}
	if receipt, err := db.SendReceipt(ctx, "", req.RequestID); err != nil || receipt.State != store.SendRejected || receipt.Failure != localErr.Error() {
		t.Fatalf("local receipt = %+v, %v", receipt, err)
	}

	sink := memstore.New()
	command := store.Command{Kind: "run", Engine: req.Engine, CWD: dir, Prompt: req.Text, RequestKey: req.RequestID}
	id, err := sink.Enqueue(ctx, f.cfg.Machine, command)
	if err != nil {
		t.Fatal(err)
	}
	d := &daemon{cfg: f.cfg, sessions: f.manager, db: db, sink: sink}
	if err = d.commandsOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if _, failure, done, err := sink.Result(ctx, id); err != nil || !done || !strings.Contains(failure, "failed to start") {
		t.Fatalf("remote result: done = %v, failure = %q, err = %v", done, failure, err)
	}
}

func TestConcurrentNativePromptsDoNotInheritManagedTurn(t *testing.T) {
	at := time.Now()
	native := []observedEvent{
		{source: "native-1", event: engine.Event{Type: engine.TypeUser, Text: "repeat", Time: at.Add(time.Second)}},
		{source: "native-2", event: engine.Event{Type: engine.TypeAssistant, Text: "answer", Time: at.Add(2 * time.Second)}},
		{source: "native-3", event: engine.Event{Type: engine.TypeUser, Text: "repeat", Time: at.Add(3 * time.Second)}},
		{source: "native-4", event: engine.Event{Type: engine.TypeAssistant, Text: "another", Time: at.Add(4 * time.Second)}},
	}
	worker := []observedEvent{
		{source: "worker-1", event: engine.Event{Type: engine.TypeUser, Text: "repeat", Time: at, TurnID: "managed"}},
		{source: "worker-2", event: engine.Event{Type: engine.TypeAssistant, Text: "answer", Time: at.Add(5 * time.Second), TurnID: "managed"}},
	}
	got := reconcileConversation(native, worker, session.Session{TurnID: "managed", Status: session.StatusCompleted}, nil)
	if len(got) != len(native)+len(worker) {
		t.Fatalf("independent observations merged: %+v", got)
	}
	for _, entry := range got {
		if entry.NativeLink != nil {
			t.Fatalf("ambiguous event got a managed link: %+v", entry)
		}
	}
}

func TestQueuedRemoteSendResumesAStoppedNativeConversation(t *testing.T) {
	testStoppedApproval(t, true)
}

func TestFleetStoppedApproval(t *testing.T) {
	testStoppedApproval(t, false)
}

func testStoppedApproval(t *testing.T, remote bool) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	if err := os.WriteFile(bin, []byte(fakecli.Claude), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONEAGENT_BIN_CLAUDE", bin)
	argsFile := filepath.Join(dir, "args")
	t.Setenv("FAKE_ARGS", argsFile)
	f, db := newTestFleet(t, nil)
	ctx := t.Context()
	started, err := f.NewSession(ctx, FleetNewSession{Engine: "claude", Dir: dir, Text: "hang", Interactive: true, RequestID: "create_stoppable_run"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = f.manager.Stop(ctx, started.ManagedID) }()
	waitFor(t, ctx, "native identity known", func() bool {
		row, err := f.manager.Get(ctx, started.ManagedID)
		return err == nil && row.NativeID == "native-1"
	})
	stopped, err := f.manager.Stop(ctx, started.ManagedID)
	if err != nil || stopped.Status != session.StatusCancelled {
		t.Fatalf("stop = %+v, %v", stopped, err)
	}
	key := local.Key{Engine: "claude", NativeID: "native-1"}
	if err = db.Commit(ctx, key, local.Step{Complete: true, Meta: engine.SessionMeta{CWD: dir}}); err != nil {
		t.Fatal(err)
	}
	if err = db.RecordManaged(ctx, key, started.ManagedID, stopped.Status, stopped.IncompleteReason, ""); err != nil {
		t.Fatal(err)
	}
	if !remote {
		_, _ = f.List(ctx)
		sent, err := f.Send(ctx, FleetSend{Key: started.Key, Text: "desktop follow-up"})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _, _ = f.manager.Stop(ctx, sent.ManagedID) }()
		next, err := f.manager.Get(ctx, sent.ManagedID)
		if err != nil || !next.Interactive {
			t.Fatalf("desktop resumed without approval: %+v %v", next, err)
		}
		return
	}
	command := store.Command{Kind: "send_message", Engine: key.Engine, NativeID: key.NativeID, Text: "scheduled follow-up", Queue: true}
	command.Version = command.RequiredVersion()
	payload, _ := json.Marshal(command)
	d := &daemon{cfg: f.cfg, sessions: f.manager, db: db}
	output, failure := d.execute(ctx, payload)
	var sent session.SendResult
	if failure != "" || json.Unmarshal([]byte(output), &sent) != nil || sent.TurnID == "" || sent.Mode != "started" {
		t.Fatalf("scheduled send failed to resume: %s %s", output, failure)
	}
	waitFor(t, ctx, "CLI resumed", func() bool {
		data, err := os.ReadFile(argsFile)
		for _, line := range strings.Split(string(data), "\n") {
			if err == nil && strings.Contains(line, "--resume native-1") && strings.Contains(line, "--permission-prompt-tool stdio") {
				return true
			}
		}
		return false
	})
}

func TestRequestIDAllowsSteeringWithoutDuplicate(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f, _ := newTestFleet(t, nil)
	ctx := t.Context()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	started, err := f.manager.Run(ctx, session.RunParams{Engine: "codex", Bin: bin, CWD: t.TempDir(), Turn: session.TurnSpec{Prompt: "hang"}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = f.manager.Stop(ctx, started.ID) }()
	waitCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	waitFor(t, waitCtx, "codex ready", func() bool {
		_, _ = f.List(ctx)
		tr, err := f.manager.Read(ctx, session.ReadParams{ID: started.ID})
		if err != nil {
			return false
		}
		for _, e := range tr.Events {
			if e.Text == "ready" {
				return true
			}
		}
		return false
	})
	req := FleetSend{Key: started.ID, Text: "continue", RequestID: "steer_request_12345"}
	sent, err := f.Send(ctx, req)
	if err != nil || sent.Mode != "steered" || sent.TurnID != started.TurnID {
		t.Fatalf("steer: %+v %v", sent, err)
	}
	if again, err := f.Send(ctx, req); err != nil || again != sent {
		t.Fatalf("retry: %+v %v", again, err)
	}
}
