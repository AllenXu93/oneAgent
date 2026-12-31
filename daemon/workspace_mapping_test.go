//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/gateway"
	"github.com/AllenXu93/oneAgent/internal/fakecli"
	"github.com/AllenXu93/oneAgent/internal/storetest"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/AllenXu93/oneAgent/pkg/streamproto"
	"github.com/AllenXu93/oneAgent/pkg/workspace"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/coordinator"
)

func TestMappedWorkspacesLoadSharedRulesOnBothMachines(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		db, err := coordinator.Open(t.Context(), t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(db.Close)
		docs, err := handoff.OpenDirectory(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		verifyMappedWorkspaceRules(t, db, docs)
	})
	t.Run("postgres", func(t *testing.T) {
		db, _ := storetest.Postgres(t)
		verifyMappedWorkspaceRules(t, db, db)
	})
}

func verifyMappedWorkspaceRules(t *testing.T, db store.Store, docs handoff.Documents) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	args := filepath.Join(t.TempDir(), "requests")
	t.Setenv("FAKE_ARGS", args)
	for _, cli := range []struct{ name, program string }{{"CLAUDE", fakecli.Claude}, {"AGY", fakecli.AgyImagesACP}} {
		bin := filepath.Join(t.TempDir(), strings.ToLower(cli.name))
		if err := os.WriteFile(bin, []byte(cli.program), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("ONEAGENT_BIN_"+cli.name, bin)
	}
	g, err := gateway.New(gateway.Options{Store: db, Handoffs: docs, Tokens: map[string]gateway.Token{
		"operator": {Secret: "fake-control", Control: true},
		"cloud":    {Secret: "fake-cloud", Machine: "cloud", Ingest: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	http := httptest.NewServer(g)
	defer http.Close()
	client, err := gatewayclient.Open(gatewayclient.Options{URL: http.URL, Token: "fake-control"})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := client.Stream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.Send(ctx, streamproto.Request{Op: streamproto.OpList}); err != nil {
		t.Fatal(err)
	}
	if msg, err := conn.Receive(ctx); err != nil || msg.Type != streamproto.TypeSessions {
		t.Fatalf("initial stream: %s %v", msg.Type, err)
	}

	mac, cloud := newMachine(t, nil, "mac"), newMachine(t, nil, "cloud")
	for _, m := range []*machine{mac, cloud} {
		if m == mac {
			m.cfg.Remote.URL, m.cfg.Remote.Token = http.URL, "fake-control"
		} else {
			m.cfg.Upload.URL, m.cfg.Upload.Token = http.URL, "fake-cloud"
		}
		d, release, err := start(Options{StateDir: m.state, Config: m.cfg})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
		m.d = d
	}
	register := func(m *machine, name, remote string) store.WorkspaceRef {
		t.Helper()
		dir := t.TempDir()
		if remote != "" {
			for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", remote}} {
				git := exec.Command("git", args...)
				git.Dir = dir
				if out, err := git.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %s %v", args, out, err)
				}
			}
		}
		reg, err := workspace.Open(m.state)
		if err != nil {
			t.Fatal(err)
		}
		w, err := reg.Create(name, dir)
		if err != nil {
			t.Fatal(err)
		}
		return store.WorkspaceRef{Machine: m.cfg.Machine, Key: w.ID, Name: w.Name, Path: w.Path}
	}
	testID := filepath.Base(filepath.Dir(t.TempDir()))
	local := register(mac, "mac-checkout", "https://example.invalid/"+testID+"/mac")
	localCWD := filepath.Join(local.Path, "src")
	if err := os.Mkdir(localCWD, 0700); err != nil {
		t.Fatal(err)
	}
	commit := exec.Command("git", "-c", "user.name=oneAgent", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", "initial")
	commit.Dir = local.Path
	if out, err := commit.CombinedOutput(); err != nil {
		t.Fatalf("git fixture: %s %v", out, err)
	}
	other := register(cloud, "cloud-checkout", "https://example.invalid/"+testID+"/cloud")
	plain := register(cloud, "cloud-dir-"+testID, "")
	report := func() {
		t.Helper()
		for machine, members := range map[string][]store.WorkspaceRef{"mac": {local}, "cloud": {other, plain}, "mirror": {other}} {
			if err := db.WriteMachine(ctx, machine, store.MachineInfo{Workspaces: members}); err != nil {
				t.Fatal(err)
			}
		}
	}
	report()

	macGroup, otherGroup, plainGroup := store.WorkspaceIDFor(local.Key), store.WorkspaceIDFor(other.Key), store.WorkspaceIDFor(plain.Key)
	const shared = "WORKSPACE_SHARED_MARKER Run the workspace checks."
	if err := os.WriteFile(filepath.Join(local.Path, "AGENTS.md"), []byte(shared), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := client.SaveWorkspaceRules(ctx, macGroup, handoff.WorkspaceRulesVersion{WorkspaceRules: handoff.WorkspaceRules{Shared: shared, CLI: map[string]string{"agy": "AGY_SUPPLEMENT_MARKER"}}}); err != nil {
		t.Fatal(err)
	}
	const prior = "Unmapped cloud workspace rule."
	if _, err := client.SaveWorkspaceRules(ctx, plainGroup, handoff.WorkspaceRulesVersion{WorkspaceRules: handoff.WorkspaceRules{Shared: prior}}); err != nil {
		t.Fatal(err)
	}
	mapTo := func(w store.WorkspaceRef, from, to string) error {
		t.Helper()
		return client.SetWorkspaceMapping(ctx, store.WorkspaceMapping{Machine: w.Machine, Key: w.Key, From: from, To: to})
	}
	if err := mapTo(other, otherGroup, macGroup); err != nil {
		t.Fatal(err)
	}
	if msg, err := conn.Receive(ctx); err != nil || msg.Type != streamproto.TypeWorkspacesChanged {
		t.Fatalf("mapping did not invalidate connected desktops: %s %v", msg.Type, err)
	}
	if err := mapTo(plain, plainGroup, macGroup); err == nil {
		t.Fatal("second cloud mapping to the same group was accepted")
	}
	report()
	groups, err := client.Workspaces(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(groups, func(g store.WorkspaceGroup) bool {
		return g.ID == macGroup && slices.ContainsFunc(g.Members, func(m store.WorkspaceRef) bool { return m.Machine == "cloud" && m.Key == other.Key && m.Mapped })
	}) || !slices.ContainsFunc(groups, func(g store.WorkspaceGroup) bool {
		return g.ID == otherGroup && len(g.Members) == 1 && g.Members[0].Machine == "mirror"
	}) {
		t.Fatalf("report changed mapping or same-key auto grouping on another machine: %+v", groups)
	}
	ref := store.Ref{Machine: "mac", Engine: "claude", NativeID: "source"}
	if err := db.WriteBatch(ctx, store.Session{Ref: ref, Workspace: local.Name, WorkspaceID: local.Key, CWD: local.Path}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := client.PublishReview(ctx, ref, handoff.Request{Machine: "cloud", Engine: "agy", Instruction: "snapshot"}); err == nil || !strings.Contains(err.Error(), "same repository") {
		t.Fatalf("snapshot to a different repository: %v", err)
	}
	if err := mapTo(other, macGroup, ""); err != nil {
		t.Fatal(err)
	}
	if err := mapTo(plain, plainGroup, macGroup); err != nil {
		t.Fatal(err)
	}
	for _, member := range []store.WorkspaceRef{local, plain} {
		got, err := client.RulesForWorkspace(ctx, member.Machine, member.Key, "claude")
		if err != nil || got != shared {
			t.Fatalf("%s rule lookup: %q %v", member.Machine, got, err)
		}
	}
	fleet := newFleet(mac.cfg, "", mac.d.sessions, mac.d.db, nil)
	result, err := fleet.NewSession(ctx, FleetNewSession{Engine: "claude", Dir: localCWD, Text: "fixture-local"})
	if err != nil {
		t.Fatal(err)
	}
	run, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() {
		for run.Err() == nil {
			for _, receiver := range []*machine{mac, cloud} {
				id, raw, err := db.Claim(run, receiver.cfg.Machine)
				if err != nil {
					done <- err
					return
				}
				if id == 0 {
					continue
				}
				out, fail := receiver.d.execute(run, raw)
				if err = db.Finish(run, id, out, fail); err != nil {
					done <- err
					return
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		done <- nil
	}()
	defer func() {
		stop()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}()
	for _, receiver := range []*machine{mac, cloud} {
		if err := db.Heartbeat(ctx, receiver.cfg.Machine); err != nil {
			t.Fatal(err)
		}
	}
	remote, err := gatewayclient.DispatchSession(ctx, client, "cloud", store.Command{Kind: "run", Engine: "agy", CWD: plain.Path, Prompt: "fixture-cloud"})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct {
		m             *machine
		id, want, cwd string
	}{{mac, result.ManagedID, shared, localCWD}, {cloud, remote.ID, shared + "\n\nAGY_SUPPLEMENT_MARKER", plain.Path}} {
		waitFor(t, ctx, item.m.cfg.Machine+" worker completes", func() bool {
			s, err := item.m.d.sessions.Get(ctx, item.id)
			if err != nil || s.Status == session.StatusInProgress {
				return false
			}
			if s.Status != session.StatusCompleted || s.CWD != item.cwd || s.WorkspaceRules == nil || *s.WorkspaceRules != item.want {
				t.Fatalf("%s worker: status=%s cwd=%s rules=%v", item.m.cfg.Machine, s.Status, s.CWD, s.WorkspaceRules)
			}
			return true
		})
	}
	wire, err := os.ReadFile(args)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(wire), "--append-system-prompt "+shared) ||
		!slices.ContainsFunc(strings.Split(string(wire), "\n"), func(line string) bool {
			return strings.Contains(line, `"method":"session/prompt"`) && strings.Contains(line, shared) &&
				strings.Contains(line, "AGY_SUPPLEMENT_MARKER") && strings.Contains(line, "fixture-cloud")
		}) {
		t.Fatalf("shared rules did not reach both CLI transports: %s", wire)
	}
	localSession, err := mac.d.sessions.Get(ctx, result.ManagedID)
	if err != nil {
		t.Fatal(err)
	}
	liveRef := store.Ref{Machine: "mac", Engine: "claude", NativeID: localSession.NativeID}
	if err := db.WriteBatch(ctx, store.Session{Ref: liveRef, Workspace: local.Name, WorkspaceID: local.Key, CWD: localCWD, ManagedID: localSession.ID}, nil); err != nil {
		t.Fatal(err)
	}
	removeOrigin := exec.Command("git", "remote", "remove", "origin")
	removeOrigin.Dir = local.Path
	if out, err := removeOrigin.CombinedOutput(); err != nil {
		t.Fatalf("remove fixture origin: %s %v", out, err)
	}
	record, err := client.PublishReview(ctx, liveRef, handoff.Request{UseWorkspace: true, Machine: "cloud", Engine: "agy", Instruction: "linked across unlike directories"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := client.StartReview(ctx, record.ID)
	if err != nil || child.CWD != plain.Path || record.Subdir != "" {
		t.Fatalf("cross-type linked handoff: target subdir=%q target=%q error=%v", record.Subdir, child.CWD, err)
	}
	waitFor(t, ctx, "linked worker completes", func() bool {
		s, err := cloud.d.sessions.Get(ctx, child.ID)
		return err == nil && s.Status == session.StatusCompleted
	})
	if err := mapTo(plain, macGroup, ""); err != nil {
		t.Fatal(err)
	}
	got, err := client.RulesForWorkspace(ctx, "cloud", plain.Key, "agy")
	if err != nil || got != prior {
		t.Fatalf("original rules lost after removing mapping: %q %v", got, err)
	}
}
