//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/fakecli"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

func watchWait(t *testing.T, m *session.Manager, id, status string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		s, err := m.Get(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if s.Status == status {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("session %s did not reach %s", id, status)
}

func TestSessionWatchesPersistAndDeliverOnce(t *testing.T) {
	machine := newMachine(t, nil, "mac")
	d := machine.d
	ctx := context.Background()
	bin := filepath.Join(filepath.Dir(machine.state), "claude")
	if err := os.WriteFile(bin, []byte(fakecli.Claude), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_ARGS", bin+".args")
	run := func(prompt string) session.Session {
		t.Helper()
		s, err := d.sessions.Run(ctx, session.RunParams{Engine: "claude", Bin: bin, CWD: filepath.Dir(bin), Turn: session.TurnSpec{Prompt: prompt}})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	listener := run("listener")
	watchWait(t, d.sessions, listener.ID, session.StatusCompleted)
	target := run("split")
	p := SessionListen{Target: target.ID, Listener: listener.ID}
	watch, err := d.listenSession(ctx, p)
	if err != nil || watch.TurnID == "" {
		t.Fatalf("registration: %+v, %v", watch, err)
	}
	if _, err = d.listenSession(ctx, p); err != nil {
		t.Fatal(err)
	}
	watches, err := d.readSessionWatches()
	if err != nil || len(watches) != 1 {
		t.Fatalf("duplicate registration: %+v %v", watches, err)
	}
	if err = d.syncSessionWatches(ctx); err != nil {
		t.Fatal(err)
	}
	watches, _ = d.readSessionWatches()
	if len(watches) != 1 {
		t.Fatal("unfinished target was delivered")
	}
	// Restart the daemon while the target's worker is still running.
	restarted := newDaemon(Options{Log: io.Discard}, d.sessions, d.db)
	watchWait(t, d.sessions, target.ID, session.StatusCompleted)
	if err = restarted.syncSessionWatches(ctx); err != nil {
		t.Fatal(err)
	}
	watchWait(t, d.sessions, listener.ID, session.StatusCompleted)
	// Re-registering the same completed turn does not execute a second message.
	if _, err = restarted.listenSession(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err = restarted.syncSessionWatches(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := d.sessions.Read(ctx, session.ReadParams{ID: listener.ID})
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, e := range got.Events {
		if e.Type == engine.TypeUser && strings.Contains(e.Text, "[oneAgent session notification]") {
			count++
			if !strings.Contains(e.Text, target.ID) || !strings.Contains(e.Text, "status: completed") {
				t.Fatalf("notification: %s", e.Text)
			}
		}
	}
	if count != 1 {
		t.Fatalf("notifications: %d", count)
	}
	for _, prompt := range []string{"fail", "hang"} {
		failed := run(prompt)
		if prompt == "hang" {
			if _, err = d.sessions.Stop(ctx, failed.ID); err != nil {
				t.Fatal(err)
			}
		} else {
			watchWait(t, d.sessions, failed.ID, session.StatusFailed)
		}
		if _, err = restarted.listenSession(ctx, SessionListen{Target: failed.ID, Listener: listener.ID}); err != nil {
			t.Fatal(err)
		}
		if err = restarted.syncSessionWatches(ctx); err != nil {
			t.Fatal(err)
		}
		watchWait(t, d.sessions, listener.ID, session.StatusCompleted)
	}
	// A worker may fail before it can create a turn result.
	const failedID = "fedcba9876543210fedcba98"
	failedDir := filepath.Join(d.root, failedID)
	if err := os.Mkdir(failedDir, 0700); err != nil {
		t.Fatal(err)
	}
	failedMeta := session.Session{ID: failedID, Engine: "claude", Status: session.StatusFailed, Error: "worker failed before starting", Queue: []session.Job{{TurnID: "turn_worker", TurnSpec: session.TurnSpec{Prompt: "work"}}}}
	raw, err := json.Marshal(failedMeta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(failedDir, "metadata.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.listenSession(ctx, SessionListen{Target: failedID, Listener: listener.ID}); err != nil {
		t.Fatal(err)
	}
	if err := restarted.syncSessionWatches(ctx); err != nil {
		t.Fatal(err)
	}
	watchWait(t, d.sessions, listener.ID, session.StatusCompleted)
	transcript, err := d.sessions.Read(ctx, session.ReadParams{ID: listener.ID})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range transcript.Events {
		if event.Type == engine.TypeUser && strings.Contains(event.Text, failedID) && strings.Contains(event.Text, "worker failed before starting") {
			found = true
		}
	}
	if !found {
		t.Fatal("worker failure did not notify the listener")
	}
	watches, _ = restarted.readSessionWatches()
	if len(watches) != 0 {
		t.Fatal("delivered watches remained pending")
	}
	for _, invalid := range []SessionListen{
		{Target: listener.ID, Listener: listener.ID},
		{Target: "missing", Listener: listener.ID},
		{Target: target.ID, Listener: "missing"},
	} {
		if _, err = d.listenSession(ctx, invalid); err == nil {
			t.Fatalf("accepted invalid registration: %+v", invalid)
		}
	}
}

func TestFleetAgentSkillsRetainRemoteCopies(t *testing.T) {
	skills := []store.Skill{{Name: "review", Description: "Review", Body: "body", Path: "/skills/review/SKILL.md"}}
	remote := &fakeFleetRemote{machine: store.MachineInfo{
		CLIs:   []store.CLI{{CLI: "codex", Name: "Codex", Installed: true}},
		Skills: map[string][]store.Skill{"codex": skills},
	}, machines: []store.MachineStatus{{Machine: "cloud"}}}
	f, _ := newTestFleet(t, remote)
	if err := f.refreshInventory(context.Background()); err != nil {
		t.Fatal(err)
	}
	agents, err := f.Agents(context.Background(), "cloud")
	if err != nil || len(agents) != 1 || len(agents[0].Skills) != 1 || agents[0].Skills[0] != skills[0] {
		t.Fatalf("skills: %+v, %v", agents, err)
	}
}
