//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/fakecli"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

// The remote owner resolves the gateway's stable native message ID locally. Both the
// queued request and the response contain only identities and the follow-up question.
func TestRemoteAgyCopyReadsHistoryOnlyOnOwner(t *testing.T) {
	for _, kind := range []string{"run", "fork"} {
		t.Run(kind, func(t *testing.T) { testRemoteAgyFork(t, kind) })
	}
}

func testRemoteAgyFork(t *testing.T, kind string) {
	f, db := newTestFleet(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	dir := t.TempDir()
	path := filepath.Join(dir, "agy")
	if err := os.WriteFile(path, []byte(fakecli.Agy), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONEAGENT_BIN_AGY", path)
	argsFile := filepath.Join(dir, "args")
	t.Setenv("FAKE_ARGS", argsFile)
	ref := store.Ref{Machine: f.cfg.Machine, Engine: "agy", NativeID: "source"}
	now := time.Now().UTC()
	key := local.Key{Engine: ref.Engine, NativeID: ref.NativeID}
	events := []store.Event{
		{Offset: 10, Event: engine.Event{Type: engine.TypeUser, Text: "private source text", Time: now}},
		{Offset: 15, Event: engine.Event{Type: engine.TypeToolUse, Tool: "Read", CallID: "read1", Input: json.RawMessage(`{"path":"example.txt"}`), Time: now.Add(time.Millisecond)}},
		{Offset: 16, Event: engine.Event{Type: engine.TypeToolResult, Tool: "Read", CallID: "read1", Output: "private tool evidence", Time: now.Add(2 * time.Millisecond)}},
		{Offset: 20, Event: engine.Event{Type: engine.TypeAssistant, Text: "selected answer", Time: now.Add(time.Second)}},
		{Offset: 30, Event: engine.Event{Type: engine.TypeUser, Text: "future question", Time: now.Add(2 * time.Second)}},
	}
	if err := db.Commit(ctx, key, local.Step{Complete: true, Meta: engine.SessionMeta{CWD: dir, State: engine.StateDone}, Events: events}); err != nil {
		t.Fatal(err)
	}
	cmd := store.Command{Kind: "run", Engine: "agy", Resume: ref.NativeID, Fork: true, ForkAt: store.AgyCopyPrefix + store.NativeMessageIdentity(ref, 20, 0), CWD: dir, Prompt: "new direction"}
	d := &daemon{sessions: f.manager, db: db, cfg: f.cfg, conversations: f.conversations}
	send := func() (string, string) {
		payload, err := json.Marshal(cmd)
		if err != nil {
			t.Fatal(err)
		}
		return d.execute(ctx, payload)
	}
	if kind == "fork" {
		cmd.Kind, cmd.Fork, cmd.ForkAt = "fork", false, ""
		cmd.ForkTarget = &engine.ForkTarget{Kind: engine.ForkAfter, ID: store.NativeMessageIdentity(ref, 20, 0)}
	}
	cmd.Version = cmd.RequiredVersion() - 1
	if _, failure := send(); failure == "" {
		t.Fatal("accepted a downgraded fork")
	}
	cmd.Version = cmd.RequiredVersion()
	d.cfg.Collect.ExcludeDirs = []string{dir}
	if _, failure := send(); failure == "" {
		t.Fatal("copied history from an excluded source")
	}
	d.cfg.Collect.ExcludeDirs = nil
	output, failure := send()
	if failure != "" {
		t.Fatal(failure)
	}
	if strings.Contains(output, "private source text") || strings.Contains(output, "selected answer") || strings.Contains(output, "private tool evidence") {
		t.Fatalf("response exposed source text: %s", output)
	}
	var started session.Session
	if err := json.Unmarshal([]byte(output), &started); err != nil || started.ID == "" || started.TurnID == "" {
		t.Fatalf("missing receipt: %s %v", output, err)
	}
	defer func() { _, _ = f.manager.Stop(context.Background(), started.ID) }()
	result, err := f.manager.WaitTurn(ctx, started.ID, started.TurnID)
	if err != nil || result.NativeID == ref.NativeID || result.NativeID == "" {
		t.Fatalf("new native session: %+v %v", result, err)
	}
	args, err := os.ReadFile(argsFile)
	if err != nil || !strings.Contains(string(args), "private source text") || !strings.Contains(string(args), "selected answer") || !strings.Contains(string(args), "private tool evidence") || strings.Contains(string(args), "future question") || strings.Contains(string(args), "--conversation source") {
		t.Fatalf("incorrect copy input: %s, %v", args, err)
	}
}

func TestFleetRemoteAgyCopySelectsIndependentSession(t *testing.T) {
	remote := &fakeFleetRemote{receipt: `{"id":"new-managed","engine":"agy","native_id":"new-native","turn_id":"new-turn"}`}
	f, _ := newTestFleet(t, remote)
	row := store.Session{Ref: store.Ref{Machine: "remote", Engine: "agy", NativeID: "original"}, CWD: "/repo"}
	key, route := fleetKey(row, f.cfg.Machine)
	f.routes[key], f.rows[key] = route, row
	at := store.AgyCopyPrefix + store.NativeMessageIdentity(row.Ref, 20, 0)
	branch, err := f.Fork(t.Context(), key, at, "new direction")
	if err != nil || branch.Key != remoteKey("remote", "agy", "new-native") || branch.ManagedID != "new-managed" {
		t.Fatalf("branch selected = %+v %v", branch, err)
	}
	if len(remote.commands) != 1 || len(remote.reads) != 0 {
		t.Fatalf("commands=%d remote history reads=%d", len(remote.commands), len(remote.reads))
	}
	cmd := remote.commands[0]
	if cmd.Kind != "fork" || cmd.ForkTarget == nil || cmd.ForkTarget.ID != strings.TrimPrefix(at, store.AgyCopyPrefix) || cmd.Resume != "original" || cmd.Prompt != "new direction" || cmd.RequiredVersion() != 10 {
		t.Fatalf("copy request=%+v", cmd)
	}
}
