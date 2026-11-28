//go:build darwin || linux

package daemon

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
	"github.com/fsnotify/fsnotify"
	"github.com/klauspost/compress/zstd"
)

func startCollectorWatch(t *testing.T, d *daemon) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	ready, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		newCollectorWatch(d).run(ctx, ready, time.Hour)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	select {
	case <-ready:
		return ctx
	case <-ctx.Done():
		t.Fatal("initial collection did not finish")
		return ctx
	}
}

func TestCollectorWatchAvoidsHomeAncestorOnMac(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("kqueue watches the children of registered directories on macOS")
	}
	home := filepath.Join(t.TempDir(), "home")
	sessions := filepath.Join(home, "sessions")
	if err := os.MkdirAll(sessions, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	watch, err := fsnotify.NewWatcher()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = watch.Close() })
	collector := &collectorWatch{file: watch}
	for _, path := range []string{home, filepath.Dir(home), filepath.Join(home, "missing", "sessions"), sessions} {
		if err := collector.addAncestor(path); err != nil {
			t.Fatal(err)
		}
	}
	if got := watch.WatchList(); !slices.Equal(got, []string{sessions}) {
		t.Fatalf("watch paths = %v, want only %s", got, sessions)
	}
}

type pauseDiscovery struct {
	engine.SessionFiles
	captured chan struct{}
	resume   <-chan struct{}
}

func (d *pauseDiscovery) Discover(path string) ([]engine.SessionFile, error) {
	files, err := d.SessionFiles.Discover(path)
	if d.captured != nil {
		close(d.captured)
		d.captured = nil
		<-d.resume
	}
	return files, err
}

type countDiscovery struct {
	engine.SessionFiles
	calls int
}

func (d *countDiscovery) Discover(path string) ([]engine.SessionFile, error) {
	d.calls++
	return d.SessionFiles.Discover(path)
}

// The one-minute fallback re-stats files discovery already found. It must not
// walk the roots or read driver metadata again, which is the cost that made a
// full alignment every minute unnecessary.
func TestCollectorStatPassReadsKnownFilesWithoutDiscovery(t *testing.T) {
	a := newMachine(t, nil, "watch")
	path := a.writeClaude("known", claudeLine("/work", "first"))
	watcher := newCollectorWatch(a.d)
	var counted *countDiscovery
	for i := range watcher.roots {
		if watcher.roots[i].Engine == "claude" {
			counted = &countDiscovery{SessionFiles: watcher.roots[i].Files}
			watcher.roots[i].Files = counted
		}
	}
	ctx := context.Background()
	if err := watcher.sync(ctx, nil, true); err != nil {
		t.Fatal(err)
	}
	if counted == nil || counted.calls == 0 {
		t.Fatal("initial alignment did not discover")
	}
	calls := counted.calls
	appendTo(t, path, claudeLine("/work", "second"))
	if err := watcher.stat(ctx); err != nil {
		t.Fatal(err)
	}
	if counted.calls != calls {
		t.Fatalf("stat pass rediscovered files: %d -> %d", calls, counted.calls)
	}
	if got := eventTexts(t, a.d.db, localRef("known")); !slices.Equal(got, []string{"first", "second"}) {
		t.Fatalf("stat pass history = %q", got)
	}
}

func TestCollectorWatchProcessesEventsDuringInitialDiscovery(t *testing.T) {
	a := newMachine(t, nil, "watch")
	a.writeClaude("existing", claudeLine("/work", "before"))
	watch := newCollectorWatch(a.d)
	captured, resume := make(chan struct{}), make(chan struct{})
	for i := range watch.roots {
		root := &watch.roots[i]
		if root.Engine == "claude" {
			root.Files = &pauseDiscovery{SessionFiles: root.Files, captured: captured, resume: resume}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	ready, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		watch.run(ctx, ready, time.Hour)
	}()
	var released bool
	defer func() {
		if !released {
			close(resume)
		}
		cancel()
		<-done
	}()
	select {
	case <-captured:
	case <-ctx.Done():
		t.Fatal("initial discovery did not reach Claude")
	}
	a.writeClaude("during", claudeLine("/work", "during startup"))
	close(resume)
	released = true
	waitFor(t, ctx, "a file created after the initial discovery snapshot", func() bool {
		return slices.Equal(eventTexts(t, a.d.db, localRef("during")), []string{"during startup"})
	})
}

func TestCollectorWatchUpgradesAgyHistoryToFullTranscript(t *testing.T) {
	a := newMachine(t, nil, "watch")
	root := a.cfg.Collect.Dirs["agy"]
	dir := filepath.Join(root, "brain", "agy-1", ".system_generated", "logs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const first = `{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","content":"question"}` + "\n"
	reply := func(step int, body string) string {
		return fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":%q}`+"\n", step, body)
	}
	const preview = "head\n<truncated 7360 bytes>\ntail"
	full := "head\n" + strings.Repeat("a ", 3680) + "\ntail"
	write(filepath.Join(root, "history.jsonl"), `{"conversationId":"agy-1","workspace":"/work"}`+"\n")
	write(filepath.Join(dir, "transcript.jsonl"), first+reply(2, preview))
	ctx := startCollectorWatch(t, a.d)
	ref := store.Ref{Engine: "agy", NativeID: "agy-1"}
	if got := eventTexts(t, a.d.db, ref); !slices.Equal(got, []string{"question", preview}) {
		t.Fatal("the compact transcript should load when it is the only source")
	}

	path := filepath.Join(dir, "transcript_full.jsonl")
	write(path, first+reply(2, full))
	waitFor(t, ctx, "the full reply to replace the truncated history", func() bool {
		return slices.Equal(eventTexts(t, a.d.db, ref), []string{"question", full})
	})
	write(path, first+reply(2, full)+reply(3, "later reply"))
	waitFor(t, ctx, "later replies from the full transcript", func() bool {
		return slices.Equal(eventTexts(t, a.d.db, ref), []string{"question", full, "later reply"})
	})
}

func TestCollectorWatchDiscoversNewRootsAndCompletesPartialRecords(t *testing.T) {
	a := newMachine(t, nil, "watch")
	a.writeClaude("seed", claudeLine("/work", "initial"))
	ctx := startCollectorWatch(t, a.d)
	if got := eventTexts(t, a.d.db, localRef("seed")); !slices.Equal(got, []string{"initial"}) {
		t.Fatalf("startup history = %q", got)
	}
	path := filepath.Join(a.cfg.Collect.Dirs["pi"], "--work--", "time_pi-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	first := "{\"type\":\"session\",\"cwd\":\"/work\"}\n"
	line := func(text string) string {
		return fmt.Sprintf(`{"type":"message","message":{"role":"user","content":%q}}`+"\n", text)
	}
	part := line("third")
	if err := os.WriteFile(path, []byte(first+line("first")), 0600); err != nil {
		t.Fatal(err)
	}
	ref := store.Ref{Engine: "pi", NativeID: "pi-1"}
	waitFor(t, ctx, "a new nested session directory", func() bool {
		return slices.Equal(eventTexts(t, a.d.db, ref), []string{"first"})
	})
	appendTo(t, path, line("second")+part[:len(part)/2])
	waitFor(t, ctx, "the complete part of an append", func() bool {
		return slices.Equal(eventTexts(t, a.d.db, ref), []string{"first", "second"})
	})
	key := local.Key{Engine: ref.Engine, NativeID: ref.NativeID}
	before, _, err := a.d.db.ProgressOf(ctx, key)
	if err != nil || before.Offset != int64(len(first+line("first")+line("second"))) {
		t.Fatalf("partially written record advanced the position: %+v %v", before, err)
	}
	appendTo(t, path, part[len(part)/2:])
	waitFor(t, ctx, "the completed partial record", func() bool {
		return slices.Equal(eventTexts(t, a.d.db, ref), []string{"first", "second", "third"})
	})
}

func TestCollectorWatchKeepsHistoryWhenRootMoves(t *testing.T) {
	a := newMachine(t, nil, "watch")
	old := claudeLine("/work", "first")
	path := a.writeClaude("retained", old)
	ctx := startCollectorWatch(t, a.d)
	projects := filepath.Dir(filepath.Dir(path))
	if err := os.Rename(projects, projects+".moved"); err != nil {
		t.Fatal(err)
	}
	key := local.Key{Engine: "claude", NativeID: "retained"}
	waitFor(t, ctx, "missing source marker", func() bool {
		p, _, err := a.d.db.ProgressOf(ctx, key)
		return err == nil && p.Missing
	})
	if got := eventTexts(t, a.d.db, localRef("retained")); !slices.Equal(got, []string{"first"}) {
		t.Fatalf("stored history = %q", got)
	}
	a.writeClaude("retained", old+claudeLine("/work", "second"))
	waitFor(t, ctx, "the recreated root", func() bool {
		p, _, err := a.d.db.ProgressOf(ctx, key)
		return err == nil && !p.Missing && p.Generation == 0 &&
			slices.Equal(eventTexts(t, a.d.db, localRef("retained")), []string{"first", "second"})
	})
}

func TestCollectorWatchRefreshesSQLiteWAL(t *testing.T) {
	a := newMachine(t, nil, "watch")
	root := a.cfg.Collect.Dirs["agy"]
	path := filepath.Join(root, "brain", "native", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"source":"USER_EXPLICIT","type":"USER_INPUT","content":"hello"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "history.jsonl"), []byte(`{"conversationId":"native","workspace":"/work"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(root, "conversation_summaries.db")+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`CREATE TABLE conversation_summaries(conversation_id text, title text, preview text);
		INSERT INTO conversation_summaries VALUES ('native','First title','')`); err != nil {
		t.Fatal(err)
	}
	ctx := startCollectorWatch(t, a.d)
	ref := store.Ref{Engine: "agy", NativeID: "native"}
	row, err := a.d.db.GetSession(ctx, ref)
	if err != nil || row.Title != "First title" {
		t.Fatalf("initial title: %q %v", row.Title, err)
	}
	_, tip, err := a.d.db.CollectedEvents(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE conversation_summaries SET title = 'Updated title'`); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ctx, "a WAL-only title update", func() bool {
		row, err := a.d.db.GetSession(ctx, ref)
		return err == nil && row.Title == "Updated title"
	})
	if after, err := a.d.db.CollectedTip(ctx, ref); err != nil || after != tip {
		t.Fatalf("sidecar update changed transcript tip: before %d, after %d, error %v", tip, after, err)
	}
}

func TestCollectorWatchCodexCompressedArchiveResumes(t *testing.T) {
	a := newMachine(t, nil, "watch")
	root := a.cfg.Collect.Dirs["codex"]
	live := filepath.Join(root, "sessions", "2026", "11", "22", "native.jsonl")
	if err := os.MkdirAll(filepath.Dir(live), 0700); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"session_meta","payload":{"id":"native","cwd":"/work"}}` + "\n" +
		`{"type":"response_item","payload":{"type":"message","role":"user","content":"hello"}}` + "\n"
	if err := os.WriteFile(live, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := startCollectorWatch(t, a.d)
	ref := store.Ref{Engine: "codex", NativeID: "native"}
	before, tip, err := a.d.db.CollectedEvents(ctx, ref)
	if err != nil || len(before) == 0 {
		t.Fatalf("initial history = %+v, %v", before, err)
	}
	archive := filepath.Join(root, "archived_sessions", "native.jsonl.zst")
	if err := os.MkdirAll(filepath.Dir(archive), 0700); err != nil {
		t.Fatal(err)
	}
	writer, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	data := writer.EncodeAll([]byte(body), nil)
	writer.Close()
	if err = os.WriteFile(archive, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(live); err != nil {
		t.Fatal(err)
	}
	key := local.Key{Engine: ref.Engine, NativeID: ref.NativeID}
	waitFor(t, ctx, "the compressed archive", func() bool {
		p, _, err := a.d.db.ProgressOf(ctx, key)
		return err == nil && p.Path == archive && p.Generation == 0 && !p.Missing && p.Offset == int64(len(body))
	})
	if after, err := a.d.db.CollectedTip(ctx, ref); err != nil || after != tip {
		t.Fatalf("archive changed transcript tip: before %d, after %d, error %v", tip, after, err)
	}
}

func TestCollectorWatchRepairsQueueOverflow(t *testing.T) {
	a := newMachine(t, nil, "watch")
	path := a.writeClaude("missed", claudeLine("/work", "first"))
	ctx := context.Background()
	// A nil watcher stands in for a filesystem that cannot deliver events.
	watcher := newCollectorWatch(a.d)
	if err := watcher.sync(ctx, nil, true); err != nil {
		t.Fatal(err)
	}
	appendTo(t, path, claudeLine("/work", "second"))
	changes := collectionChanges{wake: make(chan struct{}, 1), paths: make(map[string]fsnotify.Op)}
	for i := 0; i <= maxCollectionPaths; i++ {
		changes.add(fmt.Sprint(i), fsnotify.Write)
	}
	pending, repair := changes.take()
	if !repair || pending != nil {
		t.Fatalf("an overflow kept an incomplete queue: %v, %d", repair, len(pending))
	}
	if err := watcher.sync(ctx, pending, repair); err != nil {
		t.Fatal(err)
	}
	if got := eventTexts(t, a.d.db, localRef("missed")); strings.Join(got, ",") != "first,second" {
		t.Fatalf("history after repair = %q", got)
	}
}

func TestFollowResetsWhenHistoryIsReplacedDuringInitialDelivery(t *testing.T) {
	a := newMachine(t, nil, "watch")
	const ref = "claude:rewrite-during-follow"
	path := a.writeClaude("rewrite-during-follow", claudeLine("/work", "truncated reply"))
	a.sync()
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	service := newConversations(a.d.sessions, a.d.db)
	params := ConversationRead{ID: ref, Raw: true}
	if _, err := service.Read(ctx, params); err != nil {
		t.Fatal(err)
	}
	var gotReset bool
	frames := 0
	err := service.Follow(ctx, ConversationFollow{ConversationRead: params}, func(update ConversationUpdate) error {
		frames++
		if frames == 1 {
			if update.Reset || len(update.Events) != 1 || update.Events[0].Text != "truncated reply" {
				t.Fatalf("initial history = %+v", update)
			}
			if err := os.WriteFile(path, []byte(claudeLine("/work", "restored full reply")), 0600); err != nil {
				return err
			}
			a.sync()
			// Publish the replacement from a competing reader before the first send returns.
			_, err := service.Read(ctx, params)
			return err
		}
		if update.Reset && len(update.Events) == 1 && update.Events[0].Text == "restored full reply" {
			gotReset = true
			cancel()
		}
		return nil
	})
	if !gotReset {
		t.Fatalf("replacement should reset the already-sent history, got %d frames, error %v", frames, err)
	}
}

func TestNativeReplacementResetsItsViewInSourceOrder(t *testing.T) {
	a := newMachine(t, nil, "watch")
	prefix, old, suffix := claudeLine("/work", "first"), claudeLine("/work", "old"), claudeLine("/work", "last")
	path := a.writeClaude("rewrite", prefix+old+suffix)
	a.sync()
	ctx := context.Background()
	id := "claude:rewrite"
	service := newConversations(a.d.sessions, a.d.db)
	c, _, err := service.snapshot(ctx, id, true)
	if err != nil {
		t.Fatal(err)
	}
	before, err := a.d.db.ConversationEvents(ctx, c.ID, 0)
	if err != nil || len(before) != 3 {
		t.Fatalf("old view = %+v, %v", before, err)
	}
	revision, err := a.d.db.ConversationRevision(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	stagedPath := path + ".replacement"
	if err := os.WriteFile(stagedPath, []byte(prefix+claudeLine("/work", "new")+suffix), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(stagedPath, path); err != nil {
		t.Fatal(err)
	}
	a.sync()
	if _, _, err := service.snapshot(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	after, err := a.d.db.ConversationEvents(ctx, c.ID, 0)
	if err != nil || len(after) != 3 || after[0].Cursor != before[0].Cursor || after[1].Event.Text != "new" || after[2].Event.Text != "last" {
		t.Fatalf("replacement view = %+v, %v", after, err)
	}
	if next, err := a.d.db.ConversationRevision(ctx, c.ID); err != nil || next != revision+1 {
		t.Fatalf("expected a single reset: before %d, after %d, error %v", revision, next, err)
	}
}

// A CLI keeps writing its state databases while it runs. Refreshing every
// session's title and project on each of those writes costs more than the
// collection it accompanies, and neither value changes that often.
func TestMetadataRefreshIsSpaced(t *testing.T) {
	c := &collectorWatch{}
	start := time.Now()
	if !c.metadataDue("/codex", start) {
		t.Fatal("first refresh skipped")
	}
	if c.metadataDue("/codex", start.Add(metadataRefreshEvery-time.Millisecond)) {
		t.Fatal("a second refresh ran inside the interval")
	}
	if !c.metadataDue("/codex", start.Add(metadataRefreshEvery)) {
		t.Fatal("the refresh after the interval was skipped")
	}
	if !c.metadataDue("/other", start.Add(time.Millisecond)) {
		t.Fatal("another root waited for the first root's interval")
	}
}
