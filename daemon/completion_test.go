//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/gateway"
	"github.com/AllenXu93/oneAgent/internal/fakecli"
	"github.com/AllenXu93/oneAgent/internal/storetest"
	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/httpsink"
	"github.com/AllenXu93/oneAgent/store/local"
	"github.com/AllenXu93/oneAgent/store/postgres"
)

type completionRemote struct {
	fakeFleetRemote
	page  store.TurnCompletionPage
	err   error
	after int64
}

func (r *completionRemote) TurnCompletions(_ context.Context, after int64, _ int) (TurnCompletionPage, error) {
	r.after = after
	return r.page, r.err
}

type captureCompletion struct {
	rows []TurnCompletion
	err  error
}

func (s *captureCompletion) WriteCompletion(_ context.Context, e TurnCompletion) error {
	s.rows = append(s.rows, e)
	return s.err
}

func TestCompletionDaemonSocketAndRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	r := &completionRemote{page: TurnCompletionPage{Next: 6}}
	f, db := newTestFleet(t, r)
	d := daemon{sessions: f.manager, log: io.Discard}
	ready := make(chan struct{})
	close(ready)
	stop, err := d.serveConversations(ctx, f.conversations, f, ready, cancel)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	opts := Options{StateDir: f.manager.Root(), Config: f.cfg}
	client, err := ConnectConversations(ctx, opts, "")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err = f.syncRemoteCompletions(ctx); err != nil || r.after != 0 {
		t.Fatalf("gateway baseline %d %v", r.after, err)
	}
	base, err := client.TurnCompletions(ctx, 0, 2)
	if err != nil || base.Next != 1 || len(base.Items) != 0 {
		t.Fatalf("baseline %+v %v", base, err)
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	if err = os.WriteFile(bin, []byte(fakecli.Claude), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_ARGS", filepath.Join(dir, "args"))
	started, err := f.manager.Run(ctx, session.RunParams{Engine: "claude", CWD: dir, Bin: bin, Turn: session.TurnSpec{Prompt: "test message"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.manager.WaitTurn(ctx, started.ID, started.TurnID); err != nil {
		t.Fatal(err)
	}
	first, err := client.TurnCompletions(ctx, base.Next, 1)
	if err != nil || len(first.Items) != 1 || first.Items[0].Session != started.ID || first.Items[0].TurnID != started.TurnID {
		t.Fatalf("local %+v %v", first, err)
	}
	if tr, err := client.ReadSession(ctx, first.Items[0].Session); err != nil || tr.Session != started.ID {
		t.Fatalf("open local %s %v", tr.Session, err)
	}

	sink := &captureCompletion{err: errors.New("lost ACK")}
	if err = db.UploadCompletions(ctx, sink); err == nil {
		t.Fatal("lost ACK discarded")
	}
	sink.err = nil
	for range 2 {
		if err = db.UploadCompletions(ctx, sink); err != nil {
			t.Fatal(err)
		}
	}
	if len(sink.rows) != 2 || sink.rows[0] != sink.rows[1] || sink.rows[0].Session != "mac:claude:native-1" {
		t.Fatalf("uploads %+v", sink.rows)
	}

	// Native collection arrived after the worker result and notification upload.
	// Both matching events retain the real worker turn on the gateway.
	key := local.Key{Engine: "claude", NativeID: "native-1"}
	worker, _, err := f.manager.WorkerEvents(started.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var batch []store.Event
	for i, e := range worker {
		if e.Type != engine.TypeUser && e.Type != engine.TypeAssistant {
			continue
		}
		e.Turn, e.TurnID = 0, ""
		batch = append(batch, store.Event{Offset: int64(i), Event: e})
	}
	if err = db.Commit(ctx, key, local.Step{Meta: engine.SessionMeta{CWD: dir}, Complete: true, Events: batch}); err != nil {
		t.Fatal(err)
	}
	if _, _, err = f.conversations.snapshot(ctx, started.ID, true); err != nil {
		t.Fatal(err)
	}
	dirty, err := db.Dirty(ctx)
	if err != nil || len(dirty) != 1 {
		t.Fatalf("dirty %+v %v", dirty, err)
	}
	_, tip, err := db.EventsAfter(ctx, key, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Uploaded(ctx, dirty[0], tip, true); err != nil {
		t.Fatal(err)
	}
	links := &captureLinks{}
	for range 2 {
		if err = db.UploadCompletionLinks(ctx, links); err != nil {
			t.Fatal(err)
		}
	}
	if len(links.pages) != 1 || len(links.pages[0].Items) != 2 || links.pages[0].Items[1].TurnID != started.TurnID {
		t.Fatalf("links %+v", links.pages)
	}

	r.err = errors.New("offline")
	if err = f.syncRemoteCompletions(ctx); err == nil {
		t.Fatal("expected offline")
	}
	r.err = nil
	e := TurnCompletion{ID: 7, Session: "remote:codex:thread", Machine: "remote", TurnID: "turn", Status: "failed", FinishedAt: time.Now()}
	own := first.Items[0]
	own.ID, own.Session = 8, sink.rows[0].Session
	r.page = TurnCompletionPage{Items: []TurnCompletion{e, own}, Next: 8}
	if err = f.syncRemoteCompletions(ctx); err != nil || r.after != 6 {
		t.Fatalf("catchup %d %v", r.after, err)
	}
	p, err := client.TurnCompletions(ctx, first.Next, 10)
	if err != nil || len(p.Items) != 1 || p.Items[0].Session != "r:remote:codex:thread" {
		t.Fatalf("remote page %+v %v", p, err)
	}
	if _, err = client.ReadSession(ctx, p.Items[0].Session); err != nil || r.reads[0].Ref.String() != e.Session {
		t.Fatalf("remote read %v %v", r.reads, err)
	}
	// A new store connection and an empty route cache model daemon restart.
	reopened, err := local.Open(opts.StateDir, "mac")
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	fresh := newFleet(f.cfg, "", f.manager, reopened, f.conversations)
	fresh.remote, fresh.remoteOn, fresh.remoteURL = r, true, f.remoteURL
	e.ID = 9
	r.page = TurnCompletionPage{Items: []TurnCompletion{e}, Next: 9}
	if err = fresh.syncRemoteCompletions(ctx); err != nil || r.after != 8 {
		t.Fatalf("restart cursor %d %v", r.after, err)
	}
	end, err := fresh.turnCompletions(ctx, completionRequest{After: p.Next})
	if err != nil || len(end.Items) != 0 || end.Next != p.Next {
		t.Fatalf("duplicate %+v %v", end, err)
	}
	if _, err = fresh.Read(ctx, p.Items[0].Session); err != nil {
		t.Fatal(err)
	}
	fresh.remoteToken = "new account"
	if route, ok := fresh.readRoute(ctx, p.Items[0].Session); ok {
		t.Fatalf("stale route %+v", route)
	}
}

type captureLinks struct{ pages []store.CompletionLinks }

func (s *captureLinks) LinkCompletionEvents(_ context.Context, p store.CompletionLinks) error {
	s.pages = append(s.pages, p)
	return nil
}

func TestCompletionLinksLateHistoryWhileQueuedTurnRuns(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	db, _ := storetest.Postgres(t)
	source := newMachine(t, nil, "mac")
	d := source.d
	conversations := newConversations(d.sessions, d.db)
	producer := newFleet(d.cfg, "", d.sessions, d.db, conversations)
	gw, err := gateway.New(gateway.Options{Store: db, Tokens: map[string]gateway.Token{
		"reader": {Secret: "test-reader"}, "source": {Secret: "test-source", Ingest: true, Machine: "mac"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(gw)
	defer srv.Close()
	client, err := gatewayclient.Open(gatewayclient.Options{URL: srv.URL, Token: "test-reader"})
	if err != nil {
		t.Fatal(err)
	}
	sink, err := httpsink.Open(httpsink.Options{URL: srv.URL, Token: "test-source", Machine: "mac"})
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	baseline, err := client.TurnCompletions(ctx, 0, 10)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	path := source.writeClaude("native-1", "")
	release := filepath.Join(dir, "release")
	bin := filepath.Join(dir, "claude")
	t.Setenv("FAKE_ARGS", filepath.Join(dir, "args"))
	t.Setenv("FAKE_RELEASE", release)
	script := strings.Replace(fakecli.Claude, "  sleep 1\n", "  until [ -e \"$FAKE_RELEASE\" ]; do sleep 0.02; done\n", 1)
	if err = os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	run, err := d.sessions.Run(ctx, session.RunParams{Engine: "claude", CWD: dir, Bin: bin, Turn: session.TurnSpec{Prompt: "slow"}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = d.sessions.Stop(context.Background(), run.ID) }()
	active := func(turnID string) bool {
		s, err := d.sessions.Get(ctx, run.ID)
		return err == nil && s.Active != nil && s.Active.ID == turnID && s.Active.Proc.PID != 0
	}
	waitFor(t, ctx, "first turn start", func() bool { return active(run.TurnID) })
	queued, err := d.sessions.Send(ctx, session.SendParams{
		ID: run.ID, QueueOnly: true, Turn: session.TurnSpec{Prompt: "hang"},
	})
	if err != nil || queued.Mode != "queued" {
		t.Fatalf("queue next turn: %+v %v", queued, err)
	}
	if err = os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ctx, "queued turn start", func() bool { return active(queued.TurnID) })

	if err = producer.collectCompletions(ctx); err != nil {
		t.Fatal(err)
	}
	if err = d.push(ctx, sink); err != nil {
		t.Fatal(err)
	}
	page, err := client.TurnCompletions(ctx, baseline.Next, 10)
	if err != nil || len(page.Items) != 1 || page.Items[0].TurnID != run.TurnID || page.Items[0].Status != store.StatusCompleted {
		t.Fatalf("completion ACK before native collection: %+v %v", page, err)
	}
	ref, err := store.ParseRef(page.Items[0].Session)
	if err != nil || ref.NativeID != "native-1" {
		t.Fatalf("notification route %s: %v", ref, err)
	}

	// The native CLI history becomes visible only after the completion ACK,
	// and the next turn remains running throughout collection and publishing.
	worker, _, err := d.sessions.WorkerEvents(run.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var lines strings.Builder
	encoder := json.NewEncoder(&lines)
	for _, event := range worker {
		if event.TurnID != run.TurnID {
			continue
		}
		var content any = event.Text
		switch event.Type {
		case engine.TypeUser:
		case engine.TypeAssistant:
			content = []map[string]string{{"type": "text", "text": event.Text}}
		default:
			continue
		}
		if err = encoder.Encode(map[string]any{
			"type": event.Type, "timestamp": event.Time, "cwd": dir,
			"message": map[string]any{"content": content},
		}); err != nil {
			t.Fatal(err)
		}
	}
	appendTo(t, path, lines.String())
	if err = d.collect(ctx); err != nil {
		t.Fatal(err)
	}
	if err = conversations.reclaimSettled(ctx); err != nil {
		t.Fatal(err)
	}
	if err = d.push(ctx, sink); err != nil {
		t.Fatal(err)
	}
	if !active(queued.TurnID) {
		t.Fatal("queued turn stopped before checking the notification")
	}
	transcript, err := client.Read(ctx, fleet.ReadParams{Ref: ref, Raw: true, SkipCanonical: true})
	if err != nil || len(transcript.Events) != 3 {
		t.Fatalf("open notification: %+v %v", transcript, err)
	}
	for _, event := range transcript.Events {
		if event.TurnID != run.TurnID {
			t.Fatalf("late native event kept the wrong turn ID: %+v", event)
		}
	}
}

func TestCompletionFailedBeforeNativeID(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db, dsn := storetest.Postgres(t)
	source, _ := newTestFleet(t, nil)
	gw, err := gateway.New(gateway.Options{Store: db, AllowMachines: []string{"mac"}, Tokens: map[string]gateway.Token{
		"reader": {Secret: "test-reader"}, "source": {Secret: "test-source", Ingest: true, Machine: "mac"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	var uploads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/ingest/completions" && uploads.Add(1) == 1 {
			// Commit the first real upload, then lose its acknowledgement.
			result := httptest.NewRecorder()
			gw.ServeHTTP(result, r)
			if result.Code != http.StatusOK {
				t.Errorf("ingest rejected: %d %s", result.Code, result.Body)
			}
			http.Error(w, "lost acknowledgement", http.StatusServiceUnavailable)
			return
		}
		gw.ServeHTTP(w, r)
	}))
	defer srv.Close()
	client, err := gatewayclient.Open(gatewayclient.Options{URL: srv.URL, Token: "test-reader"})
	if err != nil {
		t.Fatal(err)
	}
	sink, err := httpsink.Open(httpsink.Options{URL: srv.URL, Token: "test-source", Machine: "mac"})
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	viewer, _ := newTestFleet(t, client)
	viewer.cfg.Machine = "viewer"
	if err = viewer.syncRemoteCompletions(ctx); err != nil {
		t.Fatal(err)
	}
	baseline, err := client.TurnCompletions(ctx, 0, 10)
	if err != nil || baseline.Next != 1 || len(baseline.Items) != 0 {
		t.Fatalf("baseline %+v %v", baseline, err)
	}

	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	if err = os.WriteFile(bin, []byte("#!/bin/sh\nexit 42\n"), 0700); err != nil {
		t.Fatal(err)
	}
	run, err := source.manager.Run(ctx, session.RunParams{
		Engine: "claude", CWD: dir, Bin: bin, Turn: session.TurnSpec{Prompt: "run fixture"},
	})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := source.manager.WaitTurn(ctx, run.ID, run.TurnID)
	if err != nil || saved.Status != session.StatusFailed || saved.NativeID != "" {
		t.Fatalf("worker result %+v %v", saved, err)
	}
	var receiptPath string
	var stale []byte
	waitFor(t, ctx, "worker receipt", func() bool {
		files, err := filepath.Glob(filepath.Join(source.manager.Root(), "turn-completions", "*.ready"))
		if err != nil || len(files) != 1 {
			return false
		}
		receiptPath = files[0]
		stale, err = os.ReadFile(receiptPath)
		return err == nil
	})
	if err = source.collectCompletions(ctx); err != nil {
		t.Fatal(err)
	}
	producer := daemon{cfg: source.cfg, sessions: source.manager, db: source.db}
	if err = producer.push(ctx, sink); err == nil {
		t.Fatal("producer did not observe the lost acknowledgement")
	}

	// Reopen the source ledger before retrying the actual HTTP upload, then
	// replay the source receipt as if an older copy survived a restart.
	reopened, err := local.Open(source.manager.Root(), "mac")
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	producer.db = reopened
	if err = producer.push(ctx, sink); err != nil {
		t.Fatal(err)
	}
	source.db = reopened
	if err = os.WriteFile(receiptPath, stale, 0600); err != nil {
		t.Fatal(err)
	}
	if err = source.collectCompletions(ctx); err != nil {
		t.Fatal(err)
	}
	if err = producer.push(ctx, sink); err != nil || uploads.Load() != 2 {
		t.Fatalf("stale receipt uploaded again, attempts %d: %v", uploads.Load(), err)
	}
	page, err := client.TurnCompletions(ctx, baseline.Next, 10)
	ref := store.ManagedCompletionRef("mac", "claude", run.ID)
	if err != nil || len(page.Items) != 1 || page.Items[0].TurnID != run.TurnID || page.Items[0].Session != ref.String() || page.Items[0].Status != "failed" {
		t.Fatalf("gateway page %+v %v", page, err)
	}
	rows, _, err := client.List(ctx, store.SessionQuery{Machine: "mac"})
	if err != nil || len(rows) != 1 || rows[0].Ref != ref || rows[0].ManagedID != run.ID {
		t.Fatalf("desktop session list %+v %v", rows, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/v1/sessions/"+url.PathEscape(ref.String()), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer test-reader")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var row store.Session
	err = json.NewDecoder(resp.Body).Decode(&row)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || row.Address != ref.String() || row.Status != "failed" {
		t.Fatalf("session lookup %d %+v %v", resp.StatusCode, row, err)
	}
	transcript, err := client.Read(ctx, fleet.ReadParams{Ref: ref, View: session.ViewChat})
	if err != nil || len(transcript.Events) != 1 || transcript.Events[0].TurnID != run.TurnID || transcript.Events[0].Type != engine.TypeError {
		t.Fatalf("mobile transcript %+v %v", transcript, err)
	}
	if err = viewer.syncRemoteCompletions(ctx); err != nil {
		t.Fatal(err)
	}
	transcript, err = viewer.Read(ctx, "r:"+ref.String())
	if err != nil || len(transcript.Events) != 1 || transcript.Events[0].TurnID != run.TurnID {
		t.Fatalf("desktop transcript %+v %v", transcript, err)
	}

	// A new database connection must keep the original event despite a stale
	// result for the same full ref. Another full ref may use the same turn ID.
	durable, err := postgres.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer durable.Close()
	item := page.Items[0]
	item.Status, item.Title = store.StatusCompleted, "stale payload"
	if err = durable.WriteCompletion(ctx, item); err != nil {
		t.Fatal(err)
	}
	item.Session = "mac:claude:another-session"
	if err = durable.WriteCompletion(ctx, item); err != nil {
		t.Fatal(err)
	}
	persisted, err := durable.TurnCompletions(ctx, baseline.Next, 10, nil)
	if err != nil || len(persisted.Items) != 2 || !persisted.Items[0].FinishedAt.Equal(page.Items[0].FinishedAt) || persisted.Items[1].Session != item.Session {
		t.Fatalf("persisted events %+v %v", persisted, err)
	}
	first := page.Items[0]
	first.FinishedAt = persisted.Items[0].FinishedAt
	if persisted.Items[0] != first {
		t.Fatalf("first completion was overwritten: %+v", persisted.Items[0])
	}
}
