//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

var errDown = errors.New("sink down")

func localKey(id string) local.Key { return local.Key{Engine: "claude", NativeID: id} }

// flaky is a sink that can be made to fail, and that counts what it took in. before
// failures are refused up front. after failures are applied and then reported as
// lost, the way a network drop after a commit looks to the sender.
type flaky struct {
	*memstore.Store
	mu        sync.Mutex
	opens     int // Open fails this many more times
	before    int
	after     int
	delivered map[string]int // events taken in, by position
	deletes   []store.Ref
}

func newFlaky() *flaky {
	return &flaky{Store: memstore.New(), delivered: map[string]int{}}
}

func (f *flaky) open(context.Context) (store.Sink, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.opens > 0 {
		f.opens--
		return nil, errDown
	}
	return keepOpen{f}, nil
}

func (f *flaky) WriteBatch(ctx context.Context, row store.Session, events []store.Event) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.before > 0 {
		f.before--
		return errDown
	}
	if err := f.Store.WriteBatch(ctx, row, events); err != nil {
		return err
	}
	for _, e := range events {
		f.delivered[fmt.Sprint(row.Ref, e.Offset, e.Index)]++
	}
	if f.after > 0 {
		f.after--
		return errDown
	}
	return nil
}

func (f *flaky) DeleteSession(ctx context.Context, ref store.Ref) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletes = append(f.deletes, ref)
	return f.Store.DeleteSession(ctx, ref)
}

func (f *flaky) Claim(ctx context.Context, machine string) (int64, []byte, error) {
	return f.Store.Claim(ctx, machine)
}

func (f *flaky) Finish(ctx context.Context, id int64, output, failure string) error {
	return f.Store.Finish(ctx, id, output, failure)
}

// pending is whether the local store still has anything for the sink.
func pending(t *testing.T, d *daemon) bool {
	t.Helper()
	dirty, err := d.db.Dirty(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	outbox, err := d.db.Outbox(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return len(dirty)+len(outbox) > 0
}

// writeSessions makes sessions of several sizes and returns every event text by session.
func writeSessions(m *machine, count, lines int) map[string][]string {
	want := map[string][]string{}
	for i := 0; i < count; i++ {
		id := fmt.Sprint("s", i)
		var content strings.Builder
		for j := 0; j < lines+i; j++ {
			text := fmt.Sprint(id, " line ", j)
			content.WriteString(claudeLine("/work", text))
			want[id] = append(want[id], text)
		}
		m.writeClaude(id, content.String())
	}
	return want
}

func checkSink(t *testing.T, db store.Reader, machine string, want map[string][]string) {
	t.Helper()
	for id, texts := range want {
		got := eventTexts(t, db, store.Ref{Machine: machine, Engine: "claude", NativeID: id})
		if strings.Join(got, "\n") != strings.Join(texts, "\n") {
			t.Errorf("%s: %d events, want %d", id, len(got), len(texts))
		}
	}
}

// A machine with no Sink collects into its local store. Giving it a Sink later uploads
// everything that was collected.
func TestSyncLocalOnlyThenSink(t *testing.T) {
	a := newMachine(t, nil, "a")
	want := writeSessions(a, 3, uploadBatch/2)
	a.sync()
	checkSink(t, a.d.db, "a", want)
	if !pending(t, a.d) {
		t.Fatal("nothing waits for a sink")
	}

	sink := newFlaky()
	a.sink = sink
	a.d = a.newDaemon()
	a.sync()
	checkSink(t, sink, "a", want)
	if pending(t, a.d) {
		t.Fatal("still pending after the upload")
	}
	for key, n := range sink.delivered {
		if n != 1 {
			t.Errorf("%s delivered %d times", key, n)
		}
	}
	// Idle passes send nothing more.
	before := len(sink.delivered)
	a.sync()
	if len(sink.delivered) != before {
		t.Fatal("an idle pass uploaded")
	}
}

// The Sink going away at any point loses nothing and, apart from the batch whose
// acknowledgement was lost, sends nothing twice. The daemon keeps collecting meanwhile.
func TestSyncInterruptedSink(t *testing.T) {
	sink := newFlaky()
	a := newMachine(t, sink, "a")
	// More than one upload batch in a session, so a failure can fall between batches.
	want := writeSessions(a, 4, uploadBatch+uploadBatch/2)
	sink.opens, sink.before, sink.after = 2, 2, 1

	ctx := context.Background()
	if err := a.d.collect(ctx); err != nil {
		t.Fatal(err)
	}
	failures := 0
	for pass := 0; pending(t, a.d) || a.d.sink == nil; pass++ {
		if pass > 20 {
			t.Fatal("the upload never finished")
		}
		if err := a.d.upload(ctx); err != nil {
			failures++
		}
		// Collection goes on while the sink is down.
		if pass == 1 {
			appendTo(t, a.cfg.Collect.Dirs["claude"]+"/projects/p/s0.jsonl", claudeLine("/work", "late"))
			want["s0"] = append(want["s0"], "late")
			if err := a.d.collect(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Two failed opens, then one pass in which the refused writes and the lost
	// acknowledgement all happen: the Sink is healthy, so that pass tries every session.
	if failures != 3 {
		t.Errorf("%d failed passes, want 3", failures)
	}
	checkSink(t, sink, "a", want)
	resent := 0
	for _, n := range sink.delivered {
		if n > 1 {
			resent += n - 1
		}
	}
	if resent != uploadBatch {
		t.Errorf("%d events sent twice, want the %d of the batch whose acknowledgement was lost", resent, uploadBatch)
	}
}

// A daemon restarted while the Sink is down picks up from the local store.
func TestSyncSinkDownAcrossRestart(t *testing.T) {
	sink := newFlaky()
	a := newMachine(t, sink, "a")
	want := writeSessions(a, 2, 30)
	sink.opens = 1000
	a.sync2(t)
	a.d = a.newDaemon()
	a.sync2(t)
	sink.opens = 0
	a.d.retryAt = a.d.retryAt.Add(-1)
	a.sync()
	checkSink(t, sink, "a", want)
}

// sync2 is a pass that expects the upload to fail.
func (m *machine) sync2(t *testing.T) {
	t.Helper()
	if err := m.d.collect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := m.d.upload(context.Background()); err == nil {
		t.Fatal("upload to a dead sink succeeded")
	}
}

func TestUploadFollowsCodexAfterManagedCompletion(t *testing.T) {
	ctx := t.Context()
	sink := newFlaky()
	d := newMachine(t, sink, "mac").d
	key := local.Key{Engine: "codex", NativeID: "resumed"}
	ref := store.Ref{Machine: "mac", Engine: key.Engine, NativeID: key.NativeID}
	id := strings.Repeat("b", 24)
	dir := filepath.Join(d.sessions.Root(), id)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	end := time.Now().UTC().Add(-time.Minute)
	metadata, err := json.Marshal(session.Session{
		ID: id, NativeID: key.NativeID, Engine: key.Engine, CWD: "/work",
		Status: session.StatusCompleted, Created: end.Add(-time.Minute), Updated: end,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "metadata.json"), metadata, 0600); err != nil {
		t.Fatal(err)
	}
	if err := d.db.RecordManaged(ctx, key, id, store.StatusCompleted, "", ""); err != nil {
		t.Fatal(err)
	}
	for i, step := range []struct{ state, want string }{
		{engine.StateOpen, store.StatusCompleted}, // older native snapshot
		{engine.StateOpen, store.StatusInProgress},
		{engine.StateDone, store.StatusCompleted},
		{engine.StateOpen, store.StatusInProgress},
		{engine.StateAsking, store.StatusIncomplete},
	} {
		at := end.Add(time.Duration(2*i-1) * time.Second)
		if err := d.db.Commit(ctx, key, local.Step{
			Complete: true, Updated: at, Meta: engine.SessionMeta{CWD: "/work", State: step.state},
			Events: []store.Event{{Offset: int64(i + 1), Event: engine.Event{Type: engine.TypeUser, Text: "next", Time: at}}},
		}); err != nil {
			t.Fatal(err)
		}
		if err := d.upload(ctx); err != nil {
			t.Fatal(err)
		}
		row, err := sink.GetSession(ctx, ref)
		if err != nil || row.Status != step.want || row.ManagedID != id || (step.state == engine.StateAsking && row.IncompleteReason != store.ReasonInputRequired) {
			t.Fatalf("step %d: got %s (%s), want %s, err=%v", i, row.Status, row.IncompleteReason, step.want, err)
		}
	}
}

func TestUploadFollowsNativeActivityAfterManagedFailure(t *testing.T) {
	db := newFlaky()
	a := newMachine(t, db, "mac")
	now := time.Now().UTC()
	line := func(at time.Time) string {
		return strings.Replace(claudeLine("/work", "native message"), "2024-01-01T10:00:00Z", at.Format(time.RFC3339Nano), 1)
	}
	log := a.writeClaude("resumed", line(now.Add(-3*time.Minute)))
	a.sync()
	id := strings.Repeat("a", 24)
	dir := filepath.Join(a.d.sessions.Root(), id)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	metadata, err := json.Marshal(session.Session{
		ID: id, NativeID: "resumed", Engine: "claude", CWD: "/work",
		Status: session.StatusFailed, Created: now.Add(-3 * time.Minute), Updated: now.Add(-2 * time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "metadata.json"), metadata, 0600); err != nil {
		t.Fatal(err)
	}
	a.sync()
	ref := store.Ref{Machine: "mac", Engine: "claude", NativeID: "resumed"}
	row, err := db.GetSession(t.Context(), ref)
	if err != nil || row.Status != store.StatusFailed {
		t.Fatalf("before native activity: %+v, %v", row, err)
	}
	appendTo(t, log, line(now.Add(-time.Minute)))
	a.sync()
	row, err = db.GetSession(t.Context(), ref)
	if err != nil || row.Status != store.StatusInProgress || row.ManagedID != id {
		t.Fatalf("after native activity: %+v, %v", row, err)
	}
}

// With an owner the Sink gets the row and no events, and what it had before is removed.
func TestOwnedSessionUploadsMetadataOnly(t *testing.T) {
	sink := newFlaky()
	a := newMachine(t, sink, "a")
	path := a.writeClaude("s1", claudeLine("/work", "one"))
	a.writeClaude("s2", claudeLine("/work", "other"))
	a.sync()
	ref := store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"}
	if got := eventTexts(t, sink, ref); len(got) != 1 {
		t.Fatalf("before the owner: %v", got)
	}

	if err := a.d.db.SetOwner(context.Background(), "claude", "s1", "senate"); err != nil {
		t.Fatal(err)
	}
	appendTo(t, path, claudeLine("/work", "two"))
	a.sync()
	a.sync()
	row, err := sink.GetSession(context.Background(), ref)
	if err != nil || row.Owner != "senate" || row.CWD != "/work" {
		t.Fatalf("row = %+v, %v", row, err)
	}
	if got := eventTexts(t, sink, ref); len(got) != 0 {
		t.Fatalf("the owned session's events were uploaded: %v", got)
	}
	// Others are untouched, and the owned session stays readable locally.
	if got := eventTexts(t, sink, store.Ref{Machine: "a", Engine: "claude", NativeID: "s2"}); len(got) != 1 {
		t.Fatalf("other session: %v", got)
	}
	if got := eventTexts(t, a.d.db, localRef("s1")); strings.Join(got, ",") != "one,two" {
		t.Fatalf("local events = %v", got)
	}

	// The host may be told about the session before its file has been read.
	if err = a.d.db.SetOwner(context.Background(), "claude", "s3", "senate"); err != nil {
		t.Fatal(err)
	}
	a.writeClaude("s3", claudeLine("/work", "early"))
	a.sync()
	row, err = sink.GetSession(context.Background(), store.Ref{Machine: "a", Engine: "claude", NativeID: "s3"})
	if err != nil || row.Owner != "senate" {
		t.Fatalf("row = %+v, %v", row, err)
	}
	if got := eventTexts(t, sink, store.Ref{Machine: "a", Engine: "claude", NativeID: "s3"}); len(got) != 0 {
		t.Fatalf("events = %v", got)
	}
}

// Managed status and model go out with the row, with no separate call.
func TestRowCarriesModelAndManaged(t *testing.T) {
	sink := newFlaky()
	a := newMachine(t, sink, "a")
	const line = `{"type":"assistant","timestamp":"2024-01-01T10:00:01Z","cwd":"/work","message":{"model":"claude-x","stop_reason":"end_turn","content":[{"type":"text","text":"hi"}]}}` + "\n"
	a.writeClaude("s1", line)
	a.sync()
	row, err := sink.GetSession(context.Background(), store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"})
	if err != nil || row.Model != "claude-x" || row.State != "done" || row.Status != store.StatusCompleted {
		t.Fatalf("row = %+v, %v", row, err)
	}
	if err = a.d.db.RecordManaged(context.Background(), localKey("s1"), "m1", store.StatusInProgress, "", ""); err != nil {
		t.Fatal(err)
	}
	a.sync()
	row, err = sink.GetSession(context.Background(), store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"})
	if err != nil || row.ManagedID != "m1" || row.Status != store.StatusInProgress {
		t.Fatalf("row = %+v, %v", row, err)
	}
}

// A managed session's row names the model it asks for, not the one its file
// last reported: a gateway can resolve an alias to a different name on every
// call, and a phone reading the row would see the model change by itself.
func TestRowKeepsTheManagedModel(t *testing.T) {
	sink := newFlaky()
	a := newMachine(t, sink, "a")
	const line = `{"type":"assistant","timestamp":"2024-01-01T10:00:01Z","cwd":"/work","message":{"model":"muses/deepseek-flash","stop_reason":"end_turn","content":[{"type":"text","text":"hi"}]}}` + "\n"
	a.writeClaude("s1", line)
	managed := session.Session{
		ID: "0123456789abcdef01234567", Machine: "a", Engine: "claude", CWD: "/work",
		NativeID: "s1", Status: session.StatusCompleted,
		SessionSettings: session.SessionSettings{Model: "boss/DeepSeek/deepseek-v4-flash", Effort: "high"},
	}
	body, err := json.Marshal(managed)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(a.state, managed.ID)
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "metadata.json"), body, 0600); err != nil {
		t.Fatal(err)
	}
	if err = a.d.db.RecordManaged(context.Background(), localKey("s1"), managed.ID, store.StatusCompleted, "", ""); err != nil {
		t.Fatal(err)
	}
	a.sync()
	row, err := sink.GetSession(context.Background(), store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"})
	if err != nil || row.Model != managed.Model || row.Effort != "high" {
		t.Fatalf("row = %+v, %v", row, err)
	}
}

func TestManagedTitleChangesUploadWithoutNewEvents(t *testing.T) {
	sink := newFlaky()
	a := newMachine(t, sink, "a")
	a.writeClaude("s1", claudeLine("/work", "original"))
	a.sync()
	ctx := t.Context()
	managed := session.Session{
		ID: "0123456789abcdef01234567", Name: "chosen", Machine: "a", Engine: "claude", CWD: "/work",
		NativeID: "s1", Status: session.StatusCompleted,
	}
	body, err := json.Marshal(managed)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(a.state, managed.ID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "metadata.json"), body, 0600); err != nil {
		t.Fatal(err)
	}
	a.sync()
	ref := store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"}
	before, err := sink.GetSession(ctx, ref)
	if err != nil || before.Title != "chosen" {
		t.Fatalf("first name = %q, %v", before.Title, err)
	}
	if _, err := a.d.sessions.Rename(managed.ID, "renamed"); err != nil {
		t.Fatal(err)
	}
	a.sync()
	after, err := sink.GetSession(ctx, ref)
	if err != nil || after.Title != "renamed" || !after.Updated.Equal(before.Updated) {
		t.Fatalf("renamed = %q, updated %v, error %v", after.Title, after.Updated, err)
	}
}

// The CLI list and models go up when they change, and not otherwise.
func TestMachineInfoUploadsOnChange(t *testing.T) {
	sink := newFlaky()
	a := newMachine(t, sink, "a")
	// CI machines have no agent CLI, and the info lists what is installed.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\necho 1.0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// The report now includes skill bodies; keep both discovery and catalogs
	// independent of the developer's installed CLIs and changing home files.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	for _, id := range engine.IDs() {
		path := filepath.Join(bin, "missing-"+id)
		if id == "claude" {
			path = filepath.Join(bin, "claude")
		}
		t.Setenv("ONEAGENT_BIN_"+strings.ToUpper(id), path)
	}
	skillDir := filepath.Join(home, ".claude", "skills", "review")
	if err := os.MkdirAll(skillDir, 0700); err != nil {
		t.Fatal(err)
	}
	skillPath := filepath.Join(skillDir, "SKILL.md")
	if err := os.WriteFile(skillPath, []byte("review v1"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := a.d.refreshMachine(ctx); err != nil {
		t.Fatal(err)
	}
	a.sync()
	first, err := sink.ReadMachine(ctx, "a")
	if err != nil || len(first.Models) == 0 {
		t.Fatalf("info = %+v, %v", first, err)
	}
	if err = a.d.refreshMachine(ctx); err != nil {
		t.Fatal(err)
	}
	if _, text, err := a.d.db.PendingInfo(ctx); err != nil || text != "" {
		t.Fatalf("unchanged info is pending (bytes=%d): %v", len(text), err)
	}
	if skills := first.Skills["claude"]; len(skills) != 1 || skills[0].Body != "review v1" {
		t.Fatalf("skills = %+v", skills)
	}
	if err := os.WriteFile(skillPath, []byte("review v2"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.d.refreshMachine(ctx); err != nil {
		t.Fatal(err)
	}
	pending, text, err := a.d.db.PendingInfo(ctx)
	if err != nil || text == "" || pending.Skills["claude"][0].Body != "review v2" {
		t.Fatalf("skill change was not marked for upload: %v", err)
	}
}

func TestModelSyncRetriesAndKeepsLastGoodCatalog(t *testing.T) {
	sink := newFlaky()
	a := newMachine(t, sink, "a")
	dir := t.TempDir()
	bin := filepath.Join(dir, "agy")
	calls := filepath.Join(dir, "calls")
	piCalls := filepath.Join(dir, "pi-calls")
	t.Setenv("MODEL_PROBE_CALLS", calls)
	t.Setenv("PI_PROBE_CALLS", piCalls)
	t.Setenv("MODEL_PROBE_ONCE", filepath.Join(dir, "first-attempt"))
	for _, id := range engine.IDs() {
		t.Setenv("ONEAGENT_BIN_"+strings.ToUpper(id), filepath.Join(dir, id))
	}
	if err := os.WriteFile(bin, []byte(`#!/bin/sh
if [ "$1" != models ]; then
  echo 1.0
  exit 0
fi
echo query >> "$MODEL_PROBE_CALLS"
case "$MODEL_PROBE_MODE" in
  fail) exit 1 ;;
  retry)
    if [ ! -f "$MODEL_PROBE_ONCE" ]; then
      touch "$MODEL_PROBE_ONCE"
      exit 1
    fi
    printf 'updated\tUpdated model\n' ;;
  *) printf 'initial\tInitial model\n' ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pi"), []byte(`#!/bin/sh
if [ "$1" = --list-models ]; then
  echo query >> "$PI_PROBE_CALLS"
  printf 'provider model context maxOut thinking images\nexample stable 10k 1k no no\n'
else
  echo 1.0
fi
`), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	check := func(count, otherCount int, want string) {
		t.Helper()
		for path, expected := range map[string]int{calls: count, piCalls: otherCount} {
			log, err := os.ReadFile(path)
			if err != nil || strings.Count(string(log), "query\n") != expected {
				t.Fatalf("%s queries = %q, want %d, error %v", filepath.Base(path), log, expected, err)
			}
		}
		info, _, err := a.d.db.MachineInfo(ctx)
		models := info.Models["agy"].Models
		if err != nil || len(models) != 1 || models[0].ID != want {
			t.Fatalf("cached models = %+v, want %s, error %v", models, want, err)
		}
		if models := info.Models["pi"].Models; len(models) != 1 || models[0].ID != "example/stable" {
			t.Fatalf("other CLI's catalog changed: %+v", models)
		}
	}
	t.Setenv("MODEL_PROBE_MODE", "")
	if err := a.d.refreshMachine(ctx); err != nil {
		t.Fatal(err)
	}
	check(1, 1, "initial")
	before, err := a.d.db.LastModelCheck(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.d.refreshMachine(ctx); err != nil {
		t.Fatal(err)
	}
	check(1, 1, "initial")

	t.Setenv("MODEL_PROBE_MODE", "retry")
	if ok, err := a.d.syncAgentModels(ctx, "agy"); err != nil || !ok {
		t.Fatalf("manual retry did not recover: %v, %v", ok, err)
	}
	check(3, 1, "updated")
	if after, err := a.d.db.LastModelCheck(ctx); err != nil || !after.Equal(before) {
		t.Fatalf("manual refresh changed the daily schedule: %v, %v", after, err)
	}
	a.sync()

	t.Setenv("MODEL_PROBE_MODE", "fail")
	if ok, err := a.d.syncAgentModels(ctx, "agy"); err != nil || ok {
		t.Fatalf("manual sync after two failures: %v, %v", ok, err)
	}
	check(5, 1, "updated")

	info, _, err := a.d.db.MachineInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.d.db.SetInfoWithModelCheck(ctx, info, time.Now().Add(-modelEvery-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := a.d.refreshMachine(ctx); err != nil {
		t.Fatal(err)
	}
	check(7, 2, "updated")
	if err := a.d.refreshMachine(ctx); err != nil {
		t.Fatal(err)
	}
	check(7, 2, "updated")
	a.sync()
	remote, err := sink.ReadMachine(ctx, "a")
	if err != nil || len(remote.Models["agy"].Models) != 1 || remote.Models["agy"].Models[0].ID != "updated" {
		t.Fatalf("failed refresh changed uploaded catalog: %+v, %v", remote.Models["agy"], err)
	}
}

// With ONEAGENT_REAL_CLAUDE set to a Claude config directory (read only), the same
// interruption on real sessions: whatever the local store holds, the sink ends with.
func TestSyncInterruptedSinkOnRealSessions(t *testing.T) {
	dir := os.Getenv("ONEAGENT_REAL_CLAUDE")
	if dir == "" {
		t.Skip("ONEAGENT_REAL_CLAUDE not set")
	}
	sink := newFlaky()
	a := newMachine(t, sink, "a")
	a.cfg.Collect.Dirs["claude"] = dir
	a.d.cfg = a.cfg
	sink.opens, sink.before, sink.after = 3, 5, 3
	ctx := context.Background()
	if err := a.d.collect(ctx); err != nil {
		t.Fatal(err)
	}
	failures := 0
	for pass := 0; pending(t, a.d) || a.d.sink == nil; pass++ {
		if pass > 100 {
			t.Fatal("the upload never finished")
		}
		if a.d.upload(ctx) != nil {
			failures++
		}
	}
	rows, err := a.d.db.ListSessions(ctx, "", 100000)
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, row := range rows {
		local, _, err := a.d.db.ReadEvents(ctx, localRef(row.NativeID), 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		remote, _, err := sink.ReadEvents(ctx, store.Ref{Machine: "a", Engine: "claude", NativeID: row.NativeID}, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(local) != len(remote) {
			t.Errorf("%s: %d events locally, %d in the sink", row.NativeID, len(local), len(remote))
		}
		total += len(local)
	}
	resent := 0
	for _, n := range sink.delivered {
		resent += n - 1
	}
	t.Logf("%d sessions, %d events, %d failed passes, %d events sent twice (lost acknowledgements)", len(rows), total, failures, resent)
	if len(sink.delivered) != total {
		t.Errorf("sink took %d distinct events, local store has %d", len(sink.delivered), total)
	}
}

// refusing is a healthy Sink that always refuses one session.
type refusing struct {
	*memstore.Store
	bad string
}

func (r refusing) WriteBatch(ctx context.Context, row store.Session, events []store.Event) error {
	if row.NativeID == r.bad {
		return errors.New("row refused")
	}
	return r.Store.WriteBatch(ctx, row, events)
}

func TestRefusedSessionDoesNotBlockOthers(t *testing.T) {
	sink := refusing{Store: memstore.New(), bad: "s0"}
	a := newMachine(t, sink, "a")
	want := writeSessions(a, 3, 2)
	ctx := context.Background()
	if err := a.d.collect(ctx); err != nil {
		t.Fatal(err)
	}
	err := a.d.upload(ctx)
	var refused sessionsRefused
	if !errors.As(err, &refused) {
		t.Fatalf("err = %v", err)
	}
	if a.d.sink == nil {
		t.Fatal("a healthy Sink was dropped")
	}
	delete(want, "s0")
	checkSink(t, sink, "a", want)
}

func TestStartupProbeReusesCatalogUntilBinaryChanges(t *testing.T) {
	a := newMachine(t, newFlaky(), "startup")
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	for _, id := range engine.IDs() {
		t.Setenv("ONEAGENT_BIN_"+strings.ToUpper(id), filepath.Join(dir, id))
	}
	path := filepath.Join(dir, "claude")
	count := filepath.Join(dir, "probes")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nif [ \"$1\" = --version ]; then echo 1 >> \"$HOME/probes\"; fi\necho 1.0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := a.d.probeAtStartup(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if calls, err := os.ReadFile(count); err != nil || string(calls) != "1\n" {
		t.Fatalf("calls = %q, err = %v", calls, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if cached, _, err := a.d.db.MachineInfo(t.Context()); err != nil || len(cached.CLIs) != 1 {
		t.Fatalf("cached list changed without startup: %v", err)
	}
	if err := a.d.probeAtStartup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if info, _, err := a.d.db.MachineInfo(t.Context()); err != nil || len(info.CLIs) != 0 {
		t.Fatalf("stale CLI after restart: %v", err)
	}
}

func TestMissingImageChecksYieldToNewUploadsAndResume(t *testing.T) {
	d := newMachine(t, nil, "mac").d
	// Without worker files these markers remain missing across passes.
	d.sessions = nil
	ctx := t.Context()
	for i := range 17 {
		if err := d.db.MarkResultSummaryMissingImages(ctx, "session", fmt.Sprintf("t%02d", i), true, 1); err != nil {
			t.Fatal(err)
		}
	}
	wake := make(chan struct{}, 1)
	wake <- struct{}{}
	d.uploadWake = wake
	for _, want := range []int{8, 16, 17} {
		if err := d.requeueReadyMissingSummaries(ctx); err != nil {
			t.Fatal(err)
		}
		if got := len(d.summaryMissingProbes); got != want || len(wake) != 1 {
			t.Fatalf("checked %d, want %d, queued wake=%d", got, want, len(wake))
		}
	}
	<-wake
	d.summaryMissingProbes = nil
	if err := d.requeueReadyMissingSummaries(ctx); err != nil {
		t.Fatal(err)
	}
	if got := len(d.summaryMissingProbes); got != 17 {
		t.Fatalf("idle pass checked %d, want 17", got)
	}
}
