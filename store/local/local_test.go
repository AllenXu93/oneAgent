package local

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

var ctx = context.Background()

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir(), "m")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func events(texts ...string) []store.Event {
	out := make([]store.Event, len(texts))
	for i, text := range texts {
		out[i] = store.Event{Offset: int64(i * 10), Event: engine.Event{Type: "user", Text: text}}
	}
	return out
}

func step(path string, offset int64, complete bool, texts ...string) Step {
	return Step{
		Path: path, Offset: offset, Meta: engine.SessionMeta{CWD: "/w", Title: "t", Model: "m1", Effort: "high", State: engine.StateDone},
		Updated: time.Unix(100, 0), Events: events(texts...), Complete: complete, Size: 50, ModTime: time.Unix(100, 0),
	}
}

var key = Key{Engine: "claude", NativeID: "s"}

func texts(t *testing.T, s *Store) []string {
	t.Helper()
	got, _, err := s.ReadEvents(ctx, store.Ref{Engine: key.Engine, NativeID: key.NativeID}, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, e := range got {
		out = append(out, e.Text)
	}
	return out
}

// A branch starts at the CLI's own message id, so the store must carry it. A
// message the host wrote itself has none.
func TestEventsKeepNativeMessageIDs(t *testing.T) {
	s := open(t)
	batch := step("/f", 20, true, "a")
	batch.Events[0].Event.NativeMessageID = "u1"
	if err := s.Commit(ctx, key, batch); err != nil {
		t.Fatal(err)
	}
	got, _, err := s.ReadEvents(ctx, store.Ref{Engine: key.Engine, NativeID: key.NativeID}, 0, 0)
	if err != nil || len(got) != 1 || got[0].NativeMessageID != "u1" {
		t.Fatalf("events = %+v, %v", got, err)
	}
}

func TestCommitIsIdempotentAndPartialUntilComplete(t *testing.T) {
	s := open(t)
	if err := s.Commit(ctx, key, step("/f", 20, false, "a", "b")); err != nil {
		t.Fatal(err)
	}
	// Until a batch says the file was read to its end, the file still looks changed.
	p := must(s.Progress(ctx))[key]
	if p.Offset != 20 || p.Size != 0 || !p.ModTime.IsZero() {
		t.Fatalf("progress = %+v", p)
	}
	// A repeated batch adds nothing.
	if err := s.Commit(ctx, key, step("/f", 20, false, "a", "b")); err != nil {
		t.Fatal(err)
	}
	next := step("/f", 30, true, "b", "c")
	next.Events[0].Offset, next.Events[1].Offset = 10, 20
	if err := s.Commit(ctx, key, next); err != nil {
		t.Fatal(err)
	}
	if got := texts(t, s); len(got) != 3 || got[2] != "c" {
		t.Fatalf("events = %v", got)
	}
	p = must(s.Progress(ctx))[key]
	if p.Offset != 30 || p.Size != 50 || !p.ModTime.Equal(time.Unix(100, 0)) || p.Meta.Model != "m1" {
		t.Fatalf("progress = %+v", p)
	}
	row, err := s.GetSession(ctx, store.Ref{Engine: "claude", NativeID: "s"})
	if err != nil || row.Model != "m1" || row.Effort != "high" || row.State != "done" || row.Status != store.StatusCompleted || row.Machine != "m" {
		t.Fatalf("row = %+v, %v", row, err)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestReplaceAndExcludeQueueOneDelete(t *testing.T) {
	s := open(t)
	// A session never stored needs no remote delete.
	if err := s.Exclude(ctx, Key{"claude", "never"}, Progress{Path: "/n", Meta: engine.SessionMeta{CWD: "/x"}}); err != nil {
		t.Fatal(err)
	}
	if out := must(s.Outbox(ctx)); len(out) != 0 {
		t.Fatalf("outbox = %+v", out)
	}
	if err := s.Commit(ctx, key, step("/f", 20, true, "a", "b")); err != nil {
		t.Fatal(err)
	}
	if err := s.Replace(ctx, key); err != nil {
		t.Fatal(err)
	}
	if err := s.Replace(ctx, key); err != nil {
		t.Fatal(err)
	}
	if out := must(s.Outbox(ctx)); len(out) != 1 || out[0].Key != key {
		t.Fatalf("outbox = %+v", out)
	}
	if got := texts(t, s); len(got) != 0 {
		t.Fatalf("events = %v", got)
	}
	if p := must(s.Progress(ctx))[key]; p.Offset != 0 || p.Size != 0 {
		t.Fatalf("progress = %+v", p)
	}
	// Excluded: hidden everywhere, and only enough kept to skip the file.
	if err := s.Commit(ctx, key, step("/f", 20, true, "a")); err != nil {
		t.Fatal(err)
	}
	if err := s.Exclude(ctx, key, Progress{Path: "/f", Size: 7, ModTime: time.Unix(5, 0), Meta: engine.SessionMeta{CWD: "/w", Title: "secret"}}); err != nil {
		t.Fatal(err)
	}
	if rows := must(s.ListSessions(ctx, "", 10)); len(rows) != 0 {
		t.Fatalf("rows = %+v", rows)
	}
	if _, err := s.GetSession(ctx, store.Ref{Engine: "claude", NativeID: "s"}); err == nil {
		t.Fatal("excluded session found")
	}
	if p := must(s.Progress(ctx))[key]; !p.Excluded || p.Meta.CWD != "/w" || p.Meta.Title != "" || p.Size != 7 {
		t.Fatalf("progress = %+v", p)
	}
	if dirty := must(s.Dirty(ctx)); len(dirty) != 0 {
		t.Fatalf("dirty = %+v", dirty)
	}
}

// The uploader clears a row's changes only if no more arrived while it uploaded.
func TestUploadedKeepsChangesMadeMeanwhile(t *testing.T) {
	s := open(t)
	if err := s.Commit(ctx, key, step("/f", 10, true, "a")); err != nil {
		t.Fatal(err)
	}
	dirty := must(s.Dirty(ctx))
	if len(dirty) != 1 {
		t.Fatalf("dirty = %+v", dirty)
	}
	more := step("/f", 20, true, "b")
	more.Events[0].Offset = 10
	if err := s.Commit(ctx, key, more); err != nil {
		t.Fatal(err)
	}
	_, last, err := s.EventsAfter(ctx, key, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Uploaded(ctx, dirty[0], last, true); err != nil {
		t.Fatal(err)
	}
	again := must(s.Dirty(ctx))
	if len(again) != 1 || again[0].Uploaded != last {
		t.Fatalf("dirty after = %+v", again)
	}
	got, last2, err := s.EventsAfter(ctx, key, again[0].Uploaded, 10)
	if err != nil || len(got) != 1 || got[0].Event.Text != "b" {
		t.Fatalf("events after = %+v, %v", got, err)
	}
	if err = s.Uploaded(ctx, again[0], last2, true); err != nil {
		t.Fatal(err)
	}
	if left := must(s.Dirty(ctx)); len(left) != 0 {
		t.Fatalf("dirty = %+v", left)
	}
}

func TestOwnerQueuesDeleteAndStaysThroughCollection(t *testing.T) {
	s := open(t)
	// Before the file is read the row is a placeholder: hidden, and not uploaded.
	if err := s.SetOwner(ctx, "claude", "s", "senate"); err != nil {
		t.Fatal(err)
	}
	if rows := must(s.ListSessions(ctx, "", 10)); len(rows) != 0 {
		t.Fatalf("rows = %+v", rows)
	}
	if dirty := must(s.Dirty(ctx)); len(dirty) != 0 {
		t.Fatalf("dirty = %+v", dirty)
	}
	if err := s.Commit(ctx, key, step("/f", 10, true, "a")); err != nil {
		t.Fatal(err)
	}
	dirty := must(s.Dirty(ctx))
	if len(dirty) != 1 || dirty[0].Row.Owner != "senate" {
		t.Fatalf("dirty = %+v", dirty)
	}
	// Running a queued delete starts the session over as unuploaded.
	out := must(s.Outbox(ctx))
	if len(out) != 1 {
		t.Fatalf("outbox = %+v", out)
	}
	if err := s.Uploaded(ctx, dirty[0], 5, true); err != nil {
		t.Fatal(err)
	}
	if err := s.Deleted(ctx, out[0]); err != nil {
		t.Fatal(err)
	}
	if d := must(s.Dirty(ctx)); len(d) != 1 || d[0].Uploaded != 0 {
		t.Fatalf("dirty = %+v", d)
	}
	// Setting the same owner again changes nothing.
	if err := s.SetOwner(ctx, "claude", "s", "senate"); err != nil {
		t.Fatal(err)
	}
	if out = must(s.Outbox(ctx)); len(out) != 0 {
		t.Fatalf("outbox = %+v", out)
	}
}

func TestCustomTitleSurvivesCollection(t *testing.T) {
	s := open(t)
	ref := store.Ref{Engine: key.Engine, NativeID: key.NativeID}
	first := step("/f", 10, true)
	first.Meta.Title = "original"
	if err := s.Commit(ctx, key, first); err != nil {
		t.Fatal(err)
	}
	if err := s.SetTitle(ctx, key, "custom"); err != nil {
		t.Fatal(err)
	}
	first.Meta.Title = "updated original"
	if err := s.Commit(ctx, key, first); err != nil {
		t.Fatal(err)
	}
	got := must(s.GetSession(ctx, ref))
	if got.Title != "custom" || !got.Updated.Equal(first.Updated) {
		t.Fatalf("renamed row = %+v", got)
	}
	dirty := must(s.Dirty(ctx))
	if len(dirty) != 1 || dirty[0].Row.Title != "updated original" || dirty[0].Row.CustomTitle != "custom" {
		t.Fatalf("upload = %+v", dirty)
	}
	if err := s.SetTitle(ctx, key, ""); err != nil {
		t.Fatal(err)
	}
	if got = must(s.GetSession(ctx, ref)); got.Title != "updated original" {
		t.Fatalf("reset row = %+v", got)
	}
}

func TestBackfillSessionMetadataKeepsUploadedEvents(t *testing.T) {
	s := open(t)
	if err := s.Commit(ctx, key, step("/f", 10, true, "original")); err != nil {
		t.Fatal(err)
	}
	initial := must(s.Dirty(ctx))[0]
	_, last, err := s.EventsAfter(ctx, key, 0, 10)
	if err != nil || last == 0 {
		t.Fatalf("last event = %d, %v", last, err)
	}
	if err = s.Uploaded(ctx, initial, last, true); err != nil {
		t.Fatal(err)
	}
	for pass := 0; pass < 2; pass++ {
		if err = s.BackfillSessionMetadata(ctx); err != nil {
			t.Fatal(err)
		}
	}
	dirty := must(s.Dirty(ctx))
	if len(dirty) != 1 || dirty[0].Uploaded != last || dirty[0].Gen != 1 {
		t.Fatalf("backfill = %+v", dirty)
	}
}

func TestManagedAndInfo(t *testing.T) {
	s := open(t)
	if err := s.Commit(ctx, key, step("/f", 10, true, "a")); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordManaged(ctx, key, "m1", store.StatusInProgress, "", ""); err != nil {
		t.Fatal(err)
	}
	row, err := s.GetSession(ctx, store.Ref{Engine: "claude", NativeID: "s"})
	if err != nil || row.ManagedID != "m1" || row.Status != store.StatusInProgress {
		t.Fatalf("row = %+v, %v", row, err)
	}
	// The next collection keeps it.
	if err = s.Commit(ctx, key, step("/f", 10, true)); err != nil {
		t.Fatal(err)
	}
	if row, _ = s.GetSession(ctx, store.Ref{Engine: "claude", NativeID: "s"}); row.ManagedID != "m1" {
		t.Fatalf("row = %+v", row)
	}

	info := store.MachineInfo{CLIs: []store.CLI{{CLI: "claude", Installed: true}}, Models: map[string]engine.Catalog{"claude": {Source: "builtin"}}}
	if err = s.SetInfo(ctx, info); err != nil {
		t.Fatal(err)
	}
	got, text, err := s.PendingInfo(ctx)
	if err != nil || text == "" || len(got.CLIs) != 1 {
		t.Fatalf("pending = %+v %q %v", got, text, err)
	}
	if err = s.InfoUploaded(ctx, text); err != nil {
		t.Fatal(err)
	}
	if err = s.SetInfo(ctx, info); err != nil {
		t.Fatal(err)
	}
	if _, text, _ = s.PendingInfo(ctx); text != "" {
		t.Fatal("the same report is pending again")
	}
	info.CLIs[0].Version = "2"
	if err = s.SetInfo(ctx, info); err != nil {
		t.Fatal(err)
	}
	if _, text, _ = s.PendingInfo(ctx); text == "" {
		t.Fatal("a changed report is not pending")
	}
}

func TestReadEventsTailAndCursor(t *testing.T) {
	s := open(t)
	if err := s.Commit(ctx, key, step("/f", 30, true, "a", "b", "c")); err != nil {
		t.Fatal(err)
	}
	ref := store.Ref{Engine: "claude", NativeID: "s"}
	tail, next, err := s.ReadEvents(ctx, ref, 0, 2)
	if err != nil || len(tail) != 2 || tail[0].Text != "b" || tail[1].Text != "c" {
		t.Fatalf("tail = %+v, %v", tail, err)
	}
	if rest, _, err := s.ReadEvents(ctx, ref, next, 0); err != nil || len(rest) != 0 {
		t.Fatalf("after the cursor = %+v, %v", rest, err)
	}
}

// A status stored by an earlier version reads as today's word.
func TestIdleStatusReadsAsDone(t *testing.T) {
	s := open(t)
	if err := s.Commit(ctx, key, step("/f", 10, true, "a")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE sessions SET status = 'idle'`); err != nil {
		t.Fatal(err)
	}
	row, err := s.GetSession(ctx, store.Ref{Engine: "claude", NativeID: "s"})
	if err != nil || row.Status != store.StatusCompleted {
		t.Fatalf("row = %+v, %v", row, err)
	}
	if rows := must(s.ListSessions(ctx, "", 10)); len(rows) != 1 || rows[0].Status != store.StatusCompleted {
		t.Fatalf("rows = %+v", rows)
	}
	if dirty := must(s.Dirty(ctx)); len(dirty) != 1 || dirty[0].Row.Status != store.StatusCompleted {
		t.Fatalf("dirty = %+v", dirty)
	}
}

// Search matches without case in titles, message text and tool output, and narrows by
// engine and by a directory tree.
func TestSearchSessions(t *testing.T) {
	s := open(t)
	login := step("/f", 10, true, "fix the login bug")
	login.Meta.CWD = "/work/app"
	if err := s.Commit(ctx, Key{"claude", "s1"}, login); err != nil {
		t.Fatal(err)
	}
	deploy := step("/g", 10, true, "unrelated")
	deploy.Meta.CWD, deploy.Meta.Title = "/other", "deploy"
	if err := s.Commit(ctx, Key{"codex", "s2"}, deploy); err != nil {
		t.Fatal(err)
	}
	deep := step("/h", 10, true, "hello")
	deep.Meta.CWD, deep.Meta.Title = "/work/app/sub", "deep"
	deep.Events = []store.Event{{Event: engine.Event{Type: "tool", Output: "FATAL: Postgres refused"}}}
	if err := s.Commit(ctx, Key{"claude", "s3"}, deep); err != nil {
		t.Fatal(err)
	}

	names := func(rows []store.Session) []string {
		out := []string{}
		for _, row := range rows {
			out = append(out, row.NativeID)
		}
		return out
	}
	if rows, err := s.SearchSessions(ctx, store.SearchOptions{Query: "login"}); err != nil || len(rows) != 1 || rows[0].NativeID != "s1" {
		t.Fatalf("text: %v, %v", names(rows), err)
	}
	if rows, err := s.SearchSessions(ctx, store.SearchOptions{Query: "POSTGRES"}); err != nil || len(rows) != 1 || rows[0].NativeID != "s3" {
		t.Fatalf("output: %v, %v", names(rows), err)
	}
	if rows, err := s.SearchSessions(ctx, store.SearchOptions{Query: "ploy"}); err != nil || len(rows) != 1 || rows[0].NativeID != "s2" {
		t.Fatalf("title: %v, %v", names(rows), err)
	}
	rows, err := s.SearchSessions(ctx, store.SearchOptions{Query: "e", Engine: "claude", CWD: "/work"})
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, name := range names(rows) {
		found[name] = true
	}
	if len(found) != 2 || !found["s1"] || !found["s3"] {
		t.Fatalf("filters: %v", names(rows))
	}
	if rows, err := s.SearchSessions(ctx, store.SearchOptions{Query: "e", Limit: 1}); err != nil || len(rows) != 1 {
		t.Fatalf("limit: %v, %v", names(rows), err)
	}
	if rows, err := s.SearchSessions(ctx, store.SearchOptions{Query: "nothing"}); err != nil || len(rows) != 0 {
		t.Fatalf("miss: %v, %v", names(rows), err)
	}
}

// A daemon and a CLI open the same upgraded state directory at once. Only one of them
// adds the new columns; the other must not fail with a duplicate column.
func TestConcurrentOpenMigratesOnce(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TABLE sessions (engine TEXT NOT NULL, native_id TEXT NOT NULL, path TEXT NOT NULL DEFAULT '')`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, err := Open(dir, "m")
			if err == nil {
				s.Close()
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

// Usage buckets events by the UTC hour, which is what a rate that changes by
// time of day needs, and keeps the range bounds in local time.
func TestUsageGroupsByHour(t *testing.T) {
	// Just after midnight local: in UTC this is usually the day before, which is
	// exactly why the hour must be the UTC one.
	at := time.Date(2026, 11, 1, 0, 30, 0, 0, time.Local)
	s := open(t)
	ev := store.Event{Event: engine.Event{Type: engine.TypeUsage, Time: at, Usage: &engine.TokenUsage{Model: "m", Input: 10}}}
	if err := s.Commit(ctx, key, Step{Path: "/f", Offset: 10, Updated: at, Size: 10, ModTime: at, Complete: true, Events: []store.Event{ev}}); err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.Local)
	rows, err := s.Usage(ctx, store.UsageOptions{From: from, To: from.AddDate(0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	want := at.Truncate(time.Hour).UTC()
	if len(rows) != 1 || !rows[0].Time.Equal(want) || rows[0].Input != 10 || rows[0].Calls != 1 {
		t.Fatalf("rows = %+v, want the hour starting %v", rows, want)
	}
	if rows, err = s.Usage(ctx, store.UsageOptions{From: from.AddDate(0, 0, 1)}); err != nil || len(rows) != 0 {
		t.Fatalf("next day = %+v, %v", rows, err)
	}
}

// A call whose prompt crosses the long-context threshold is grouped apart from
// the rest of its hour so the caller can price the whole call at the tier rate.
func TestUsageSplitsLongContextCalls(t *testing.T) {
	s := open(t)
	at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	commit := func(offset, prompt int64) {
		ev := store.Event{Event: engine.Event{Type: engine.TypeUsage, Time: at,
			Usage: &engine.TokenUsage{Model: "gpt-5.5", Input: prompt, Output: 10}}}
		ev.Offset = offset
		if err := s.Commit(ctx, key, Step{Path: "/f", Offset: offset, Updated: at, Size: 10, ModTime: at, Complete: true, Events: []store.Event{ev}}); err != nil {
			t.Fatal(err)
		}
	}
	commit(0, 272_000)  // at the threshold: base rate
	commit(10, 272_001) // one over: long-context rate
	rows, err := s.Usage(ctx, store.UsageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want the two buckets", rows)
	}
	base, over := rows[0], rows[1]
	if base.LongContext {
		base, over = over, base
	}
	if !over.LongContext || over.Input != 272_001 || over.Calls != 1 {
		t.Fatalf("over row = %+v", over)
	}
	if base.LongContext || base.Input != 272_000 || base.Calls != 1 {
		t.Fatalf("base row = %+v", base)
	}
}

// xAI's long-context rate starts at 200k prompt tokens, inclusive. A GPT call
// of that size stays on the base rate.
func TestUsageSplitsGrokLongContextAt200k(t *testing.T) {
	s := open(t)
	at := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	commit := func(offset int64, model string, prompt int64) {
		ev := store.Event{Event: engine.Event{Type: engine.TypeUsage, Time: at,
			Usage: &engine.TokenUsage{Model: model, Input: prompt, Output: 10}}}
		ev.Offset = offset
		if err := s.Commit(ctx, key, Step{Path: "/f", Offset: offset, Updated: at, Size: 10, ModTime: at, Complete: true, Events: []store.Event{ev}}); err != nil {
			t.Fatal(err)
		}
	}
	commit(0, "grok-4.7", 199_999)
	commit(10, "grok-4.7", 200_000)
	commit(20, "gpt-5.5", 200_001)
	rows, err := s.Usage(ctx, store.UsageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var under, atThreshold, gpt bool
	for _, row := range rows {
		switch {
		case row.Model == "grok-4.7" && row.Input == 199_999 && !row.LongContext:
			under = true
		case row.Model == "grok-4.7" && row.Input == 200_000 && row.LongContext:
			atThreshold = true
		case row.Model == "gpt-5.5" && row.Input == 200_001 && !row.LongContext:
			gpt = true
		}
	}
	if !under || !atThreshold || !gpt {
		t.Fatalf("rows = %+v", rows)
	}
}

// Usage of one session can be read alone, and Children adds the pieces stored
// under it, such as subagent transcripts and a usage sidecar.
func TestUsageFiltersBySession(t *testing.T) {
	s := open(t)
	at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	usage := func(input int64) store.Event {
		return store.Event{Event: engine.Event{Type: engine.TypeUsage, Time: at,
			Usage: &engine.TokenUsage{Model: "m", Input: input}}}
	}
	commit := func(key Key, parent string, offset int64, event store.Event) {
		event.Offset = offset
		if err := s.Commit(ctx, key, Step{Path: "/f", Offset: offset, Updated: at, Size: 10, ModTime: at,
			Complete: true, Meta: engine.SessionMeta{CWD: "/w"}, Parent: parent, Events: []store.Event{event}}); err != nil {
			t.Fatal(err)
		}
	}
	commit(Key{Engine: "claude", NativeID: "a"}, "", 0, usage(10))
	commit(Key{Engine: "claude", NativeID: "a/sub"}, "a", 0, usage(20))
	commit(Key{Engine: "claude", NativeID: "b"}, "", 0, usage(40))
	commit(Key{Engine: "agy", NativeID: "a"}, "", 0, usage(80))

	rows, err := s.Usage(ctx, store.UsageOptions{Engine: "claude", Session: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Input != 10 || rows[0].Calls != 1 {
		t.Fatalf("one session = %+v, want only its own call", rows)
	}
	rows, err = s.Usage(ctx, store.UsageOptions{Engine: "claude", Session: "a", Children: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Input != 30 || rows[0].Calls != 2 {
		t.Fatalf("with children = %+v, want the session and its piece", rows)
	}
}

// A call belongs to the session's workspace. A native project the CLI reported
// does not name the row, so every engine lands under the same workspace names.
func TestUsageProjectsByWorkspace(t *testing.T) {
	s := open(t)
	at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	commit := func(k Key, workspace, project string, input int64) {
		ev := store.Event{Event: engine.Event{Type: engine.TypeUsage, Time: at,
			Usage: &engine.TokenUsage{Model: "m", Input: input}}}
		err := s.Commit(ctx, k, Step{Path: "/f", Offset: 10, Updated: at, Size: 10, ModTime: at,
			Complete: true, Workspace: workspace, Meta: engine.SessionMeta{ProjectName: project},
			Events: []store.Event{ev}})
		if err != nil {
			t.Fatal(err)
		}
	}
	commit(Key{Engine: "claude", NativeID: "a"}, "senate", "codex-project", 10)
	commit(Key{Engine: "codex", NativeID: "b"}, "", "codex-project", 20)

	rows, err := s.Usage(ctx, store.UsageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want one per workspace", rows)
	}
	for _, row := range rows {
		switch row.Project {
		case "senate":
			if row.Input != 10 {
				t.Fatalf("senate row = %+v", row)
			}
		case "":
			if row.Input != 20 {
				t.Fatalf("unassigned row = %+v", row)
			}
		default:
			t.Fatalf("row = %+v, want the workspace name rather than the native project", row)
		}
	}
}

// A resumed or forked session copies earlier calls into its own file with the
// same usage id. Each call must be charged once, while events without an id are
// all real calls.
func TestUsageCountsRepeatedCallOnce(t *testing.T) {
	s := open(t)
	at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	usage := func(id string) store.Event {
		return store.Event{Event: engine.Event{Type: engine.TypeAssistant, Time: at, UsageID: id,
			Usage: &engine.TokenUsage{Model: "m", Input: 10, Output: 2}}}
	}
	commit := func(k Key, offset int64, event store.Event) {
		event.Offset = offset
		if err := s.Commit(ctx, k, Step{Path: "/f", Offset: offset, Updated: at, Size: 10, ModTime: at, Complete: true, Events: []store.Event{event}}); err != nil {
			t.Fatal(err)
		}
	}
	commit(Key{Engine: "claude", NativeID: "a"}, 0, usage("m1"))
	commit(Key{Engine: "claude", NativeID: "b"}, 0, usage("m1"))
	commit(Key{Engine: "claude", NativeID: "b"}, 10, usage(""))
	commit(Key{Engine: "claude", NativeID: "b"}, 20, usage(""))
	rows, err := s.Usage(ctx, store.UsageOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Calls != 3 || rows[0].Input != 30 || rows[0].Output != 6 {
		t.Fatalf("rows = %+v, want the repeated call once and both id-less calls", rows)
	}
}

func TestLastEventsReturnsTheNewestEventForEachKey(t *testing.T) {
	s := open(t)
	a := Key{Engine: "claude", NativeID: "a"}
	b := Key{Engine: "codex", NativeID: "b"}
	commit := func(k Key, offset int64, at time.Time) {
		if err := s.Commit(ctx, k, Step{
			Path: "/f", Offset: offset, Updated: at, Size: 10, ModTime: at, Complete: true,
			Events: []store.Event{{Offset: offset, Event: engine.Event{Type: engine.TypeUser, Text: "x", Time: at}}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	commit(a, 0, time.Unix(10, 0))
	commit(a, 10, time.Unix(20, 0))
	commit(b, 0, time.Unix(30, 0))

	// The same key can arrive twice from merged sources; it must not duplicate
	// the answer, and a key with no events simply stays absent.
	got, err := s.LastEvents(ctx, []Key{a, b, a, {Engine: "claude", NativeID: "missing"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !got[a].Equal(time.Unix(20, 0)) || !got[b].Equal(time.Unix(30, 0)) {
		t.Fatalf("last events = %v", got)
	}
}

// Child threads stay addressable/listed; Parent retains its separate fragment meaning.
func TestChildThreadMetadataRoundTrip(t *testing.T) {
	s := open(t)
	key := Key{Engine: "codex", NativeID: "child"}
	st := step("/rollout.jsonl", 50, true, "hello")
	st.Meta.ParentThreadID, st.Meta.AgentPath = "parent", "/root/worker"
	if err := s.Commit(ctx, key, st); err != nil {
		t.Fatal(err)
	}
	check := func(row store.Session) {
		t.Helper()
		if row.ParentThreadID != "parent" || row.AgentPath != "/root/worker" || row.Parent != "" {
			t.Fatalf("row = %+v", row)
		}
	}
	row, err := s.GetSession(ctx, store.Ref{Engine: key.Engine, NativeID: key.NativeID})
	if err != nil {
		t.Fatal(err)
	}
	check(row)
	listed, err := s.ListSessions(ctx, "", 0)
	if err != nil || len(listed) != 1 {
		t.Fatalf("listed = %+v, %v", listed, err)
	}
	check(listed[0])
	found, err := s.SearchSessions(ctx, store.SearchOptions{Query: "hello"})
	if err != nil || len(found) != 1 {
		t.Fatalf("search = %+v, %v", found, err)
	}
	check(found[0])
	dirty, err := s.Dirty(ctx)
	if err != nil || len(dirty) != 1 {
		t.Fatalf("dirty = %+v, %v", dirty, err)
	}
	check(dirty[0].Row)
	// Existing rows with no new JSON keys remain readable.
	st.Meta.ParentThreadID, st.Meta.AgentPath = "", ""
	st.Events = nil
	if err = s.Commit(ctx, key, st); err != nil {
		t.Fatal(err)
	}
	row, err = s.GetSession(ctx, store.Ref{Engine: key.Engine, NativeID: key.NativeID})
	if err != nil || row.ParentThreadID != "" || row.AgentPath != "" {
		t.Fatalf("old format = %+v, %v", row, err)
	}
}

// Native project membership is independent of the command's cwd and the
// oneagent workspace. Every reader and the upload queue must see moves/clears.
func TestProjectMetadataRoundTrip(t *testing.T) {
	s := open(t)
	key := Key{Engine: "codex", NativeID: "project-session"}
	st := step("/rollout.jsonl", 50, true, "hello")
	st.Meta.CWD = "/native/worktree"
	st.Meta.ParentThreadID, st.Meta.AgentPath = "parent", "/root/worker"
	st.Workspace, st.WorkspaceID = "manual workspace", "manual-id"
	for _, tc := range []struct{ name, id, title, path string }{
		{name: "legacy record without project keys"},
		{name: "native project", id: "codex-project-id", title: "原生项目", path: "/codex/project"},
		{name: "cleared project"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st.Meta.ProjectID, st.Meta.ProjectName, st.Meta.ProjectPath = tc.id, tc.title, tc.path
			st.Meta.IsWorktree = tc.id != ""
			if err := s.Commit(ctx, key, st); err != nil {
				t.Fatal(err)
			}
			st.Events = nil // Metadata changes must retain the original searchable event.
			check := func(row store.Session) {
				t.Helper()
				if row.ProjectID != tc.id || row.ProjectName != tc.title || row.ProjectPath != tc.path ||
					row.IsWorktree != st.Meta.IsWorktree || row.CWD != "/native/worktree" || row.Workspace != "manual workspace" || row.WorkspaceID != "manual-id" ||
					row.ParentThreadID != "parent" || row.AgentPath != "/root/worker" {
					t.Fatalf("project metadata changed unrelated session fields: %+v", row)
				}
			}
			row, err := s.GetSession(ctx, store.Ref{Engine: key.Engine, NativeID: key.NativeID})
			if err != nil {
				t.Fatal(err)
			}
			check(row)
			listed, err := s.ListSessions(ctx, "", 0)
			if err != nil || len(listed) != 1 {
				t.Fatalf("listed = %+v, %v", listed, err)
			}
			check(listed[0])
			found, err := s.SearchSessions(ctx, store.SearchOptions{Query: "hello"})
			if err != nil || len(found) != 1 {
				t.Fatalf("search = %+v, %v", found, err)
			}
			check(found[0])
			dirty, err := s.Dirty(ctx)
			if err != nil || len(dirty) != 1 {
				t.Fatalf("dirty = %+v, %v", dirty, err)
			}
			check(dirty[0].Row)
		})
	}
}

// A scan of a native file survives a restart, so a long session is not parsed
// from the beginning again every time the daemon starts.
func TestConversationMediaRoundTrip(t *testing.T) {
	s := open(t)
	const ref = "codex:thread"
	if _, _, found, err := s.LoadConversationMedia(ctx, ref); err != nil || found {
		t.Fatalf("empty store = found %t, %v", found, err)
	}
	text := map[[2]int64]string{{3, 0}: "![a](a.png)", {7, 2}: "![b](b.png)"}
	if err := s.SaveConversationMedia(ctx, ref, 42, text); err != nil {
		t.Fatal(err)
	}
	scanned, loaded, found, err := s.LoadConversationMedia(ctx, ref)
	if err != nil || !found || scanned != 42 || len(loaded) != 2 || loaded[[2]int64{7, 2}] != "![b](b.png)" {
		t.Fatalf("round trip = %d %+v %t %v", scanned, loaded, found, err)
	}
	text[[2]int64{9, 1}] = "![c](c.png)"
	if err = s.SaveConversationMedia(ctx, ref, 60, text); err != nil {
		t.Fatal(err)
	}
	if scanned, loaded, _, err = s.LoadConversationMedia(ctx, ref); err != nil || scanned != 60 || len(loaded) != 3 {
		t.Fatalf("replace = %d %+v %v", scanned, loaded, err)
	}
}

// A repeated publish of the same transcript must not report a change: the
// daemon uses that to skip an invalidation that would only wake itself.
func TestPublishConversationReportsWhetherItChanged(t *testing.T) {
	s := open(t)
	ref := store.Ref{Engine: "claude", NativeID: "s"}
	batch := []ConversationEvent{{
		Sources: []string{"w/run/1"},
		Event:   engine.Event{Type: engine.TypeUser, Text: "hi"},
	}}
	changed, err := s.PublishConversation(ctx, "claude:s", ref, CollectedPosition{}, batch)
	if err != nil || !changed {
		t.Fatalf("first publish: changed=%t err=%v", changed, err)
	}
	changed, err = s.PublishConversation(ctx, "claude:s", ref, CollectedPosition{}, batch)
	if err != nil || changed {
		t.Fatalf("unchanged republish: changed=%t err=%v", changed, err)
	}
	batch[0].Event.Text = "edited"
	changed, err = s.PublishConversation(ctx, "claude:s", ref, CollectedPosition{}, batch)
	if err != nil || !changed {
		t.Fatalf("edited republish: changed=%t err=%v", changed, err)
	}
}

func TestConversationWindowDoesNotWaitForWritePool(t *testing.T) {
	s := open(t)
	const id = "agy:session"
	ref := store.Ref{Engine: "agy", NativeID: "session"}
	if err := s.Commit(ctx, Key{Engine: ref.Engine, NativeID: ref.NativeID}, step("/f", 20, true, "hello")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO conversation_events (conversation, identity, event)
		VALUES (?, 'event', '{"type":"user","text":"hello","position":1}')`, id); err != nil {
		t.Fatal(err)
	}

	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	writer, err := s.db.BeginTx(readCtx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	for i := 1; i < s.db.Stats().MaxOpenConnections; i++ {
		conn, err := s.db.Conn(readCtx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
	}

	if _, err := s.GetSession(readCtx, ref); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ConversationRevision(readCtx, id); err != nil {
		t.Fatal(err)
	}
	head, err := s.ConversationHead(readCtx, id)
	if err != nil || head == 0 {
		t.Fatalf("head = %d, %v", head, err)
	}
	page, err := s.ConversationWindow(readCtx, id, 0, 200)
	if err != nil || len(page) != 1 || page[0].Cursor != head || page[0].Event.Text != "hello" {
		t.Fatalf("page = %+v, %v", page, err)
	}
}

func TestCommitBatchRollsBackEverySessionOnWriteFailure(t *testing.T) {
	s := open(t)
	batch := []SessionStep{
		{Key: Key{Engine: "agy", NativeID: "first"}, Step: step("/first", 20, true, "first")},
		{Key: Key{Engine: "agy", NativeID: "second"}, Step: step("/second", 30, true, "second")},
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER reject_test_batch BEFORE INSERT ON sessions
		WHEN new.native_id = 'second' BEGIN SELECT RAISE(ABORT, 'test write failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.CommitBatch(ctx, batch); err == nil {
		t.Fatal("expected the second session write to fail")
	}
	for _, item := range batch {
		if p, exists, err := s.ProgressOf(ctx, item.Key); err != nil || exists {
			t.Fatalf("failed batch left a checkpoint: %+v, %v, %v", p, exists, err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `DROP TRIGGER reject_test_batch`); err != nil {
		t.Fatal(err)
	}
	if err := s.CommitBatch(ctx, batch); err != nil {
		t.Fatal(err)
	}
	for _, item := range batch {
		ref := store.Ref{Engine: item.Key.Engine, NativeID: item.Key.NativeID}
		if events, _, err := s.CollectedEvents(ctx, ref); err != nil || len(events) != 1 ||
			events[0].Event.Text != item.Key.NativeID {
			t.Fatalf("retried batch = %+v, %v", events, err)
		}
	}
}

func TestConversationVersionChangesWhenEarlierPayloadIsRemoved(t *testing.T) {
	s := open(t)
	ref := store.Ref{Engine: "agy", NativeID: "mixed"}
	id := "agy:mixed"
	events := []ConversationEvent{
		{Sources: []string{"n/0/0/native"}, Event: engine.Event{Type: engine.TypeUser, Text: "native"}},
		{Sources: []string{"w/run/5"}, Event: engine.Event{Type: engine.TypeAssistant, Text: "worker"}},
	}
	if _, err := s.PublishConversation(ctx, id, ref, CollectedPosition{}, events); err != nil {
		t.Fatal(err)
	}
	before := must(s.ConversationVersion(ctx, id))
	if err := s.Exclude(ctx, Key{Engine: ref.Engine, NativeID: ref.NativeID}, Progress{}); err != nil {
		t.Fatal(err)
	}
	after := must(s.ConversationVersion(ctx, id))
	if after.Head != before.Head || after.Revision <= before.Revision {
		t.Fatalf("before = %+v, after = %+v", before, after)
	}
}

// A conversation stored before events carried identities still gets turn keys
// that do not move with the window's composition: the durable sequence names
// each row, so the same row reads back with the same identity in any window.
func TestConversationWindowGivesLegacyRowsADurableIdentity(t *testing.T) {
	s := open(t)
	insert := func(index int, text string) {
		t.Helper()
		payload, err := json.Marshal(engine.Event{Type: engine.TypeUser, Text: text})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.db.ExecContext(ctx, `INSERT INTO conversation_events (conversation, identity, event)
			VALUES (?, ?, ?)`, "claude:s", fmt.Sprintf("w/run/%d", index), string(payload)); err != nil {
			t.Fatal(err)
		}
	}
	insert(1, "one")
	insert(2, "two")

	full, err := s.ConversationWindow(ctx, "claude:s", 0, 0)
	if err != nil || len(full) != 2 {
		t.Fatalf("full window = %+v, %v", full, err)
	}
	if full[0].Event.MessageID == "" || full[1].Event.MessageID == "" ||
		full[0].Event.MessageID == full[1].Event.MessageID {
		t.Fatalf("legacy identities = %q, %q", full[0].Event.MessageID, full[1].Event.MessageID)
	}
	tail, err := s.ConversationWindow(ctx, "claude:s", 0, 1)
	if err != nil || len(tail) != 1 || tail[0].Event.MessageID != full[1].Event.MessageID {
		t.Fatalf("tail identity = %+v, want %q", tail, full[1].Event.MessageID)
	}
	// The identity is what CanonicalizeWindow turns into a stable turn key.
	window := []engine.Event{full[0].Event, full[1].Event}
	turns := engine.CanonicalizeWindow(window)
	if !strings.HasPrefix(turns[0].TurnID, "history_") || !strings.HasPrefix(turns[1].TurnID, "history_") {
		t.Fatalf("turn ids = %q, %q", turns[0].TurnID, turns[1].TurnID)
	}
}

// A feed reads only the sessions a bus notice named. A ref the list no longer
// shows is absent rather than an error.
func TestListSessionsRefs(t *testing.T) {
	s := open(t)
	for _, nativeID := range []string{"n1", "n2"} {
		batch := step("/f-"+nativeID, 20, true, nativeID)
		batch.Meta.Title = nativeID
		if err := s.Commit(ctx, Key{Engine: "claude", NativeID: nativeID}, batch); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := s.ListSessionsRefs(ctx, []store.Ref{
		{Engine: "claude", NativeID: "n2"},
		{Engine: "claude", NativeID: "gone"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].NativeID != "n2" {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestDelayedDelete409DoesNotRevertNewerOwnerRelease(t *testing.T) {
	s := open(t)
	if err := s.Commit(ctx, key, step("/f", 10, true, "one")); err != nil {
		t.Fatal(err)
	}
	if err := s.SetOwner(ctx, key.Engine, key.NativeID, "senate"); err != nil {
		t.Fatal(err)
	}
	out := must(s.Outbox(ctx))
	if len(out) != 1 || out[0].BeforeGeneration != 1 {
		t.Fatalf("outbox after SetOwner(senate) = %+v", out)
	}
	inFlightDel := out[0]

	// Release ownership while the gen-1 owner-only delete is in flight:
	// local advances to gen 2 and cancels the owner-only outbox delete.
	if err := s.SetOwner(ctx, key.Engine, key.NativeID, ""); err != nil {
		t.Fatal(err)
	}
	if outAfterRelease := must(s.Outbox(ctx)); len(outAfterRelease) != 0 {
		t.Fatalf("expected owner-only delete cancelled on release, got %+v", outAfterRelease)
	}
	if err := s.RebaseOutboxDelete(ctx, inFlightDel, 1, "senate", true); !errors.Is(err, ErrConversationChanged) {
		t.Fatalf("expected ErrConversationChanged for cancelled in-flight delete, got %v", err)
	}
	row, gen, err := s.GetSessionWithGen(ctx, store.Ref{Engine: key.Engine, NativeID: key.NativeID})
	if err != nil || row.Owner != "" || gen != 2 {
		t.Fatalf("delayed delete 409 reverted released owner: row=%+v gen=%d err=%v", row, gen, err)
	}
	if dirty := must(s.Dirty(ctx)); len(dirty) != 1 || dirty[0].Row.Owner != "" {
		t.Fatalf("delayed delete 409 cleared dirty state: %+v", dirty)
	}

	// Even if a pre-upgrade DB still had a lagging non-owner outbox row
	// (outbox.source_generation=1 while sessions.source_generation=2),
	// RebaseOutboxDelete must realign it without reverting owner or clearing row_dirty.
	res, err := s.db.ExecContext(ctx, `INSERT INTO outbox (kind, engine, native_id, source_generation, owner_only) VALUES ('delete', ?, ?, 1, 0)`, key.Engine, key.NativeID)
	if err != nil {
		t.Fatal(err)
	}
	lagID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	lagDel := Delete{ID: lagID, Key: key, BeforeGeneration: 1}
	if err := s.RebaseOutboxDelete(ctx, lagDel, 3, "senate", true); !errors.Is(err, ErrConversationChanged) {
		t.Fatalf("expected ErrConversationChanged for lagging outbox row, got %v", err)
	}
	row, gen, err = s.GetSessionWithGen(ctx, store.Ref{Engine: key.Engine, NativeID: key.NativeID})
	if err != nil || row.Owner != "" || gen != 2 {
		t.Fatalf("lagging outbox 409 reverted released owner: row=%+v gen=%d err=%v", row, gen, err)
	}
	if dirty := must(s.Dirty(ctx)); len(dirty) != 1 || dirty[0].Row.Owner != "" {
		t.Fatalf("lagging outbox 409 cleared dirty state: %+v", dirty)
	}
	outAfter := must(s.Outbox(ctx))
	if len(outAfter) != 1 || outAfter[0].BeforeGeneration != 2 {
		t.Fatalf("expected lagging outbox row aligned to gen 2, got %+v", outAfter)
	}
}

func TestOutboxExplicitReplaceAndExcludeNeverCancelledByOwnerReleaseOrMigration(t *testing.T) {
	// 1. Legacy migration must preserve an explicit Replace queued while owned.
	dir := t.TempDir()
	s1, err := Open(dir, "m")
	if err != nil {
		t.Fatal(err)
	}
	if err := s1.Commit(ctx, key, step("/f", 10, true, "one")); err != nil {
		s1.Close()
		t.Fatal(err)
	}
	if err := s1.SetOwner(ctx, key.Engine, key.NativeID, "senate"); err != nil {
		s1.Close()
		t.Fatal(err)
	}
	if err := s1.Replace(ctx, key); err != nil {
		s1.Close()
		t.Fatal(err)
	}
	// Simulate upgrading from Round 34 (owner_only col present, no migration marker).
	if _, err := s1.db.ExecContext(ctx, `DELETE FROM result_outbox WHERE kind LIKE 'outbox-owner-only-%'`); err != nil {
		s1.Close()
		t.Fatal(err)
	}
	s1.Close()

	s2, err := Open(dir, "m")
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	// RebaseOutboxDelete on same-gen remote release must adopt empty owner AND keep the explicit Replace delete.
	outBefore := must(s2.Outbox(ctx))
	if len(outBefore) != 1 {
		t.Fatalf("expected 1 replace delete in outbox after migration, got %+v", outBefore)
	}
	if err := s2.RebaseOutboxDelete(ctx, outBefore[0], outBefore[0].BeforeGeneration, "", true); err != nil {
		t.Fatalf("RebaseOutboxDelete on explicit Replace: %v", err)
	}
	row, gen, err := s2.GetSessionWithGen(ctx, store.Ref{Engine: key.Engine, NativeID: key.NativeID})
	if err != nil || row.Owner != "" || gen != outBefore[0].BeforeGeneration+1 {
		t.Fatalf("expected adopted empty owner at nextGen=%d, got row=%+v gen=%d err=%v", outBefore[0].BeforeGeneration+1, row, gen, err)
	}
	outRebased := must(s2.Outbox(ctx))
	if len(outRebased) != 1 || outRebased[0].BeforeGeneration != gen {
		t.Fatalf("explicit Replace delete was wrongly dropped on released-owner 409: %+v", outRebased)
	}

	// 2. Releasing ownership after Replace must keep the explicit Replace delete in outbox.
	k2 := Key{Engine: "claude", NativeID: "replace-then-release"}
	if err := s2.Commit(ctx, k2, step("/f2", 10, true, "one")); err != nil {
		t.Fatal(err)
	}
	if err := s2.SetOwner(ctx, k2.Engine, k2.NativeID, "senate"); err != nil {
		t.Fatal(err)
	}
	if err := s2.Replace(ctx, k2); err != nil {
		t.Fatal(err)
	}
	if err := s2.SetOwner(ctx, k2.Engine, k2.NativeID, ""); err != nil {
		t.Fatal(err)
	}
	foundK2 := false
	for _, d := range must(s2.Outbox(ctx)) {
		if d.Key == k2 {
			foundK2 = true
		}
	}
	if !foundK2 {
		t.Fatalf("explicit Replace delete cancelled by SetOwner(\"\"): %+v", must(s2.Outbox(ctx)))
	}

	// 3. Exclude on an uncollected placeholder session with SetOwner("senate") must clear owner_only.
	k3 := Key{Engine: "claude", NativeID: "placeholder-exclude"}
	if err := s2.SetOwner(ctx, k3.Engine, k3.NativeID, "senate"); err != nil {
		t.Fatal(err)
	}
	if err := s2.Exclude(ctx, k3, Progress{Path: "/f3"}); err != nil {
		t.Fatal(err)
	}
	if err := s2.SetOwner(ctx, k3.Engine, k3.NativeID, ""); err != nil {
		t.Fatal(err)
	}
	foundK3 := false
	for _, d := range must(s2.Outbox(ctx)) {
		if d.Key == k3 {
			foundK3 = true
		}
	}
	if !foundK3 {
		t.Fatalf("placeholder Exclude delete cancelled by SetOwner(\"\"): %+v", must(s2.Outbox(ctx)))
	}
}

type blockingCompletionLinkSink struct {
	onLink func(store.CompletionLinks) error
}

func (b blockingCompletionLinkSink) LinkCompletionEvents(_ context.Context, links store.CompletionLinks) error {
	return b.onLink(links)
}

func TestUploadCompletionLinksAckDoesNotSwallowConcurrentRebind(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	k := Key{Engine: "codex", NativeID: "r67-rebind-ack"}
	ref := store.Ref{Machine: "mac", Engine: k.Engine, NativeID: k.NativeID}
	uploadRef := ref.String()
	now := time.Now().UTC().Truncate(time.Second)
	if err := s.Commit(ctx, k, Step{
		Path: "/rollout.jsonl", Offset: 100, Complete: true, Updated: now,
		Meta:   engine.SessionMeta{CWD: "/repo"},
		Events: []store.Event{{Offset: 100, Index: 0, Event: engine.Event{Time: now, Type: engine.TypeAssistant, Text: "reply"}}},
	}); err != nil {
		t.Fatal(err)
	}
	dirty, err := s.Dirty(ctx)
	if err != nil || len(dirty) != 1 {
		t.Fatalf("expected 1 dirty session, got %d err=%v", len(dirty), err)
	}
	tip, err := s.CollectedPosition(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Uploaded(ctx, dirty[0], tip.Tip, true); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []store.TurnCompletion{
		{Session: "convA", TurnID: "turn_r67_a_000001", Status: "completed", Title: "A", Machine: "mac", FinishedAt: now},
		{Session: "convB", TurnID: "turn_r67_b_000002", Status: "completed", Title: "B", Machine: "mac", FinishedAt: now},
	} {
		if err := s.SaveCompletion(ctx, tc, uploadRef); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE turn_completions SET uploaded=1 WHERE upload_ref=?`, uploadRef); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PublishConversation(ctx, "convA", ref, tip, []ConversationEvent{{
		Sources:    []string{"w/convA/1", "n/100/0/a"},
		Event:      engine.Event{Time: now, Turn: 1, TurnID: "turn_r67_a_000001", Type: engine.TypeAssistant, Text: "reply"},
		NativeLink: &store.CompletionLink{Offset: 100, Index: 0, TurnID: "turn_r67_a_000001", Turn: 1},
	}}); err != nil {
		t.Fatal(err)
	}
	var delivered []string
	sink := blockingCompletionLinkSink{
		onLink: func(batch store.CompletionLinks) error {
			for _, it := range batch.Items {
				delivered = append(delivered, it.TurnID)
				if it.TurnID == "turn_r67_a_000001" {
					// Concurrent rebind to convB while A's link upload is in-flight
					// (before UploadCompletionLinks runs its ack UPDATE).
					if _, err := s.PublishConversation(ctx, "convB", ref, tip, []ConversationEvent{{
						Sources:    []string{"w/convB/1", "n/100/0/a"},
						Event:      engine.Event{Time: now, Turn: 1, TurnID: "turn_r67_b_000002", Type: engine.TypeAssistant, Text: "reply"},
						NativeLink: &store.CompletionLink{Offset: 100, Index: 0, TurnID: "turn_r67_b_000002", Turn: 1},
					}}); err != nil {
						return err
					}
				}
			}
			return nil
		},
	}
	if err := s.UploadCompletionLinks(ctx, sink); err != nil {
		t.Fatalf("UploadCompletionLinks: %v", err)
	}
	if len(delivered) != 2 || delivered[0] != "turn_r67_a_000001" || delivered[1] != "turn_r67_b_000002" {
		t.Fatalf("concurrent rebind link was swallowed by stale ack: delivered=%v", delivered)
	}
}
