//go:build darwin || linux

package daemon

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/gateway"
	"github.com/AllenXu93/oneAgent/internal/fakecli"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/AllenXu93/oneAgent/pkg/workspace"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/coordinator"
	"github.com/AllenXu93/oneAgent/store/httpsink"
	"github.com/AllenXu93/oneAgent/store/local"
	"github.com/AllenXu93/oneAgent/store/postgres"
)

func TestWorkspaceReviewAcrossCheckouts(t *testing.T) {
	ctx := context.Background()
	t.Run("directory", func(t *testing.T) {
		db, e := coordinator.Open(ctx, t.TempDir())
		if e != nil {
			t.Fatal(e)
		}
		defer db.Close()
		docs, e := handoff.OpenDirectory(t.TempDir())
		if e != nil {
			t.Fatal(e)
		}
		verifyWorkspaceReview(t, db, docs)
	})
	t.Run("postgres", func(t *testing.T) {
		url := os.Getenv("ONEAGENT_HANDOFF_TEST_DATABASE_URL")
		if url == "" {
			t.Skip("requires a dedicated PostgreSQL test database")
		}
		db, e := postgres.Open(ctx, url)
		if e != nil {
			t.Fatal(e)
		}
		defer db.Close()
		verifyWorkspaceReview(t, db, db)
	})
}
func verifyWorkspaceReview(t *testing.T, db store.Store, docs handoff.Documents) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	dest := filepath.Join(dir, "cloud")
	bin := filepath.Join(dir, "agy")
	implementationCLI := filepath.Join(dir, "claude")
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("git %v: %s %v", args, out, e)
		}
	}
	write := func(path string, data []byte) {
		t.Helper()
		if e := os.WriteFile(path, data, 0700); e != nil {
			t.Fatal(e)
		}
	}
	git(dir, "init", "-b", "task/review", source)
	write(filepath.Join(source, "a"), []byte("old"))
	const seedRules = "# Workspace rules\n\nRun the local tests.\n"
	write(filepath.Join(source, "AGENTS.md"), []byte(seedRules))
	git(source, "add", "a", "AGENTS.md")
	git(source, "-c", "user.name=oneAgent", "-c", "user.email=test@example.invalid", "commit", "-qm", "initial")
	git(dir, "clone", source, dest)
	write(bin, []byte(fakecli.Agy))
	write(implementationCLI, []byte(fakecli.Claude))
	t.Setenv("ONEAGENT_BIN_AGY", bin)
	t.Setenv("ONEAGENT_BIN_CLAUDE", implementationCLI)
	argsFile := filepath.Join(dir, "calls")
	t.Setenv("FAKE_ARGS", argsFile)
	mac, cloud := newMachine(t, nil, "mac"), newMachine(t, nil, "cloud")
	for _, entry := range []struct {
		m   *machine
		dir string
	}{{mac, source}, {cloud, dest}} {
		registry, e := workspace.Open(entry.m.state)
		if e != nil {
			t.Fatal(e)
		}
		w, e := registry.CreateWithID("app", entry.dir, "git:example.invalid/team/app")
		if e != nil {
			t.Fatal(e)
		}
		if e = db.WriteMachine(ctx, entry.m.cfg.Machine, store.MachineInfo{Workspaces: []store.WorkspaceRef{{Key: w.ID, Name: w.Name, Path: w.Path}}}); e != nil {
			t.Fatal(e)
		}
		if e = db.Heartbeat(ctx, entry.m.cfg.Machine); e != nil {
			t.Fatal(e)
		}
	}
	s, e := mac.d.sessions.Run(ctx, session.RunParams{Engine: "claude", CWD: source, Turn: session.TurnSpec{Prompt: "原始需求"}})
	if e != nil {
		t.Fatal(e)
	}
	waitTurn := func(id string) session.Session {
		t.Helper()
		for {
			if ctx.Err() != nil {
				t.Fatal(ctx.Err())
			}
			row, err := mac.d.sessions.Get(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if row.Status != session.StatusInProgress {
				return row
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	s = waitTurn(s.ID)
	if s.ReviewBase == "" || s.NativeID == "" {
		t.Fatalf("missing baseline or native id: %+v", s)
	}
	const mrURL = "https://git.example.invalid/team/app/-/merge_requests/59"
	const reviewMessage = mrURL + "/diffs 请保留原话，让另一个 CLI 审查。"
	if _, e = mac.d.sessions.Send(ctx, session.SendParams{ID: s.ID, Turn: session.TurnSpec{Prompt: reviewMessage}}); e != nil {
		t.Fatal(e)
	}
	s = waitTurn(s.ID)
	ref := store.Ref{Machine: "mac", Engine: s.Engine, NativeID: s.NativeID}
	if e = db.WriteBatch(ctx, store.Session{Ref: ref, CWD: source, Workspace: "app", WorkspaceID: "git:example.invalid/team/app", ManagedID: s.ID}, nil); e != nil {
		t.Fatal(e)
	}
	// The patch must survive the old 128 KiB command-output truncation.
	content := make([]byte, 180000)
	for i := range content {
		content[i] = byte('a' + i%25)
	}
	write(filepath.Join(source, "a"), content)
	write(filepath.Join(source, "new"), []byte("added"))
	write(filepath.Join(source, "other"), []byte("unrelated"))
	g, e := gateway.New(gateway.Options{Store: db, Handoffs: docs, Tokens: map[string]gateway.Token{"delegate": {Secret: "delegate", HandoffOnly: true}, "test": {Secret: "test", Control: true}, "mac": {Secret: "mac", Ingest: true, Machine: "mac"}, "cloud": {Secret: "cloud", Ingest: true, Machine: "cloud"}}})
	if e != nil {
		t.Fatal(e)
	}
	srv := httptest.NewServer(g)
	defer srv.Close()
	client, e := gatewayclient.Open(gatewayclient.Options{URL: srv.URL, Token: "test"})
	if e != nil {
		t.Fatal(e)
	}
	sinks := map[string]*httpsink.Sink{}
	for _, name := range []string{"mac", "cloud"} {
		sinks[name], e = httpsink.Open(httpsink.Options{URL: srv.URL, Token: name, Machine: name})
		if e != nil {
			t.Fatal(e)
		}
	}
	workerCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		for workerCtx.Err() == nil {
			for _, m := range []*machine{mac, cloud} {
				id, raw, err := sinks[m.cfg.Machine].Claim(workerCtx, m.cfg.Machine)
				if err != nil {
					done <- err
					return
				}
				if id != 0 {
					out, fail := m.d.execute(workerCtx, raw)
					if err = sinks[m.cfg.Machine].Finish(workerCtx, id, out, fail); err != nil {
						done <- err
						return
					}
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
	delegate, e := gatewayclient.Open(gatewayclient.Options{URL: srv.URL, Token: "delegate"})
	if e != nil {
		t.Fatal(e)
	}
	scope, e := delegate.ReviewScope(ctx, ref)
	if e != nil {
		t.Fatal(e)
	}
	if !scope.KnownBaseline || !reflect.DeepEqual(scope.Paths, []string{"a", "new", "other"}) || scope.Requirement != "原始需求" {
		t.Fatalf("scope: %+v", scope)
	}
	if scope.SourceRevision == nil || *scope.SourceRevision != (handoff.Revision{Branch: "task/review", Head: s.ReviewBase}) {
		t.Fatalf("source revision: %+v", scope.SourceRevision)
	}
	req := handoff.Request{Machine: "cloud", Engine: "agy", Instruction: "请审查", Base: scope.Base, Paths: []string{"a", "new"}, SourceRevision: scope.SourceRevision}
	if _, err := delegate.PublishReview(ctx, ref, req); err == nil {
		t.Fatal("delegated free text was accepted")
	}
	if _, err := delegate.Machines(ctx); err == nil {
		t.Fatal("delegation token could read the fleet")
	}
	if len(scope.UserMessages) != 2 || scope.UserMessages[0].ID != handoff.Digest([]byte("原始需求")) || scope.UserMessages[1].ID != handoff.Digest([]byte(reviewMessage)) {
		t.Fatalf("source messages: %+v", scope.UserMessages)
	}
	git(source, "branch", "-m", "task/renamed")
	if _, err := client.PublishReview(ctx, ref, req); err == nil || !strings.Contains(err.Error(), "source branch or commit changed") {
		t.Fatalf("stale branch must require a rescan: %v", err)
	}
	scope, e = client.ReviewScope(ctx, ref)
	if e != nil || scope.SourceRevision == nil || scope.SourceRevision.Branch != "task/renamed" || scope.Base != req.Base {
		t.Fatalf("rescanned scope: %+v %v", scope, e)
	}
	req.SourceRevision = scope.SourceRevision
	publisher := client
	if _, postgresMode := db.(*postgres.Store); postgresMode {
		publisher = delegate
		req.MessageRef = scope.UserMessages[1].ID
		req.Instruction = ""
	}
	empty, e := client.ReviewFeed(ctx, scope.Group, "")
	if e != nil {
		t.Fatal(e)
	}
	feed := make(chan handoff.Feed, 1)
	go func() { p, _ := client.ReviewFeed(ctx, scope.Group, empty.Revision); feed <- p }()
	rec, e := publisher.PublishReview(ctx, ref, req)
	if e != nil {
		t.Fatal(e)
	}
	if p := <-feed; len(p.Tasks) != 1 || p.Tasks[0].ID != rec.ID || p.Tasks[0].SourceRevision == nil || *p.Tasks[0].SourceRevision != *scope.SourceRevision {
		t.Fatalf("missed published task %+v", p)
	}
	again, e := publisher.PublishReview(ctx, ref, req)
	if e != nil || again.ID != rec.ID {
		t.Fatalf("publish retry: %v", e)
	}
	// The source checkout is no longer reachable by the target.
	if e = os.Rename(source, source+"-offline"); e != nil {
		t.Fatal(e)
	}
	child, e := publisher.StartReview(ctx, rec.ID)
	if e != nil {
		t.Fatal(e)
	}
	got, e := os.ReadFile(filepath.Join(child.CWD, "a"))
	if e != nil || !bytes.Equal(got, content) {
		t.Fatal("wrong snapshot", e)
	}
	if _, e = os.Stat(filepath.Join(child.CWD, "new")); e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(filepath.Join(child.CWD, "other")); !os.IsNotExist(e) {
		t.Fatal("unselected path was copied")
	}
	unchanged, _ := os.ReadFile(filepath.Join(dest, "a"))
	if string(unchanged) != "old" {
		t.Fatal("target checkout changed")
	}
	same, e := client.StartReview(ctx, rec.ID)
	if e != nil || same.ID != child.ID {
		t.Fatal("duplicate or missing child", e)
	}
	childSession, e := cloud.d.sessions.Get(ctx, child.ID)
	if e != nil {
		t.Fatal(e)
	}
	for childSession.Status == session.StatusInProgress {
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(20 * time.Millisecond)
		childSession, e = cloud.d.sessions.Get(ctx, child.ID)
		if e != nil {
			t.Fatal(e)
		}
	}
	if childSession.Workspace != "app" || childSession.Engine != "agy" || childSession.Engine == s.Engine {
		t.Fatalf("unexpected review session workspace or CLI: %s %s", childSession.Workspace, childSession.Engine)
	}
	calls, _ := os.ReadFile(argsFile)
	wantPrompt := "请审查\n\n需求原文（引用）\n原始需求"
	if req.MessageRef != "" {
		wantPrompt = reviewMessage + "\n\n需求原文（引用）\n原始需求"
	}
	if rec.Prompt() != wantPrompt || !strings.Contains(string(calls), wantPrompt) || strings.Contains(string(calls), "echo 原始需求") {
		t.Fatal("incorrect handoff prompt:", string(calls))
	}
	if e = db.WriteBatch(ctx, store.Session{Ref: store.Ref{Machine: "cloud", Engine: "agy", NativeID: childSession.NativeID}, ManagedID: child.ID, Status: childSession.Status}, nil); e != nil {
		t.Fatal(e)
	}
	p, e := client.ReviewFeed(ctx, scope.Group, "")
	if e != nil || len(p.Tasks) != 1 || p.Tasks[0].Child.Status != session.StatusCompleted {
		t.Fatalf("completion %+v %v", p, e)
	}
	if e = os.Rename(source+"-offline", source); e != nil {
		t.Fatal(e)
	}
	workspaceScope, e := client.WorkspaceScope(ctx, ref)
	if e != nil || workspaceScope.SourceRevision == nil || len(workspaceScope.Paths) != 0 || workspaceScope.Requirement != "" || len(workspaceScope.UserMessages) != 0 {
		t.Fatalf("workspace scope: %+v %v", workspaceScope, e)
	}
	const original = "  看一下最近的工作区。\n请继续任务。  "
	rules, e := client.OpenWorkspaceRules(ctx, scope.Group, "mac")
	if e != nil || rules.Revision == "" || rules.Shared != seedRules {
		t.Fatalf("workspace rules import: %+v %v", rules, e)
	}
	stale := rules
	rules.Shared += "\nKeep Git history.\n"
	rules.CLI = map[string]string{"agy": "Report the test outcome."}
	expectedRules := rules.ForCLI("agy")
	saved, e := client.SaveWorkspaceRules(ctx, scope.Group, rules)
	if e != nil || saved.Revision == stale.Revision {
		t.Fatalf("workspace rules save: %+v %v", saved, e)
	}
	if _, e = client.SaveWorkspaceRules(ctx, scope.Group, stale); e == nil {
		t.Fatal("stale workspace rules overwrote a newer edit")
	}
	remoteSettings, e := client.OpenWorkspaceRules(ctx, scope.Group, "cloud")
	if e != nil || !reflect.DeepEqual(remoteSettings, saved) {
		t.Fatalf("workspace rules reimported from target checkout: %+v %v", remoteSettings, e)
	}
	bound, e := gatewayclient.Open(gatewayclient.Options{URL: srv.URL, Token: "cloud"})
	if e != nil {
		t.Fatal(e)
	}
	if got, err := bound.RulesForWorkspace(ctx, "cloud", "git:example.invalid/team/app", "agy"); err != nil || got != expectedRules {
		t.Fatalf("workspace rules for target machine: %q %v", got, err)
	}
	if _, err := bound.RulesForWorkspace(ctx, "mac", "git:example.invalid/team/app", "agy"); err == nil {
		t.Fatal("bound upload token read workspace rules as another machine")
	}
	if got, err := client.RulesForWorkspace(ctx, "cloud", "git:example.invalid/team/app", "codex"); err != nil || got != rules.Shared {
		t.Fatalf("CLI supplement leaked to another CLI: %q %v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(source, "AGENTS.md")); err != nil || string(got) != seedRules {
		t.Fatal("workspace rule save modified checkout's AGENTS.md", err)
	}
	if _, e = delegate.PublishReview(ctx, ref, handoff.Request{UseWorkspace: true, Machine: "mac", Engine: "agy", Instruction: original}); e == nil {
		t.Fatal("workspace handoff accepted free text from a delegation token")
	}
	for _, receiver := range []*machine{mac, cloud} {
		machineName := receiver.cfg.Machine
		req := handoff.Request{UseWorkspace: true, Machine: machineName, Engine: "agy", SourceRevision: workspaceScope.SourceRevision}
		if machineName == "mac" {
			// An older/default handoff omits both choices.
			req.Model, req.Effort = "gemini-3.1-pro", "high"
		}
		caller, want := client, original
		if machineName == "mac" {
			req.Instruction = original
		} else {
			caller, want = delegate, reviewMessage
			req.MessageRef = scope.UserMessages[1].ID
		}
		record, err := caller.PublishReview(ctx, ref, req)
		if err != nil || record.Prompt() != want || record.Requirement != "" || record.Base != "" || record.Tree != "" || len(record.Paths) != 0 {
			t.Fatalf("workspace handoff record: %+v %v", record, err)
		}
		if _, err := docs.GetHandoff(ctx, "patch", record.ID); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("workspace handoff stored a patch: %v", err)
		}
		repeated, err := caller.PublishReview(ctx, ref, req)
		if err != nil || repeated.ID == record.ID {
			t.Fatalf("a separate send of the same text must get a new handoff: %v", err)
		}
		child, err := caller.StartReview(ctx, record.ID)
		wantDir := source
		if machineName == "cloud" {
			wantDir = dest
		}
		if resolved, resolveErr := filepath.EvalSymlinks(wantDir); resolveErr == nil {
			wantDir = resolved
		}
		childDir, pathErr := filepath.EvalSymlinks(child.CWD)
		if err != nil || pathErr != nil || childDir != wantDir {
			t.Fatalf("workspace handoff child: %+v %v, want %s", child, err, wantDir)
		}
		started, err := receiver.d.sessions.Get(ctx, child.ID)
		if err != nil || started.WorkspaceRules == nil || *started.WorkspaceRules != expectedRules {
			t.Fatalf("workspace rules did not reach target worker: %+v %v", started.WorkspaceRules, err)
		}
		if record.Model != req.Model || record.Effort != req.Effort ||
			started.Model != req.Model || started.Effort != req.Effort {
			t.Fatalf("CLI choices did not reach the target: record=%q/%q session=%q/%q; want %q/%q",
				record.Model, record.Effort, started.Model, started.Effort, req.Model, req.Effort)
		}
		if machineName == "cloud" {
			if _, err := os.Stat(filepath.Join(child.CWD, "other")); !os.IsNotExist(err) {
				t.Fatalf("workspace handoff copied an uncommitted file: %v", err)
			}
		}
		for {
			transcript, err := receiver.d.sessions.Read(ctx, session.ReadParams{ID: child.ID, View: session.ViewChat})
			if err != nil {
				t.Fatal(err)
			}
			if len(transcript.Events) != 0 && transcript.Events[0].Type == "user" {
				if transcript.Events[0].Text != want {
					t.Fatalf("forwarded message = %q, want %q", transcript.Events[0].Text, want)
				}
				break
			}
			if ctx.Err() != nil {
				t.Fatal(ctx.Err())
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	const followUp = "请看 https://docs.example.invalid/notes"
	record, err := client.PublishReview(ctx, ref, handoff.Request{
		UseWorkspace: true, Machine: "cloud", Engine: "claude", Instruction: followUp,
	})
	if err != nil {
		t.Fatal(err)
	}
	if record.Prompt() != followUp {
		t.Fatalf("linked prompt = %q, want untouched follow-up", record.Prompt())
	}
	// Only inspect the linked child's launch.
	before, err := os.Stat(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.StartReview(ctx, record.ID); err != nil {
		t.Fatal(err)
	}
	for {
		args, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatal(err)
		}
		if int64(len(args)) > before.Size() {
			newArgs := string(args[before.Size():])
			// The linked child's argv can start at the snapshot offset or follow
			// another invocation. Wait for its trailing newline before checking it.
			argv := newArgs[strings.LastIndex(newArgs, "\n-p ")+1:]
			if strings.HasPrefix(argv, "-p ") && strings.HasSuffix(argv, "\n") {
				if strings.Contains(argv, "--input-format stream-json") {
					if !strings.Contains(argv, "--append-system-prompt") ||
						!strings.Contains(argv, "先读取来源会话") ||
						!strings.Contains(argv, "文档链接、PR/MR 链接和结论") ||
						!strings.Contains(argv, remoteKey(ref.Machine, ref.Engine, ref.NativeID)) ||
						!strings.Contains(argv, "http://localhost/fleet/read") ||
						strings.Contains(argv, mrURL) {
						t.Fatalf("Claude's initial runtime context must tell it how to read the source session:\n%s", argv)
					}
					break
				}
			}
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(20 * time.Millisecond)
	}

	t.Run("unregistered source directory", func(t *testing.T) {
		cwd := t.TempDir()
		ref := store.Ref{Machine: "mac", Engine: "codex", NativeID: "outside-workspace"}
		key := local.Key{Engine: ref.Engine, NativeID: ref.NativeID}
		if err := mac.d.db.Commit(ctx, key, local.Step{Meta: engine.SessionMeta{CWD: cwd}, Complete: true}); err != nil {
			t.Fatal(err)
		}
		if err := db.WriteBatch(ctx, store.Session{Ref: ref, CWD: cwd}, nil); err != nil {
			t.Fatal(err)
		}
		f := newFleet(mac.cfg, "", mac.d.sessions, mac.d.db, nil)
		sessionKey := ref.Engine + ":" + ref.NativeID
		const sidebarWorkspace = "git:example.invalid/team/app"
		if err := f.SetSessionWorkspaceOverride(ctx, sessionKey, sidebarWorkspace); err != nil {
			t.Fatal(err)
		}
		if _, err := f.List(ctx); err != nil {
			t.Fatal(err)
		}
		_, row, ok := f.lookup(sessionKey)
		if !ok || row.WorkspaceID != sidebarWorkspace || row.CWD != cwd {
			t.Fatalf("sidebar move: %+v", row)
		}
		f.remote, f.remoteOn = client, true
		result, err := f.Review(ctx, ReviewAction{Action: "scan", Key: sessionKey, Request: handoff.Request{UseWorkspace: true}})
		scope := result.Scope
		if err != nil || scope == nil || scope.Group != "" || len(scope.Targets) != 1 || scope.Targets[0].Machine != ref.Machine || scope.Targets[0].Path != cwd || scope.Targets[0].Key != "" {
			t.Fatalf("directory scope: %+v %v", scope, err)
		}
		if _, err := delegate.WorkspaceScope(ctx, ref); err == nil {
			t.Fatal("directory scan expanded delegated access")
		}
		if _, err := client.ReviewScope(ctx, ref); err == nil {
			t.Fatal("snapshot scan accepted an unregistered directory")
		}
		req := handoff.Request{UseWorkspace: true, Machine: "cloud", Engine: "agy", Instruction: "核对当前目录"}
		if _, err := client.PublishReview(ctx, ref, req); err == nil {
			t.Fatal("cross-machine handoff accepted an unregistered directory")
		}
		req.Machine = ref.Machine
		rec, err := client.PublishReview(ctx, ref, req)
		if err != nil || rec.TargetWorkspace != "" || rec.SourceDir != cwd {
			t.Fatalf("directory record: %+v %v", rec, err)
		}
		child, err := client.StartReview(ctx, rec.ID)
		if err != nil || child.CWD != cwd {
			t.Fatalf("child in source directory: %+v %v, want %s", child, err, cwd)
		}
		started := waitTurn(child.ID)
		if started.CWD != cwd || started.WorkspaceRules != nil && *started.WorkspaceRules != "" {
			t.Fatalf("unexpected child directory or rules: %q %v", started.CWD, started.WorkspaceRules)
		}

		t.Run("older gateway", func(t *testing.T) {
			legacy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/handoff") {
					w.WriteHeader(http.StatusBadRequest)
					w.Write([]byte(`{"error":"handoff requires a session in a registered workspace"}`))
					return
				}
				g.ServeHTTP(w, r)
			}))
			defer legacy.Close()
			backend, err := gatewayclient.Open(gatewayclient.Options{URL: legacy.URL, Token: "test"})
			if err != nil {
				t.Fatal(err)
			}
			f.remote = backend
			mac.d.fleet = f
			f.links = mac.d.openLocalLinks()
			f.onReviewChange = mac.d.invalidateTaskContext
			scan, err := f.Review(ctx, ReviewAction{Action: "scan", Key: sessionKey, Request: req})
			if err != nil || scan.Scope == nil || len(scan.Scope.Targets) != 1 || scan.Scope.Targets[0].Path != cwd {
				t.Fatalf("local scan: %+v %v", scan, err)
			}
			publish := ReviewAction{Action: "publish", Key: sessionKey, Request: req}
			publish.Request.Machine = "cloud"
			if _, err := f.Review(ctx, publish); err == nil {
				t.Fatal("unmapped remote target accepted")
			}
			publish.Request.Machine = ref.Machine
			result, err := f.Review(ctx, publish)
			if err != nil || result.Record == nil {
				t.Fatalf("local publish: %+v %v", result, err)
			}
			id := result.Record.ID
			before, err := f.Review(ctx, ReviewAction{Action: "watch"})
			if err != nil || before.Feed == nil {
				t.Fatal("missing initial task feed", err)
			}
			for range 2 {
				if _, err := f.Review(ctx, ReviewAction{Action: "start", ID: id}); err != nil {
					t.Fatal(err)
				}
			}
			children, err := mac.d.sessions.List(ctx, session.ListOptions{Labels: map[string]string{"oneagent.handoff": id}})
			if err != nil || len(children) != 1 || children[0].CWD != cwd {
				t.Fatalf("local start: %d children, %v", len(children), err)
			}
			waitTurn(children[0].ID)
			page, err := f.Review(ctx, ReviewAction{Action: "watch", After: before.Feed.Revision})
			if err != nil || page.Feed == nil || len(page.Feed.Tasks) < 2 {
				t.Fatalf("combined tasks: %v", err)
			}
			task := page.Feed.Tasks[len(page.Feed.Tasks)-1]
			if task.ID != id || task.Source != ref || task.Child == nil || task.Child.ID != children[0].ID {
				t.Fatalf("missing local link: %+v", task)
			}
			f.links = mac.d.openLocalLinks()
			tasks := f.links.tasks(ctx)
			if len(tasks) != 1 || tasks[0].ID != id {
				t.Fatal("local link missing after reopening")
			}
		})

		stale, err := client.PublishReview(ctx, ref, req)
		if err != nil {
			t.Fatal(err)
		}
		if err := mac.d.db.Commit(ctx, key, local.Step{Meta: engine.SessionMeta{CWD: source}, Complete: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := client.StartReview(ctx, stale.ID); err == nil || !strings.Contains(err.Error(), "source session directory changed") {
			t.Fatalf("start did not reject a changed directory: %v", err)
		}
	})
}
