//go:build darwin || linux

package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/collect"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

func TestOldCodexForkPointsRecoverWithoutChangingCollectedRows(t *testing.T) {
	ctx := context.Background()
	db, err := local.Open(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	manager, err := session.NewManager(session.Options{StateDir: filepath.Join(t.TempDir(), "state")})
	if err != nil {
		t.Fatal(err)
	}
	s := newConversations(manager, db)
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	const turn = "019a0000-0000-7000-8000-000000000001"
	body := `{"type":"turn_context","payload":{"turn_id":"` + turn + `","model":"test","effort":"high"}}` + "\n" +
		`{"type":"response_item","payload":{"type":"message","role":"user","content":"hello"}}` + "\n" +
		`{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"commentary","content":"working"}}` + "\n" +
		`{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"final_answer","content":"done"}}` + "\n"
	if err = os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	src := collect.Source{Engine: "codex", NativeID: "native", Path: path}
	meta := engine.SessionMeta{CWD: "/repo"}
	records, next, err := collect.Read(src, 0, 100, &meta)
	if err != nil {
		t.Fatal(err)
	}
	var events []store.Event
	for _, r := range records {
		e := r.Event
		e.NativeMessageID = "" // collected by an older oneAgent
		e.Time = time.Now().Add(-time.Minute)
		events = append(events, store.Event{Offset: r.Offset, Index: r.Index, Event: e})
	}
	key := local.Key{Engine: "codex", NativeID: "native"}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	stamp, _, err := checkpointNative(src, info, nativeFileIdentity(info), next, 0, nativeStamp{})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Commit(ctx, key, local.Step{Path: path, Offset: next, Meta: meta, Complete: true, Events: events, Stamp: stamp, Size: info.Size(), ModTime: info.ModTime()}); err != nil {
		t.Fatal(err)
	}
	ref := store.Ref{Engine: "codex", NativeID: "native"}
	before, tip, err := db.CollectedEvents(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	s.recoverForkPoints(ctx, ref, tip, before)
	for _, e := range before {
		want := ""
		if e.Event.Text == "done" {
			want = engine.CodexForkPoint(turn)
		}
		if e.Event.NativeMessageID != want {
			t.Fatalf("wrong fork point at %d/%d: %+v", e.Offset, e.Index, e.Event)
		}
	}
	raw, afterTip, err := db.CollectedEvents(ctx, ref)
	if err != nil || tip != afterTip {
		t.Fatalf("changed tip: %d -> %d, %v", tip, afterTip, err)
	}
	for i, e := range raw {
		if e.Event.NativeMessageID != "" || e.Event.MessageID != before[i].Event.MessageID {
			t.Fatalf("rewrote collected event: %+v", e)
		}
	}
	scanned := s.forkPoints[key].scanned
	if scanned != next {
		t.Fatalf("scan offset %d, want %d", scanned, next)
	}
	// An unchanged detail read reuses the cache even if the source is unavailable.
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	s.recoverForkPoints(ctx, ref, tip, raw)
	if raw[len(raw)-1].Event.NativeMessageID != engine.CodexForkPoint(turn) {
		t.Fatalf("cache lost: %+v", raw)
	}
}

// A pre-feature collector checkpoint carries a source stamp but no native fork
// ID on its stored messages. All paths are explicit temporary locations.
func oldCodexForkService(t *testing.T) (*Conversations, store.Ref, local.Key, string, string) {
	t.Helper()
	db, err := local.Open(t.TempDir(), "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	manager, err := session.NewManager(session.Options{StateDir: filepath.Join(t.TempDir(), "state")})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	contextRow := `{"type":"turn_context","payload":{"turn_id":"019a0000-0000-7000-8000-000000000001"}}` + "\n"
	userRow := `{"type":"response_item","payload":{"type":"message","role":"user","content":"hello"}}` + "\n"
	replyRow := `{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"final_answer","content":"done"}}` + "\n"
	body := contextRow + userRow + replyRow
	if err = os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	src := collect.Source{Engine: "codex", NativeID: "native", Path: path}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	stamp, _, err := checkpointNative(src, info, nativeFileIdentity(info), int64(len(body)), 0, nativeStamp{})
	if err != nil {
		t.Fatal(err)
	}
	key := local.Key{Engine: "codex", NativeID: "native"}
	at := time.Now().Add(-time.Minute)
	events := []store.Event{
		{Offset: int64(len(contextRow)), Event: engine.Event{Type: engine.TypeUser, Text: "hello", Time: at}},
		{Offset: int64(len(contextRow) + len(userRow)), Event: engine.Event{Type: engine.TypeAssistant, Text: "done", Time: at.Add(time.Second)}},
	}
	if err = db.Commit(context.Background(), key, local.Step{Path: path, Offset: int64(len(body)), Size: info.Size(), ModTime: info.ModTime(), Stamp: stamp, Meta: engine.SessionMeta{CWD: "/repo", State: engine.StateDone}, Complete: true, Events: events}); err != nil {
		t.Fatal(err)
	}
	return newConversations(manager, db), store.Ref{Engine: "codex", NativeID: "native"}, key, path, body
}

func assertRecoveredCodexFork(t *testing.T, s *Conversations, ref store.Ref) {
	t.Helper()
	view, err := s.Read(context.Background(), ConversationRead{ID: ref.Engine + ":" + ref.NativeID, Raw: true})
	if err != nil || len(view.Events) != 2 || view.Events[1].NativeMessageID != engine.CodexForkPoint("019a0000-0000-7000-8000-000000000001") {
		t.Fatalf("recovery = %+v %v", view, err)
	}
}

func TestCodexSummaryForkResolvesStableIDOnSource(t *testing.T) {
	c, ref, _, _, _ := oldCodexForkService(t)
	key := ref.Engine + ":" + ref.NativeID
	summary, err := c.Read(t.Context(), ConversationRead{ID: key, View: session.ViewSummary})
	if err != nil || len(summary.Turns) != 1 {
		t.Fatalf("summary=%+v err=%v", summary, err)
	}
	row := summary.Turns[0]
	if row.UserFork != nil || row.ReplyFork == nil || row.ReplyFork.Target.Kind != engine.ForkAfter || row.ReplyFork.Target.ID != row.ReplyMessageID {
		t.Fatalf("incorrect fork actions: %+v", row)
	}
	driver, err := engine.Lookup(ref.Engine)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := engine.PlanFork(driver, row.ReplyFork.Target, func() (engine.ForkMessage, error) { return c.forkMessage(t.Context(), key, row.ReplyMessageID) })
	if err != nil || plan.NativeAt != engine.CodexForkPoint("019a0000-0000-7000-8000-000000000001") {
		t.Fatalf("plan=%+v err=%v", plan, err)
	}
}

func TestCodexForkRecoveryRetriesSameTipAfterMissingFile(t *testing.T) {
	s, ref, key, path, _ := oldCodexForkService(t)
	if err := os.Rename(path, path+".away"); err != nil {
		t.Fatal(err)
	}
	view, err := s.Read(context.Background(), ConversationRead{ID: ref.Engine + ":" + ref.NativeID, Raw: true})
	if err != nil || len(view.Events) != 2 || view.Events[1].NativeMessageID != "" {
		t.Fatalf("missing source = %+v %v", view, err)
	}
	if _, ok := s.seen[ref.Engine+":"+ref.NativeID]; ok {
		t.Fatal("failed recovery cached seen stamp")
	}
	if _, ok := s.forkPoints[key]; ok {
		t.Fatal("failed recovery cached current tip")
	}
	if err := os.Rename(path+".away", path); err != nil {
		t.Fatal(err)
	}
	assertRecoveredCodexFork(t, s, ref)
}

func TestCodexForkRecoveryRejectsReplacedSourceAtSameOffsets(t *testing.T) {
	s, ref, _, path, body := oldCodexForkService(t)
	replaced := strings.ReplaceAll(body, "019a0000-0000-7000-8000-000000000001", "019a0000-0000-7000-8000-000000000002")
	if len(replaced) != len(body) {
		t.Fatal("fixture lengths differ")
	}
	if err := os.WriteFile(path, []byte(replaced), 0600); err != nil {
		t.Fatal(err)
	}
	view, err := s.Read(context.Background(), ConversationRead{ID: ref.Engine + ":" + ref.NativeID, Raw: true})
	if err != nil || len(view.Events) != 2 || view.Events[1].NativeMessageID != "" {
		t.Fatalf("replacement misattributed: %+v %v", view, err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	assertRecoveredCodexFork(t, s, ref)
}

func TestCodexForkRecoveryRetriesAfterCancellation(t *testing.T) {
	s, ref, key, _, _ := oldCodexForkService(t)
	events, tip, err := s.db.CollectedEvents(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if s.recoverForkPoints(ctx, ref, tip, events) {
		t.Fatal("canceled recovery succeeded")
	}
	if _, ok := s.forkPoints[key]; ok {
		t.Fatal("canceled recovery poisoned cache")
	}
	if _, err := s.Read(ctx, ConversationRead{ID: ref.Engine + ":" + ref.NativeID, Raw: true}); err == nil {
		t.Fatal("canceled detail read succeeded")
	}
	assertRecoveredCodexFork(t, s, ref)
	prior := s.forkPoints[key]
	if s.recoverForkPoints(ctx, ref, tip+1, events) {
		t.Fatal("canceled extension succeeded")
	}
	if after := s.forkPoints[key]; after.tip != prior.tip || after.scanned != prior.scanned {
		t.Fatal("cancellation discarded prior valid cache")
	}
}

func TestCodexForkRecoveryWaitsForLegacySourceStamp(t *testing.T) {
	s, ref, key, _, _ := oldCodexForkService(t)
	ctx := context.Background()
	progress, ok, err := s.db.ProgressOf(ctx, key)
	if err != nil || !ok {
		t.Fatalf("progress: %+v %v", progress, err)
	}
	if err := s.db.SaveNativeStamp(ctx, key, []byte{}); err != nil {
		t.Fatal(err)
	}
	view, err := s.Read(ctx, ConversationRead{ID: ref.Engine + ":" + ref.NativeID, Raw: true})
	if err != nil || len(view.Events) != 2 || view.Events[1].NativeMessageID != "" {
		t.Fatalf("legacy stamp trusted: %+v %v", view, err)
	}
	if err := s.db.SaveNativeStamp(ctx, key, progress.Stamp); err != nil {
		t.Fatal(err)
	}
	assertRecoveredCodexFork(t, s, ref)
}

func TestCodexNativeForkPointEnrichesOldManagedReply(t *testing.T) {
	at := time.Now()
	point := engine.CodexForkPoint("019a0000-0000-7000-8000-000000000001")
	native := []observedEvent{
		{source: "n/user", event: engine.Event{Type: engine.TypeUser, Text: "hello", Time: at}},
		{source: "n/reply", event: engine.Event{Type: engine.TypeAssistant, Text: "done", Time: at.Add(time.Second), NativeMessageID: point}},
	}
	worker := []observedEvent{
		{source: "w/user", event: engine.Event{Type: engine.TypeUser, Text: "hello", Time: at, TurnID: "managed"}},
		{source: "w/reply", event: engine.Event{Type: engine.TypeAssistant, Text: "done", Time: at.Add(time.Second), TurnID: "managed"}},
	}
	events := reconcileConversation(native, worker, session.Session{Engine: "codex"}, nil)
	if len(events) != 2 || events[1].Event.NativeMessageID != point || events[1].Event.TurnID != "managed" {
		t.Fatalf("merged = %+v", events)
	}
}
