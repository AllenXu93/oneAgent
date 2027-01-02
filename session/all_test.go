//go:build darwin || linux

package session

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/pkg/workspace"
	"github.com/AllenXu93/oneAgent/store"
)

// TestResolverIsReusedUntilTheRegistryChanges: resolving a directory's
// workspace can run git, so a list that runs every few seconds keeps the
// resolver, and a changed registry must get a fresh one.
func TestResolverIsReusedUntilTheRegistryChanges(t *testing.T) {
	dir := t.TempDir()
	m := &Manager{}
	first, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	r1 := m.resolverFor(first)
	if r2 := m.resolverFor(first); r2 != r1 {
		t.Fatal("an unchanged registry built a new resolver")
	}

	if _, err := first.Create("proj", dir); err != nil {
		t.Fatal(err)
	}
	changed, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if r3 := m.resolverFor(changed); r3 == r1 {
		t.Fatal("a new workspace kept the stale resolver cache")
	}
}

// A managed session lives in this machine's state directory even when its record
// was written under an older machine name. Treating it as another machine's
// session made a reader without a shared database open it and fail.
func TestListMergedTreatsManagedSessionsAsLocal(t *testing.T) {
	m, err := NewManager(Options{
		StateDir: filepath.Join(t.TempDir(), "state"),
		Config:   config.Config{Machine: "mac"},
	})
	if err != nil {
		t.Fatal(err)
	}
	stale := Session{
		Machine: "old-host", Origin: originManaged, Engine: "claude", CWD: "/work",
		Status: StatusInProgress, Phase: PhaseStarting,
	}
	if err = createSession(m.root, &stale); err != nil {
		t.Fatal(err)
	}
	got, _, err := m.ListMerged(context.Background(), memstore.New(), ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Machine != "mac" {
		t.Fatalf("rows = %+v, want one row on mac", got)
	}
}

// A native session that oneagent runs is one row, with the managed ID and live status.
func TestListMergedJoinsManagedAndCollected(t *testing.T) {
	dir, err := os.MkdirTemp("", "oa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	m, err := NewManager(Options{StateDir: filepath.Join(dir, "state")})
	if err != nil {
		t.Fatal(err)
	}
	managed := Session{Machine: "m", Origin: originManaged, Name: "job", Engine: "claude", CWD: "/work", NativeID: "n1", Status: StatusCompleted, SessionSettings: SessionSettings{Model: "haiku"}}
	if err = createSession(m.root, &managed); err != nil {
		t.Fatal(err)
	}
	starting := Session{Machine: "m", Origin: originManaged, Name: "new", Engine: "claude", CWD: "/work", Status: StatusInProgress, Phase: PhaseStarting}
	if err = createSession(m.root, &starting); err != nil {
		t.Fatal(err)
	}
	db := memstore.New()
	now := time.Now().UTC()
	rows := []store.Session{
		{Ref: store.Ref{Machine: "m", Engine: "claude", NativeID: "n1"}, CWD: "/work", Title: "native title", Updated: now.Add(-time.Hour), State: engine.StateFailed, Model: "claude-haiku"},
		{Ref: store.Ref{Machine: "m", Engine: "claude", NativeID: "n2"}, CWD: "/other", Updated: now.Add(-2 * time.Hour), State: engine.StateFailed},
	}
	for _, row := range rows {
		if err = db.WriteBatch(context.Background(), row, nil); err != nil {
			t.Fatal(err)
		}
	}
	got, _, err := m.ListMerged(context.Background(), db, ListOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("rows = %+v", got)
	}
	by := map[string]store.Session{}
	for _, row := range got {
		by[row.NativeID+"/"+row.ManagedID] = row
	}
	// The managed setting wins over the name the file last reported: that name is
	// whatever the CLI resolved the alias to, and it can change between calls.
	if row := by["n1/"+managed.ID]; row.Status != StatusCompleted || row.Model != "haiku" || row.Title != "job" {
		t.Fatalf("merged row = %+v", row)
	}
	if row := by["n2/"]; row.Status != store.StatusFailed {
		t.Fatalf("collected row = %+v", row)
	}
	if row := by["/"+starting.ID]; row.Status != StatusInProgress || row.Title != "new" {
		t.Fatalf("managed-only row = %+v", row)
	}
	if got, _, err = m.ListMerged(context.Background(), db, ListOptions{Limit: 1}); err != nil || len(got) != 1 {
		t.Fatalf("limited = %+v, %v", got, err)
	}
}

// TestListMergedKeepsTheNativeTitle: an adopted session keeps the title the
// native transcript carries, not the prompt that adopted it. Otherwise the row
// is renamed by the first message the desktop sends into it.
func TestListMergedKeepsTheNativeTitle(t *testing.T) {
	dir, err := os.MkdirTemp("", "oa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	m, err := NewManager(Options{StateDir: filepath.Join(dir, "state")})
	if err != nil {
		t.Fatal(err)
	}
	managed := Session{
		Machine: "m", Origin: originManaged, Engine: "claude", CWD: "/work",
		NativeID: "n1", Title: "the prompt that adopted it", Status: StatusCompleted,
	}
	if err = createSession(m.root, &managed); err != nil {
		t.Fatal(err)
	}
	db := memstore.New()
	row := store.Session{
		Ref:     store.Ref{Machine: "m", Engine: "claude", NativeID: "n1"},
		CWD:     "/work",
		Title:   "native conversation",
		Updated: time.Now().UTC(),
	}
	if err = db.WriteBatch(context.Background(), row, nil); err != nil {
		t.Fatal(err)
	}
	got, _, err := m.ListMerged(context.Background(), db, ListOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Title != "native conversation" {
		t.Fatalf("rows = %+v, want the native title", got)
	}
}

// Active is what runs or waits for an answer. A conversation abandoned long ago is
// incomplete too, but it is not active.
func TestActiveLeavesOutAbandonedSessions(t *testing.T) {
	dir, err := os.MkdirTemp("", "oa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	m, err := NewManager(Options{StateDir: filepath.Join(dir, "state")})
	if err != nil {
		t.Fatal(err)
	}
	db := memstore.New()
	now := time.Now().UTC()
	stale := now.Add(-2 * store.ActiveWindow)
	for native, row := range map[string]store.Session{
		"working":   {Updated: now, State: engine.StateOpen},
		"asking":    {Updated: stale, State: engine.StateAsking},
		"abandoned": {Updated: stale, State: engine.StateOpen},
		"finished":  {Updated: now, State: engine.StateDone},
	} {
		row.Ref = store.Ref{Machine: "m", Engine: "claude", NativeID: native}
		if err = db.WriteBatch(context.Background(), row, nil); err != nil {
			t.Fatal(err)
		}
	}
	rows, total, err := m.ListMerged(context.Background(), db, ListOptions{Active: true})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, row := range rows {
		got[row.NativeID] = true
	}
	if total != 2 || !got["working"] || !got["asking"] {
		t.Fatalf("active = %+v, total %d", rows, total)
	}
}

// The reason belongs to the status, so a live status replaces both.
func TestMergeDropsTheCollectedReason(t *testing.T) {
	collected := store.Session{
		Ref: store.Ref{Machine: "m", Engine: "claude", NativeID: "n1"}, Status: store.StatusIncomplete, IncompleteReason: "interrupted",
	}
	got := mergeManaged([]store.Session{collected}, []Session{{ID: "x", Engine: "claude", NativeID: "n1", Status: StatusCompleted}}, "")
	if len(got) != 1 || got[0].Status != StatusCompleted || got[0].IncompleteReason != "" {
		t.Fatalf("merged = %+v", got)
	}
}

// A session saved by an earlier version says "idle" where it now says "completed".
func TestIdleStatusReadsAsCompleted(t *testing.T) {
	dir, err := os.MkdirTemp("", "oa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	m, err := NewManager(Options{StateDir: filepath.Join(dir, "state")})
	if err != nil {
		t.Fatal(err)
	}
	old := Session{Machine: "m", Origin: originManaged, Engine: "claude", CWD: "/work", NativeID: "n1", Status: StatusCompleted}
	if err = createSession(m.root, &old); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(m.root, old.ID, "metadata.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.Replace(data, []byte(`"status": "completed"`), []byte(`"status": "idle"`), 1)
	if !bytes.Contains(data, []byte(`"idle"`)) {
		t.Fatalf("metadata = %s", data)
	}
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if got, err := m.Get(ctx, old.ID); err != nil || got.Status != StatusCompleted {
		t.Fatalf("get: %+v, %v", got, err)
	}
	if list, err := m.List(ctx, ListOptions{}); err != nil || len(list) != 1 || list[0].Status != StatusCompleted {
		t.Fatalf("list: %+v, %v", list, err)
	}
	if read, err := m.Read(ctx, ReadParams{ID: old.ID}); err != nil || read.Status != StatusCompleted {
		t.Fatalf("read: %+v, %v", read, err)
	}
	all, _, err := m.ListMerged(ctx, memstore.New(), ListOptions{Limit: 10})
	if err != nil || len(all) != 1 || all[0].Status != StatusCompleted {
		t.Fatalf("list --all: %+v, %v", all, err)
	}
}

// ListMerged keeps one engine and one directory tree, judged by the CWD each row records.
// Archiving hides a session from the normal lists; asking for archived ones brings it
// back, whether it is managed or collected.
func TestListMergedHidesArchived(t *testing.T) {
	dir, err := os.MkdirTemp("", "oa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	m, err := NewManager(Options{StateDir: filepath.Join(dir, "state")})
	if err != nil {
		t.Fatal(err)
	}
	shown := Session{Machine: "m", Origin: originManaged, Engine: "claude", CWD: "/work", NativeID: "n1", Status: StatusCompleted}
	if err = createSession(m.root, &shown); err != nil {
		t.Fatal(err)
	}
	put := Session{Machine: "m", Origin: originManaged, Engine: "claude", CWD: "/work", NativeID: "n2", Status: StatusCompleted, Archived: true}
	if err = createSession(m.root, &put); err != nil {
		t.Fatal(err)
	}
	db := memstore.New()
	collected := store.Session{
		Ref: store.Ref{Machine: "m", Engine: "claude", NativeID: "n3"}, CWD: "/work",
		Status: store.StatusCompleted, Archived: true, Updated: time.Now().UTC(),
	}
	if err = db.WriteBatch(context.Background(), collected, nil); err != nil {
		t.Fatal(err)
	}

	rows, _, err := m.ListMerged(context.Background(), db, ListOptions{Limit: 10})
	if err != nil || len(rows) != 1 || rows[0].NativeID != "n1" {
		t.Fatalf("list: %+v, %v", rows, err)
	}
	rows, _, err = m.ListMerged(context.Background(), db, ListOptions{Limit: 10, Archived: true})
	if err != nil || len(rows) != 2 {
		t.Fatalf("list --archived: %+v, %v", rows, err)
	}
}

func TestListMergedFiltersOnEngineAndDirectory(t *testing.T) {
	dir, err := os.MkdirTemp("", "oa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	m, err := NewManager(Options{StateDir: filepath.Join(dir, "state")})
	if err != nil {
		t.Fatal(err)
	}
	managed := []Session{
		{Machine: "m", Origin: originManaged, Name: "a", Engine: "claude", CWD: "/work/a", Status: StatusCompleted},
		{Machine: "m", Origin: originManaged, Name: "b", Engine: "codex", CWD: "/work/b", Status: StatusCompleted},
		{Machine: "m", Origin: originManaged, Name: "c", Engine: "claude", CWD: "/other", Status: StatusCompleted},
	}
	for i := range managed {
		if err = createSession(m.root, &managed[i]); err != nil {
			t.Fatal(err)
		}
	}
	db := memstore.New()
	collected := store.Session{
		Ref: store.Ref{Machine: "m", Engine: "claude", NativeID: "n1"}, CWD: "/work/deep", Title: "d",
		Updated: time.Now().UTC(), State: engine.StateDone,
	}
	if err = db.WriteBatch(context.Background(), collected, nil); err != nil {
		t.Fatal(err)
	}
	rows, total, err := m.ListMerged(context.Background(), db, ListOptions{Engine: "claude", CWD: "/work"})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(rows) != 2 {
		t.Fatalf("rows = %+v, total = %d", rows, total)
	}
	titles := []string{rows[0].Title, rows[1].Title}
	slices.Sort(titles)
	if titles[0] != "a" || titles[1] != "d" {
		t.Fatalf("titles = %v", titles)
	}
	if rows, _, err = m.ListMerged(context.Background(), db, ListOptions{Managed: true, CWD: "/work"}); err != nil || len(rows) != 2 {
		t.Fatalf("managed rows = %+v, %v", rows, err)
	}
}

func TestMergedBusyAttemptKeepsNativeConversationActive(t *testing.T) {
	now := time.Now()
	native := store.Session{
		Ref:   store.Ref{Engine: "codex", NativeID: "thread"},
		State: engine.StateOpen, Updated: now.Add(-time.Second),
	}
	run := Session{
		ID: "managed", Engine: "codex", NativeID: "thread",
		Status: StatusIncomplete, IncompleteReason: store.ReasonBusy, Updated: now,
	}
	rows := mergeManaged([]store.Session{native}, []Session{run}, "")
	if len(rows) != 1 || !rows[0].IsActive() || rows[0].Status != StatusInProgress {
		t.Fatalf("live native session disappeared from the active list: %+v", rows)
	}
	native.Updated = now.Add(-2 * store.ActiveWindow)
	rows = mergeManaged([]store.Session{native}, []Session{run}, "")
	if rows[0].IsActive() || rows[0].IncompleteReason != store.ReasonBusy {
		t.Fatalf("stale native session was treated as active: %+v", rows)
	}
}

// A feed that learned from the bus which conversations changed reads only
// those; a managed session it did not name must not be appended back in.
func TestListMergedReadsOnlyNamedRefs(t *testing.T) {
	dir, err := os.MkdirTemp("", "oa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	m, err := NewManager(Options{StateDir: filepath.Join(dir, "state")})
	if err != nil {
		t.Fatal(err)
	}
	managed := Session{Machine: "m", Origin: originManaged, Engine: "claude", CWD: "/work", NativeID: "n1", Status: StatusCompleted}
	if err = createSession(m.root, &managed); err != nil {
		t.Fatal(err)
	}
	db := memstore.New()
	for _, nativeID := range []string{"n1", "n2"} {
		row := store.Session{
			Ref: store.Ref{Machine: "m", Engine: "claude", NativeID: nativeID}, CWD: "/work",
			Updated: time.Now().UTC(),
		}
		if err = db.WriteBatch(context.Background(), row, nil); err != nil {
			t.Fatal(err)
		}
	}
	rows, _, err := m.ListMerged(context.Background(), db, ListOptions{
		IncludeArchived: true,
		Refs:            []store.Ref{{Engine: "claude", NativeID: "n2"}},
	})
	if err != nil || len(rows) != 1 || rows[0].NativeID != "n2" {
		t.Fatalf("scoped list = %+v, %v", rows, err)
	}
}

func TestListActionWaitLifecycle(t *testing.T) {
	root := t.TempDir()
	s := Session{Status: StatusInProgress, Active: &ActiveTurn{ID: "current"}}
	if err := createSession(root, &s); err != nil {
		t.Fatal(err)
	}
	log, err := os.CreateTemp(root, "log")
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	w := worker{root: root, id: s.ID, log: log, turnID: "current", stderr: os.Stderr}
	check := func(reason string) {
		t.Helper()
		got, err := readSession(root, s.ID)
		if err != nil {
			t.Fatal(err)
		}
		row := rowOf(got, "local")
		if row.Status != store.StatusInProgress || !row.IsActive() || row.IncompleteReason != reason || got.IncompleteReason != "" {
			t.Fatalf("status %q reason %q want %q", row.Status, row.IncompleteReason, reason)
		}
	}
	ask := engine.Event{Type: engine.TypeNotice, Kind: engine.ActionRequested, CallID: "q", Input: []byte(`{"id":"q","kind":"input"}`)}
	approve := engine.Event{Type: engine.TypeNotice, Kind: engine.ActionRequested, CallID: "x", Input: []byte(`{"id":"x","kind":"command","command":"private"}`)}
	w.parsedEvent(ask)
	check(store.ReasonInputRequired)
	w.parsedEvent(approve)
	check(store.ReasonApprovalRequired)
	w.turnID = "stale"
	w.parsedEvent(engine.Event{Type: engine.TypeNotice, Kind: engine.ActionResolved, CallID: "x"})
	check(store.ReasonApprovalRequired)
	w.turnID = "current"
	w.parsedEvent(engine.Event{Type: engine.TypeNotice, Kind: engine.ActionResolved, CallID: "x"})
	check(store.ReasonInputRequired)
	w.parsedEvent(engine.Event{Type: engine.TypeNotice, Kind: engine.ActionResolved, CallID: "q"})
	check("")
	approve.Imported = true
	w.parsedEvent(approve)
	check("")
}
