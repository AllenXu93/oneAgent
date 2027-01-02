//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

func TestPublishedSummaryShowsFullLatestReplyWhileReconciliationIsBusy(t *testing.T) {
	machine := newMachine(t, nil, "test")
	service := newConversations(machine.d.sessions, machine.d.db)
	ctx := t.Context()
	ref := store.Ref{Engine: "codex", NativeID: "summary-thread"}
	id := "codex:" + ref.NativeID
	now := time.Now().UTC()
	reply := strings.Repeat("完整回复", 100)
	events := []local.ConversationEvent{
		{Sources: []string{"u1"}, Event: engine.Event{Type: engine.TypeUser, Text: "first", TurnID: "first", Time: now}},
		{Sources: []string{"a1"}, Event: engine.Event{Type: engine.TypeAssistant, Text: reply, TurnID: "first", Time: now.Add(time.Second)}},
		{Sources: []string{"u2"}, Event: engine.Event{Type: engine.TypeUser, Text: "next", TurnID: "next", Time: now.Add(2 * time.Second)}},
	}
	if _, err := machine.d.db.PublishConversation(ctx, id, ref, local.CollectedPosition{}, events); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(machine.d.root, "conversation.lock"), os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	query, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	page, err := service.Read(query, ConversationRead{ID: id, View: session.ViewSummary, Published: true})
	if err != nil || len(page.Turns) != 2 || page.Turns[0].Reply != reply || page.Turns[1].Reply != "" {
		t.Fatalf("published summary = %+v, %v", page.Turns, err)
	}
	stop := errors.New("received published page")
	startup := make(chan struct{})
	err = service.follow(query, ConversationFollow{ConversationRead: ConversationRead{ID: id, Raw: true, Tail: 50}}, startup, func(page ConversationUpdate) error {
		if len(page.Events) != 3 || page.Events[1].Text != reply {
			t.Fatalf("first frame = %+v", page.Events)
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatalf("follow did not publish before initial collection: %v", err)
	}
}

func TestPublishedSummaryIncludesOlderRepliesOnRequest(t *testing.T) {
	machine := newMachine(t, nil, "test")
	service := newConversations(machine.d.sessions, machine.d.db)
	ctx := t.Context()
	ref := store.Ref{Engine: "codex", NativeID: "historic-replies"}
	id := "codex:" + ref.NativeID
	reply := strings.Repeat("文", 3730) + "尾"
	now := time.Now().UTC()
	events := []local.ConversationEvent{
		{Sources: []string{"u1"}, Event: engine.Event{Type: engine.TypeUser, Text: "question", TurnID: "first", Time: now}},
		{Sources: []string{"a1"}, Event: engine.Event{Type: engine.TypeAssistant, Text: reply, TurnID: "first", Time: now.Add(time.Second)}},
		{Sources: []string{"u2"}, Event: engine.Event{Type: engine.TypeUser, Text: "next", TurnID: "next", Time: now.Add(2 * time.Second)}},
		{Sources: []string{"a2"}, Event: engine.Event{Type: engine.TypeAssistant, Text: "done", TurnID: "next", Time: now.Add(3 * time.Second)}},
	}
	if _, err := machine.d.db.PublishConversation(ctx, id, ref, local.CollectedPosition{}, events); err != nil {
		t.Fatal(err)
	}
	for _, full := range []bool{false, true, false, true} {
		page, err := service.Read(ctx, ConversationRead{ID: id, View: session.ViewSummary, Published: true, IncludeReplies: full})
		if err != nil || len(page.Turns) != 2 || len(page.Events) != 0 {
			t.Fatalf("summary: %v, %d turns", err, len(page.Turns))
		}
		row := page.Turns[0]
		if row.ReplyTruncated == full || (row.Reply == reply) != full || page.Turns[1].Reply != "done" {
			t.Fatalf("include replies %t returned %d bytes, truncated %t", full, len(row.Reply), row.ReplyTruncated)
		}
	}
	// The earlier page ends at a turn boundary and must also carry the answer.
	page, err := service.Read(ctx, ConversationRead{ID: id, View: session.ViewSummary, Published: true, Tail: 2})
	if err != nil || !page.HasEarlier {
		t.Fatalf("missing earlier cursor: %v", err)
	}
	older, err := service.Read(ctx, ConversationRead{ID: id, View: session.ViewSummary, Published: true, IncludeReplies: true, Tail: 2, Before: page.Previous})
	if err != nil || len(older.Turns) != 1 || older.Turns[0].Reply != reply {
		t.Fatalf("earlier page: %v, %d turns", err, len(older.Turns))
	}
}

func TestConversationMergesAgyNativeAndLiveCommandOutput(t *testing.T) {
	at := time.Date(2026, 11, 26, 1, 42, 31, 0, time.UTC)
	const output = "Command exited with code 0.\n\nCommand output:\nhello"
	native := []observedEvent{
		{source: "n/0/0", event: engine.Event{Time: at.Add(time.Second), Type: engine.TypeUser, Text: "run the command"}},
		{source: "n/1/0", event: engine.Event{Time: at.Add(2 * time.Second), Type: engine.TypeToolResult, Output: output}},
	}
	worker := []observedEvent{
		{source: "w/run/1", event: engine.Event{Time: at, Type: engine.TypeUser, Text: "run the command", TurnID: "turn"}},
		{source: "w/run/2", event: engine.Event{Time: at.Add(3 * time.Second), Type: engine.TypeToolResult, Tool: "run_command", CallID: "call_1", Output: output, TurnID: "turn"}},
	}
	events := reconcileConversation(native, worker, session.Session{Engine: "agy"}, nil)
	// agy's native history names neither the call nor the tool; the tool's own
	// output is what names the same call on both sides.
	if len(events) != 2 || events[0].Event.Type != engine.TypeUser || events[1].Event.Type != engine.TypeToolResult ||
		events[1].Event.CallID != "call_1" || len(events[1].Sources) != 2 {
		t.Fatalf("events = %+v", events)
	}
}

func TestConversationKeepsNativeTurnsWhileCodexSubmissionWaits(t *testing.T) {
	at := time.Now().UTC()
	pending := observedEvent{source: "w/run/1", event: engine.Event{
		Time: at, Type: engine.TypeUser, Text: "queued prompt", TurnID: "queued",
		ClientMessageID: engine.CodexClientMessageID("queued"),
	}}
	native := []observedEvent{
		{source: "n/1/0", event: engine.Event{Time: at.Add(time.Second), Type: engine.TypeUser, Text: "native prompt"}},
		{source: "n/2/0", event: engine.Event{Time: at.Add(2 * time.Second), Type: engine.TypeAssistant, Text: "native reply"}},
	}
	run := session.Session{Engine: "codex", TurnID: "queued", Status: session.StatusInProgress,
		Active: &session.ActiveTurn{CodexQueue: &engine.CodexQueueAttempt{SubmissionID: "receipt"}},
	}
	got := reconcileConversation(native, []observedEvent{pending}, run, nil)
	if len(got) != 3 || got[0].Event.TurnID != "queued" ||
		got[1].Sources[0] != "n/1/0" || got[2].Sources[0] != "n/2/0" {
		t.Fatalf("pending submission hid collected conversation: %+v", got)
	}
}

func TestConversationCursorSurvivesAdoptionCatchupAndRestart(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	m, err := session.NewManager(session.Options{StateDir: root})
	if err != nil {
		t.Fatal(err)
	}
	db, err := local.Open(root, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	key := local.Key{Engine: "codex", NativeID: "thread"}
	base := time.Now().UTC().Add(-time.Minute)
	event := func(n int, kind, text string) engine.Event {
		return engine.Event{Time: base.Add(time.Duration(n) * time.Second), Type: kind, Text: text}
	}
	commit := func(offset int64, events ...engine.Event) {
		t.Helper()
		var batch []store.Event
		for i, event := range events {
			batch = append(batch, store.Event{Offset: offset + int64(i), Event: event})
		}
		if err := db.Commit(ctx, key, local.Step{Complete: true, Events: batch, Meta: engine.SessionMeta{CWD: "/repo"}}); err != nil {
			t.Fatal(err)
		}
	}
	const ref = "codex:thread"
	commit(1, event(0, engine.TypeUser, "A"), event(1, engine.TypeAssistant, "answer A"))
	direct, _, err := db.ReadEvents(ctx, store.Ref{Engine: key.Engine, NativeID: key.NativeID}, 0, 0)
	if err != nil || len(direct) != 2 || direct[0].MessageID == "" || direct[0].MessageID == direct[1].MessageID {
		t.Fatalf("native identities = %+v %v", direct, err)
	}
	service := newConversations(m, db)
	before, err := service.Read(ctx, ConversationRead{ID: ref, Raw: true})
	if err != nil || before.Session != ref || len(before.Events) != 2 {
		t.Fatalf("native history = %+v, %v", before, err)
	}

	if before.Events[0].MessageID != direct[0].MessageID || before.Events[1].MessageID != direct[1].MessageID {
		t.Fatalf("different identities for the same native source: %+v vs %+v", before.Events, direct)
	}
	b := event(3, engine.TypeUser, "B")
	replyB := event(5, engine.TypeAssistant, "answer B")
	b.TurnID, replyB.TurnID = "turn_B", "turn_B"
	const managed = "1234567890abcdef12345678"
	dir := filepath.Join(root, managed)
	if err = os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	run := session.Session{ID: managed, Engine: key.Engine, NativeID: key.NativeID, ResumedFrom: key.NativeID,
		Status: session.StatusCompleted, TurnID: "turn_B", Created: b.Time, Updated: replyB.Time.Add(time.Second)}
	raw, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "metadata.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []engine.Event{b, replyB} {
		if err = json.NewEncoder(log).Encode(e); err != nil {
			t.Fatal(err)
		}
	}
	log.Close()
	path := filepath.Join(dir, "events.jsonl")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	finished := session.TurnResult{ID: run.TurnID, Status: session.StatusCompleted, Finished: run.Updated,
		Finalizer: &session.FinalizerRecord{State: session.FinalizerStateExpired}}
	result, err := json.Marshal(finished)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "turns.jsonl"), append(result, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	pending, err := service.Read(ctx, ConversationRead{ID: managed, After: before.Next, Raw: true})
	if err != nil || pending.Session != ref || !reflect.DeepEqual(texts(pending.Events), []string{"B", "answer B"}) {
		t.Fatalf("worker tail = %+v, %v", pending, err)
	}
	commit(3, event(4, engine.TypeUser, "B"))
	if err = service.reclaimSettled(ctx); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || !reflect.DeepEqual(data, original) {
		t.Fatalf("partial collection changed the worker log: %q, %v", data, err)
	}
	commit(4, event(7, engine.TypeAssistant, "answer B"))
	if err = service.reclaimSettled(ctx); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || !reflect.DeepEqual(data, original) {
		t.Fatalf("unfinished finalizer changed the worker log: %q, %v", data, err)
	}
	finished.Finalizer.State = session.FinalizerStateDone
	result, err = json.Marshal(finished)
	if err != nil {
		t.Fatal(err)
	}
	resultPath := filepath.Join(dir, "turns.jsonl")
	if err = os.WriteFile(resultPath, append(result, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	// Make the test independent of the filesystem timestamp resolution.
	at := time.Now().Add(time.Second)
	if err = os.Chtimes(resultPath, at, at); err != nil {
		t.Fatal(err)
	}
	if err = service.reclaimSettled(ctx); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || len(data) >= len(original) {
		t.Fatalf("complete turn was not reclaimed: %q, %v", data, err)
	}
	_, offsets, err := m.WorkerEvents(managed, 0)
	if err != nil || len(offsets) != 2 || offsets[1] != int64(len(original)) {
		t.Fatalf("legacy offsets changed after reclamation: %v, %v", offsets, err)
	}
	legacy, err := m.Read(ctx, session.ReadParams{ID: managed, After: offsets[0], Raw: true})
	if err != nil || legacy.Next != offsets[1] || !reflect.DeepEqual(texts(legacy.Events), []string{"answer B"}) {
		t.Fatalf("legacy read after reclamation: %+v, %v", legacy, err)
	}
	legacyCtx, stop := context.WithCancel(ctx)
	defer stop()
	stream, err := m.Follow(legacyCtx, session.FollowParams{ID: managed, After: offsets[0], TurnID: run.TurnID})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case item := <-stream:
		if item.Err != nil || item.Event.Text != "answer B" || item.Cursor != offsets[1] {
			t.Fatalf("legacy follow after reclamation: %+v", item)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("legacy follow blocked on archived bytes")
	}
	stop()
	db.Close()
	db, err = local.Open(root, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	service = newConversations(m, db)
	catchup, err := service.Read(ctx, ConversationRead{ID: ref, After: pending.Next, Raw: true})
	if err != nil || catchup.Next != pending.Next || len(catchup.Events) != 0 {
		t.Fatalf("collection replayed the worker turn: %+v, %v", catchup, err)
	}
	// Repeating the same prompt in the original CLI is a separate event.
	commit(5, event(8, engine.TypeUser, "B"), event(9, engine.TypeAssistant, "answer C"))
	followCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	done := errors.New("received external continuation")
	err = service.Follow(followCtx, ConversationFollow{ConversationRead: ConversationRead{ID: ref, After: pending.Next, Raw: true}}, func(u ConversationUpdate) error {
		if !reflect.DeepEqual(texts(u.Events), []string{"B", "answer C"}) || u.Next <= pending.Next {
			t.Fatalf("external continuation = %+v", u)
		}
		return done
	})
	if !errors.Is(err, done) {
		t.Fatal(err)
	}
	full, err := service.Read(ctx, ConversationRead{ID: ref, Raw: true})
	if err != nil || !reflect.DeepEqual(texts(full.Events), []string{"A", "answer A", "B", "answer B", "B", "answer C"}) {
		t.Fatalf("complete history = %+v, %v", full, err)
	}
}

func texts(events []engine.Event) []string {
	var out []string
	for _, e := range events {
		out = append(out, e.Text)
	}
	return out
}

func TestConversationWindowCanReachHistoryBeforeFourThousandEvents(t *testing.T) {
	f, db := newTestFleet(t, nil)
	ctx := context.Background()
	key := local.Key{Engine: "codex", NativeID: "long-thread"}
	base := time.Now().UTC().Add(-time.Hour)
	const count = 4002
	events := make([]store.Event, count)
	for i := range events {
		events[i] = store.Event{Offset: int64(i + 1), Event: engine.Event{
			Type: engine.TypeAssistant, Time: base.Add(time.Duration(i) * time.Millisecond),
			Text: "reply",
		}}
	}
	events[0].Event.Type, events[0].Event.Text = engine.TypeUser, "first message"
	if err := db.Commit(ctx, key, local.Step{Complete: true, Events: events, Meta: engine.SessionMeta{CWD: "/repo"}}); err != nil {
		t.Fatal(err)
	}
	const sessionKey = "codex:long-thread"
	f.routes[sessionKey] = fleetRoute{kind: fleetLocal, engine: key.Engine, native: key.NativeID}
	var next int64
	for _, tail := range []int{200, 4000, count, 6400} {
		p, err := f.ReadWindow(ctx, sessionKey, tail, false)
		if err != nil {
			t.Fatalf("tail %d: %v", tail, err)
		}
		if p.HasEarlier != (tail < count) || len(p.Events) != min(tail, count) {
			t.Fatalf("tail %d: found %d events, has earlier %t", tail, len(p.Events), p.HasEarlier)
		}
		if tail >= count && p.Events[0].Text != "first message" {
			t.Fatalf("tail %d: first message missing", tail)
		}
		if next != 0 && p.Next != next {
			t.Fatalf("tail %d changed the live cursor: %d != %d", tail, p.Next, next)
		}
		next = p.Next
	}
	page, err := f.ReadWindow(ctx, sessionKey, 200, false)
	if err != nil || page.Previous == 0 {
		t.Fatalf("first page has no backward cursor: %d, %v", page.Previous, err)
	}
	loaded := len(page.Events)
	for before := page.Previous; before != 0; {
		page, err = f.ReadEarlier(ctx, sessionKey, before, 200)
		if err != nil || page.Next >= before || page.Previous >= before || len(page.Events) > 200 {
			t.Fatalf("earlier page: next=%d previous=%d events=%d, %v", page.Next, page.Previous, len(page.Events), err)
		}
		loaded += len(page.Events)
		before = page.Previous
	}
	if loaded != count || len(page.Events) == 0 || page.Events[0].Text != "first message" {
		t.Fatalf("cursor paging loaded %d of %d events", loaded, count)
	}
}

// A steer sent while a turn runs is written only to the worker journal, not to
// the CLI's transcript. It must not stop the turn's opening prompt from being
// matched to its native copy: the unmatched copy was published as a second user
// message, and because it arrived with collection it appeared at the end.
func TestSteerDoesNotSplitPromptFromItsNativeCopy(t *testing.T) {
	at := time.Now().UTC()
	native := []observedEvent{
		{source: "n/1/0", event: engine.Event{Type: engine.TypeUser, Text: "paste", Time: at.Add(9 * time.Second)}},
		{source: "n/2/0", event: engine.Event{Type: engine.TypeThinking, Text: "found", Time: at.Add(37 * time.Second)}},
		{source: "n/3/0", event: engine.Event{Type: engine.TypeAssistant, Text: "reply", Time: at.Add(59 * time.Second)}},
	}
	worker := []observedEvent{
		{source: "w/run/1", event: engine.Event{Type: engine.TypeUser, Text: "paste", Time: at, TurnID: "turn"}},
		{source: "w/run/2", event: engine.Event{Type: engine.TypeUser, Text: "steer", Time: at.Add(22 * time.Second), TurnID: "turn"}},
		{source: "w/run/3", event: engine.Event{Type: engine.TypeThinking, Text: "found", Time: at.Add(38 * time.Second), TurnID: "turn"}},
		{source: "w/run/4", event: engine.Event{Type: engine.TypeAssistant, Text: "reply", Time: at.Add(60 * time.Second), TurnID: "turn"}},
	}
	got := reconcileConversation(native, worker, session.Session{TurnID: "turn", Status: session.StatusCompleted, Updated: at.Add(70 * time.Second)}, nil)
	if len(got) != 4 {
		t.Fatalf("merged %d events, want the four worker messages once each: %+v", len(got), got)
	}
	if len(got[0].Sources) != 2 {
		t.Fatalf("opening prompt was not matched to its native copy: %+v", got[0])
	}
	if got[1].Event.Text != "steer" || len(got[1].Sources) != 1 {
		t.Fatalf("steer should stay a worker-only message: %+v", got[1])
	}
	if len(got[2].Sources) != 2 || len(got[3].Sources) != 2 {
		t.Fatalf("turn output was not matched to the native transcript: %+v", got[2:])
	}
}

// agy truncates a long reply in its own transcript and leaves its tool rows
// without call ids, so most of a managed turn cannot match row by row. The
// worker's copy is complete, and the thinking that survives truncation links the
// prompt; the rest of the native turn is the same turn, not a second one.
func TestTruncatedNativeTurnIsCoveredByTheWorkerCopy(t *testing.T) {
	at := time.Now().UTC()
	native := []observedEvent{
		{source: "n/1/0", event: engine.Event{Type: engine.TypeUser, Text: "analyse the team", Time: at}},
		{source: "n/2/0", event: engine.Event{Type: engine.TypeThinking, Text: "look at the middleware team", Time: at.Add(time.Second)}},
		{source: "n/3/0", event: engine.Event{Type: engine.TypeToolUse, Tool: "read_file", Time: at.Add(2 * time.Second)}},
		{source: "n/4/0", event: engine.Event{Type: engine.TypeAssistant, Text: "分析开头\n<truncated 9000 bytes>\n结尾", Time: at.Add(3 * time.Second)}},
		{source: "n/5/0", event: engine.Event{Type: engine.TypeUsage, Usage: &engine.TokenUsage{Input: 10}, UsageID: "step-1", Time: at.Add(3 * time.Second)}},
	}
	worker := []observedEvent{
		{source: "w/run/1", event: engine.Event{Type: engine.TypeUser, Text: "analyse the team", Time: at, TurnID: "turn"}},
		{source: "w/run/2", event: engine.Event{Type: engine.TypeThinking, Text: "look at the middleware team", Time: at.Add(time.Second), TurnID: "turn"}},
		{source: "w/run/3", event: engine.Event{Type: engine.TypeToolUse, Tool: "read_file", CallID: "call_1", Time: at.Add(2 * time.Second), TurnID: "turn"}},
		{source: "w/run/4", event: engine.Event{Type: engine.TypeToolResult, CallID: "call_1", Output: "body", Time: at.Add(2 * time.Second), TurnID: "turn"}},
		{source: "w/run/5", event: engine.Event{Type: engine.TypeAssistant, Text: "分析开头\n完整正文\n结尾", Time: at.Add(3 * time.Second), TurnID: "turn"}},
		{source: "w/run/6", event: engine.Event{Type: engine.TypeUsage, Usage: &engine.TokenUsage{Input: 10, Output: 5}, UsageID: "oneagent-1", Time: at.Add(3 * time.Second), TurnID: "turn"}},
	}
	got := reconcileConversation(native, worker, session.Session{TurnID: "turn", Status: session.StatusCompleted, Updated: at.Add(4 * time.Second)}, nil)
	if len(got) != len(worker) {
		t.Fatalf("merged %d events, want the worker's %d once each: %+v", len(got), len(worker), got)
	}
	usage := 0
	for _, item := range got {
		if item.Event.Type == engine.TypeUsage {
			usage++
		}
	}
	if usage != 1 {
		t.Fatalf("usage rows = %d, want only the worker's aggregate", usage)
	}
	if len(got[1].Sources) != 2 {
		t.Fatalf("thinking was not matched to its native copy: %+v", got[1])
	}
	if got[0].Event.Text != "analyse the team" || len(got[0].Sources) != 2 {
		t.Fatalf("prompt was not linked through the thinking: %+v", got[0])
	}
	if got[4].Event.Text != "分析开头\n完整正文\n结尾" {
		t.Fatalf("the worker's complete reply was replaced: %q", got[4].Event.Text)
	}
}

// A CLI may stream an assistant line with zeroed usage and write the real counts
// only to its own transcript. The native copy is matched as a duplicate of the
// worker event; dropping it must not drop the usage it alone carries.
func TestMatchedNativeUsageFillsTheWorkerEvent(t *testing.T) {
	at := time.Now().UTC()
	usage := &engine.TokenUsage{Model: "m", Input: 1200, Output: 30, CacheRead: 400}
	native := []observedEvent{
		{source: "n/1/0", event: engine.Event{Type: engine.TypeUser, Text: "hi", Time: at}},
		{source: "n/2/0", event: engine.Event{Type: engine.TypeAssistant, Text: "answer", Time: at.Add(time.Second)}},
		{source: "n/3/0", event: engine.Event{Type: engine.TypeThinking, Text: "weigh it", Time: at.Add(3 * time.Second), Usage: usage, UsageID: "msg_1"}},
	}
	worker := []observedEvent{
		{source: "w/run/1", event: engine.Event{Type: engine.TypeUser, Text: "hi", Time: at, TurnID: "turn"}},
		{source: "w/run/2", event: engine.Event{Type: engine.TypeAssistant, Text: "answer", Time: at.Add(2 * time.Second), TurnID: "turn"}},
		{source: "w/run/3", event: engine.Event{Type: engine.TypeThinking, Text: "weigh it", Time: at.Add(4 * time.Second), TurnID: "turn"}},
	}
	got := reconcileConversation(native, worker, session.Session{TurnID: "turn", Status: session.StatusCompleted, Updated: at.Add(5 * time.Second)}, nil)
	if len(got) != 3 {
		t.Fatalf("merged %d events, want the three messages once each: %+v", len(got), got)
	}
	if len(got[2].Sources) != 2 {
		t.Fatalf("thinking event was not matched to its native copy: %+v", got[2])
	}
	e := got[2].Event
	if e.Usage == nil || e.Usage.Input != 1200 || e.Usage.Output != 30 || e.Usage.CacheRead != 400 {
		t.Fatalf("matched event lost the native usage: %+v", e.Usage)
	}
	if e.UsageID != "msg_1" {
		t.Fatalf("usage id = %q, want msg_1", e.UsageID)
	}
}

// A summary read folds the window into rows without shipping the blocks, and a
// turn read returns the blocks of one row. Both keys match what a client
// folding the same window itself would use.
func TestConversationReadFoldsTurnsForSummaryAndTurnViews(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	m, err := session.NewManager(session.Options{StateDir: root})
	if err != nil {
		t.Fatal(err)
	}
	db, err := local.Open(root, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	key := local.Key{Engine: "codex", NativeID: "thread"}
	base := time.Now().UTC().Add(-time.Minute)
	events := []store.Event{
		{Offset: 1, Event: engine.Event{Type: engine.TypeUser, Text: "build it", TurnID: "turn_a", Turn: 1, Time: base}},
		{Offset: 2, Event: engine.Event{Type: engine.TypeToolUse, Tool: "shell", CallID: "c1", TurnID: "turn_a", Turn: 1, Time: base.Add(time.Second)}},
		{Offset: 3, Event: engine.Event{Type: engine.TypeToolResult, Tool: "shell", CallID: "c1", Output: "ok", TurnID: "turn_a", Turn: 1, Time: base.Add(2 * time.Second)}},
		{Offset: 4, Event: engine.Event{Type: engine.TypeAssistant, Text: "built", TurnID: "turn_a", Turn: 1, Time: base.Add(3 * time.Second), Usage: &engine.TokenUsage{Input: 100, Output: 20}}},
		{Offset: 5, Event: engine.Event{Type: engine.TypeUser, Text: "ship it", TurnID: "turn_b", Turn: 2, Time: base.Add(4 * time.Second)}},
		{Offset: 6, Event: engine.Event{Type: engine.TypeToolUse, Tool: "shell", CallID: "c2", TurnID: "turn_b", Turn: 2, Time: base.Add(5 * time.Second)}},
	}
	if err := db.Commit(ctx, key, local.Step{Complete: true, Events: events, Meta: engine.SessionMeta{CWD: "/repo", Model: "session-model"}}); err != nil {
		t.Fatal(err)
	}
	service := newConversations(m, db)
	const ref = "codex:thread"

	summary, err := service.Read(ctx, ConversationRead{ID: ref, View: session.ViewSummary})
	if err != nil {
		t.Fatal(err)
	}
	if len(summary.Events) != 0 || len(summary.Turns) != 2 {
		t.Fatalf("summary = %+v", summary)
	}
	if summary.Turns[0].Key != "id:turn_a" || summary.Turns[0].User != "build it" ||
		summary.Turns[0].Reply != "built" || summary.Turns[0].Tools != 1 {
		t.Fatalf("first summary = %+v", summary.Turns[0])
	}
	if summary.Turns[1].Status != "running" {
		t.Fatalf("unfinished turn = %+v", summary.Turns[1])
	}
	if byModel := summary.Turns[0].Cost.ByModel; len(byModel) != 1 || byModel[0].Model != "session-model" {
		t.Fatalf("usage did not use the session model: %+v", summary.Turns[0].Cost)
	}

	turn, err := service.Read(ctx, ConversationRead{ID: ref, View: session.ViewTurn, TurnKey: summary.Turns[0].Key})
	if err != nil {
		t.Fatal(err)
	}
	if turn.Turn == nil || turn.Turn.Key != "id:turn_a" || len(turn.Turn.Blocks) == 0 || len(turn.Events) != 0 {
		t.Fatalf("turn view = %+v", turn)
	}

	// A small window holds only turn_b. The turn view still opens turn_a by
	// reading that turn from the canonical history, with its real position.
	old, err := service.Read(ctx, ConversationRead{ID: ref, View: session.ViewTurn, TurnKey: summary.Turns[0].Key, Tail: 1})
	if err != nil {
		t.Fatal(err)
	}
	if old.Turn == nil || old.Turn.Key != "id:turn_a" || old.Turn.Index != 1 {
		t.Fatalf("aged-out turn = %+v", old.Turn)
	}
	if len(old.Turn.Blocks) < 2 || old.Turn.Blocks[0].Text != "build it" || old.Turn.Blocks[len(old.Turn.Blocks)-1].Text != "built" {
		t.Fatalf("aged-out turn blocks = %+v", old.Turn.Blocks)
	}

	if _, err = service.Read(ctx, ConversationRead{ID: ref, View: session.ViewTurn, TurnKey: "id:missing"}); err == nil {
		t.Fatal("a turn outside the window was returned")
	}
}

// A settled run was verified once; a restart must not snapshot it again just
// to learn the log has not moved.
func TestReclaimCheckSurvivesRestart(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	m, err := session.NewManager(session.Options{StateDir: root})
	if err != nil {
		t.Fatal(err)
	}
	db, err := local.Open(root, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	key := local.Key{Engine: "claude", NativeID: "native"}
	if err = db.Commit(ctx, key, local.Step{Complete: true, Events: []store.Event{
		{Offset: 1, Event: engine.Event{Type: engine.TypeUser, Text: "native turn"}},
	}}); err != nil {
		t.Fatal(err)
	}
	const managed = "abcdefabcdefabcdefabcdef"
	dir := filepath.Join(root, managed)
	if err = os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run := session.Session{ID: managed, Engine: key.Engine, NativeID: key.NativeID, ResumedFrom: key.NativeID,
		Status: session.StatusCompleted, TurnID: "turn", Created: now, Updated: now}
	raw, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "metadata.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "events.jsonl")
	log, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.NewEncoder(log).Encode(engine.Event{Time: now, Type: engine.TypeUser, Text: "worker turn"}); err != nil {
		t.Fatal(err)
	}
	log.Close()

	service := newConversations(m, db)
	if err = service.reclaimSettled(ctx); err != nil {
		t.Fatal(err)
	}
	saved, ok, err := db.ReclaimCheck(ctx, managed)
	if err != nil || !ok || saved.LogSize == 0 {
		t.Fatalf("verified position was not stored: %+v, %v, %v", saved, ok, err)
	}
	restarted := newConversations(m, db)
	check, err := restarted.reclaimCheck(ctx, managed)
	if err != nil || check.tip != saved.Tip || check.log.Size != saved.LogSize ||
		check.log.LogModified != saved.LogModified || check.log.ResultsModified != saved.ResultsModified {
		t.Fatalf("position after restart = %+v, %v", check, err)
	}

	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err = restarted.reclaimSettled(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok, err = db.ReclaimCheck(ctx, managed); err != nil || ok {
		t.Fatalf("check outlived its log: %v, %v", ok, err)
	}
}

func TestCodexConversationFollowsNativeActivityAfterManagedCompletion(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "state")
	m, err := session.NewManager(session.Options{StateDir: root})
	if err != nil {
		t.Fatal(err)
	}
	db, err := local.Open(root, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	at := time.Now().Add(-time.Minute)
	run := session.Session{
		ID: "1234567890abcdef12345678", Engine: "codex", NativeID: "native", ResumedFrom: "native",
		Status: session.StatusCompleted, TurnID: "turn_previous", Created: at, Updated: at,
	}
	dir := filepath.Join(root, run.ID)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "metadata.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	c := newConversations(m, db)
	key := local.Key{Engine: "codex", NativeID: "native"}
	for _, step := range []struct {
		state, want string
	}{
		{engine.StateOpen, store.StatusInProgress},
		{engine.StateDone, store.StatusCompleted},
	} {
		err := db.Commit(ctx, key, local.Step{Complete: true, Updated: at.Add(time.Second),
			Meta: engine.SessionMeta{CWD: root, State: step.state}})
		if err != nil {
			t.Fatal(err)
		}
		page, err := c.Read(ctx, ConversationRead{ID: "codex:native", Raw: true})
		if err != nil || page.Status != step.want {
			t.Fatalf("native %s: conversation %s, want %s, err %v", step.state, page.Status, step.want, err)
		}
		rows, _, err := m.ListMerged(ctx, db, session.ListOptions{})
		if err != nil || len(rows) != 1 || rows[0].Status != step.want {
			t.Fatalf("native %s: sidebar rows %+v, want %s, err %v", step.state, rows, step.want, err)
		}
	}
}

func TestCodexQueueLateDeliverySupersedesUnconfirmedError(t *testing.T) {
	at := time.Now()
	worker := []observedEvent{
		{source: "worker-user", event: engine.Event{Type: engine.TypeUser, TurnID: "turn_queue", Time: at, Text: "question"}},
		{source: "worker-queue", event: engine.Event{Type: engine.TypeNotice, Kind: engine.NoticeWriterBusy,
			TurnID: "turn_queue", Time: at.Add(time.Second), Text: "已加入 Codex 队列，等待原会话执行。"}},
		{source: "worker-error", event: engine.Event{Type: engine.TypeError, TurnID: "turn_queue",
			Time: at.Add(19 * time.Second), Text: "暂时无法确认 Codex 队列或原会话中的消息状态，请在原会话核对。"}},
	}
	native := []observedEvent{
		{source: "native-user", offset: 100, event: engine.Event{Type: engine.TypeUser, Time: at.Add(73 * time.Second), Text: "question"}},
		{source: "native-reply", event: engine.Event{Type: engine.TypeAssistant, Time: at.Add(80 * time.Second), Text: "answer"}},
	}
	got := reconcileConversation(native, worker, session.Session{Engine: "codex", Status: session.StatusFailed,
		TurnID: "turn_queue", Updated: worker[2].event.Time}, &nativeEvidence{queueClientID: func(offset int64) string {
		if offset == 100 {
			return "oneagent-turn_queue"
		}
		return ""
	}})
	var users, replies int
	for _, row := range got {
		switch row.Event.Type {
		case engine.TypeError:
			t.Fatalf("stale error survived confirmed delivery: %+v", row)
		case engine.TypeUser:
			users++
		case engine.TypeAssistant:
			replies++
		}
	}
	if users != 1 || replies != 1 {
		t.Fatalf("got %d users and %d replies, want one each", users, replies)
	}
}

func TestCodexClientMessageIDsKeepIdenticalSendsSeparateAcrossOrder(t *testing.T) {
	at := time.Now()
	first, second := engine.CodexClientMessageID("first"), engine.CodexClientMessageID("second")
	worker := []observedEvent{
		{source: "w1", event: engine.Event{Type: engine.TypeUser, TurnID: "first", ClientMessageID: first, Time: at, Text: "repeat"}},
		{source: "w2", event: engine.Event{Type: engine.TypeUser, TurnID: "second", ClientMessageID: second, Time: at.Add(time.Second), Text: "repeat"}},
	}
	native := []observedEvent{
		{source: "n2", offset: 8, event: engine.Event{Type: engine.TypeUser, ClientMessageID: second, Time: at.Add(10 * time.Second), Text: "repeat"}},
		{source: "n1", offset: 16, event: engine.Event{Type: engine.TypeUser, ClientMessageID: first, Time: at.Add(20 * time.Second), Text: "repeat"}},
	}
	got := reconcileConversation(native, worker, session.Session{Engine: "codex"}, &nativeEvidence{queueClientID: func(offset int64) string {
		t.Fatalf("persisted client IDs should not reopen the rollout at %d", offset)
		return ""
	}})
	if len(got) != 2 || got[0].NativeLink == nil || got[0].NativeLink.Offset != 16 ||
		got[1].NativeLink == nil || got[1].NativeLink.Offset != 8 || got[0].Event.MessageID == got[1].Event.MessageID {
		t.Fatalf("expected two independent messages matched by ID, got %+v", got)
	}
}

func TestConversationOpensOldClaudeTurnByCanonicalAndLegacyKeys(t *testing.T) {
	f, db := newTestFleet(t, nil)
	ctx := t.Context()
	key := local.Key{Engine: "claude", NativeID: "historic"}
	id := "claude:historic"
	f.routes[id] = fleetRoute{kind: fleetLocal, engine: key.Engine, native: key.NativeID}
	at := time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC)
	events := []store.Event{
		{Offset: 10, Event: engine.Event{Type: engine.TypeUser, Text: "old question", Time: at}},
		{Offset: 20, Event: engine.Event{Type: engine.TypeAssistant, Text: "old answer", Time: at.Add(time.Second)}},
		{Offset: 30, Event: engine.Event{Type: engine.TypeUser, Text: "new question", Time: at.Add(time.Hour)}},
		{Offset: 40, Event: engine.Event{Type: engine.TypeAssistant, Text: "new answer", Time: at.Add(time.Hour + time.Second)}},
	}
	if err := db.Commit(ctx, key, local.Step{Complete: true, Events: events, Meta: engine.SessionMeta{CWD: "/repo"}}); err != nil {
		t.Fatal(err)
	}
	latest, err := f.ReadWindow(ctx, id, 2, false)
	if err != nil || len(latest.Events) != 2 || latest.Previous == 0 {
		t.Fatalf("latest page: %+v %v", latest, err)
	}
	older, err := f.ReadEarlier(ctx, id, latest.Previous, 2)
	if err != nil || len(older.Events) != 2 {
		t.Fatalf("older page: %+v %v", older, err)
	}
	canonical := "id:" + older.Events[0].TurnID
	// A summary boundary through the old round keeps the complete prompt and reply.
	for _, cursor := range []int64{latest.Previous, 0} {
		tail := 1
		if cursor == 0 {
			tail = 3
		}
		page, err := f.conversations.Read(ctx, ConversationRead{ID: id, View: session.ViewSummary, Tail: tail, Before: cursor})
		if err != nil || len(page.Turns) == 0 || page.Turns[0].Key != canonical ||
			page.Turns[0].User != "old question" || page.Turns[0].Reply != "old answer" || !page.Turns[0].Started.Equal(at) {
			t.Fatalf("clipped summary %d: %+v %v", cursor, page.Turns, err)
		}
	}
	for _, lookup := range []string{
		canonical,
		"id:history_" + older.Events[0].MessageID,
		"id:history_" + older.Events[1].MessageID,
	} {
		page, err := f.conversations.Read(ctx, ConversationRead{ID: id, View: session.ViewTurn, Tail: 1, TurnKey: lookup})
		if err != nil || page.Turn == nil || page.Turn.Key != canonical || page.Turn.Order != 1 ||
			len(page.Turn.Blocks) != 2 || page.Turn.Blocks[0].Text != "old question" || page.Turn.Blocks[1].Text != "old answer" {
			t.Fatalf("lookup %q: turn=%+v error=%v", lookup, page.Turn, err)
		}
	}
	if newTurn := latest.Events[1]; newTurn.TurnOrder != 2 || newTurn.Position != 4 || newTurn.TurnID == older.Events[0].TurnID {
		t.Fatalf("tail has a page-local ordinal: %+v", newTurn)
	}
}

func TestConversationAgySteeredTurnDoesNotDuplicateOrReorder(t *testing.T) {
	at := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	native := []observedEvent{
		{source: "n/1/0", event: engine.Event{Type: engine.TypeUser, Text: "initial task", Time: at.Add(time.Second)}},
		{source: "n/2/0", event: engine.Event{Type: engine.TypeThinking, Text: "step one", Time: at.Add(2 * time.Second)}},
		{source: "n/3/0", event: engine.Event{Type: engine.TypeUser, Text: "actually focus on B", Time: at.Add(5 * time.Second)}},
		{source: "n/4/0", event: engine.Event{Type: engine.TypeAssistant, Text: "done with B", Time: at.Add(8 * time.Second)}},
	}
	worker := []observedEvent{
		{source: "w/run/1", event: engine.Event{Type: engine.TypeUser, Text: "initial task", Time: at, TurnID: "turn_1"}},
		{source: "w/run/2", event: engine.Event{Type: engine.TypeThinking, Text: "step one", Time: at.Add(3 * time.Second), TurnID: "turn_1"}},
		{source: "w/run/3", event: engine.Event{Type: engine.TypeUser, Text: "actually focus on B", Time: at.Add(5 * time.Second), TurnID: "turn_1"}},
		{source: "w/run/4", event: engine.Event{Type: engine.TypeAssistant, Text: "done with B", Time: at.Add(10 * time.Second), TurnID: "turn_1"}},
	}
	got := reconcileConversation(native, worker, session.Session{Engine: "agy", TurnID: "turn_1", Status: session.StatusCompleted, Updated: at.Add(12 * time.Second)}, nil)
	if len(got) != 4 {
		t.Fatalf("merged %d events, want 4 without duplicating steered tail: %+v", len(got), got)
	}
	for i, wantType := range []string{engine.TypeUser, engine.TypeThinking, engine.TypeUser, engine.TypeAssistant} {
		if got[i].Event.Type != wantType || got[i].Event.TurnID != "turn_1" || len(got[i].Sources) != 2 {
			t.Fatalf("event[%d] = %+v, want matched %s in turn_1", i, got[i], wantType)
		}
	}
}

func TestConversationAgyKeepsTurnContiguousAcrossTimestampSkew(t *testing.T) {
	at := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	// Native turn 1 has a native-only notice/usage with an earlier CreatedAt,
	// and native turn 2 begins slightly before worker's flushed assistant time.
	native := []observedEvent{
		{source: "n/1/0", event: engine.Event{Type: engine.TypeUser, Text: "turn one", Time: at}},
		{source: "n/2/0", event: engine.Event{Type: engine.TypeUsage, UsageID: "step-1", Usage: &engine.TokenUsage{Input: 100}, Time: at.Add(-500 * time.Millisecond)}},
		{source: "n/3/0", event: engine.Event{Type: engine.TypeAssistant, Text: "reply one", Time: at.Add(4 * time.Second)}},
		{source: "n/4/0", event: engine.Event{Type: engine.TypeUser, Text: "turn two", Time: at.Add(8 * time.Second)}},
		{source: "n/5/0", event: engine.Event{Type: engine.TypeAssistant, Text: "reply two", Time: at.Add(9 * time.Second)}},
	}
	worker := []observedEvent{
		{source: "w/run/1", event: engine.Event{Type: engine.TypeUser, Text: "turn one", Time: at.Add(200 * time.Millisecond), TurnID: "turn_1"}},
		{source: "w/run/2", event: engine.Event{Type: engine.TypeAssistant, Text: "reply one", Time: at.Add(10 * time.Second), TurnID: "turn_1"}},
	}
	got := reconcileConversation(native, worker, session.Session{Engine: "agy", TurnID: "turn_1", Status: session.StatusCompleted, Updated: at.Add(11 * time.Second)}, nil)
	if len(got) != 5 {
		t.Fatalf("merged %d events, want 5: %+v", len(got), got)
	}
	// Turn 1's opening prompt, native usage, and reply stay contiguous before Turn 2.
	if got[0].Event.Text != "turn one" || got[1].Event.Type != engine.TypeUsage || got[1].Event.TurnID != "turn_1" ||
		got[2].Event.Text != "reply one" || got[3].Event.Text != "turn two" || got[4].Event.Text != "reply two" {
		t.Fatalf("turns interleaved across timestamp skew: %+v", got)
	}
}

func TestConversationAgyMergesNativeExtrasInFileOrder(t *testing.T) {
	at := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	native := []observedEvent{
		{source: "n/1/0", event: engine.Event{Type: engine.TypeUser, Text: "run a check", Time: at}},
		{source: "n/2/0", event: engine.Event{Type: engine.TypeToolUse, Tool: "run_command", Time: at.Add(9 * time.Second)}},
		{source: "n/3/0", event: engine.Event{Type: engine.TypeToolResult, Output: "ok", Time: at.Add(time.Second)}},
		{source: "n/4/0", event: engine.Event{Type: engine.TypeAssistant, Text: "done", Time: at.Add(3 * time.Second)}},
		{source: "n/5/0", event: engine.Event{Type: engine.TypeUsage, UsageID: "step-1", Time: at.Add(2 * time.Second)}},
	}
	worker := []observedEvent{
		{source: "w/run/1", event: engine.Event{Type: engine.TypeUser, Text: "run a check", Time: at, TurnID: "turn"}},
		{source: "w/run/2", event: engine.Event{Type: engine.TypeThinking, Text: "checking", Time: at.Add(7 * time.Second), TurnID: "turn"}},
		{source: "w/run/3", event: engine.Event{Type: engine.TypeAssistant, Text: "done", Time: at.Add(5 * time.Second), TurnID: "turn"}},
	}
	merged := reconcileConversation(native, worker, session.Session{Engine: "agy", TurnID: "turn", Status: session.StatusCompleted}, nil)
	var nativeOrder, workerOrder []string
	for _, event := range merged {
		for _, source := range event.Sources {
			if source[0] == 'n' {
				nativeOrder = append(nativeOrder, source)
			} else {
				workerOrder = append(workerOrder, source)
			}
		}
	}
	if want := []string{"n/1/0", "n/2/0", "n/3/0", "n/4/0", "n/5/0"}; !reflect.DeepEqual(nativeOrder, want) {
		t.Errorf("native order = %v, want %v", nativeOrder, want)
	}
	if want := []string{"w/run/1", "w/run/2", "w/run/3"}; !reflect.DeepEqual(workerOrder, want) {
		t.Errorf("worker order = %v, want %v", workerOrder, want)
	}
}

func TestConversationAgyActiveTurnGatesNativeRows(t *testing.T) {
	at := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	latest := session.Session{Engine: "agy", TurnID: "active", Status: session.StatusInProgress}
	previous := observedEvent{source: "n/1/0", event: engine.Event{Type: engine.TypeUser, Text: "previous prompt", Time: at.Add(-10 * time.Second)}}
	nativeActive := observedEvent{source: "n/3/0", event: engine.Event{Type: engine.TypeUser, Text: "active prompt", Time: at.Add(-time.Second)}}
	workerActive := observedEvent{source: "w/run/1", event: engine.Event{Type: engine.TypeUser, Text: "active prompt", Time: at, TurnID: "active"}}
	for _, tc := range []struct {
		name           string
		native, worker []observedEvent
		want           []string
	}{
		{
			name: "matched uses the native index",
			native: []observedEvent{
				previous,
				{source: "n/2/0", event: engine.Event{Type: engine.TypeAssistant, Text: "previous reply", Time: at.Add(5 * time.Second)}},
				nativeActive,
				{source: "n/4/0", event: engine.Event{Type: engine.TypeThinking, Text: "checking", Time: at.Add(time.Second)}},
				{source: "n/5/0", event: engine.Event{Type: engine.TypeUser, Text: "later prompt", Time: at.Add(-4 * time.Second)}},
			},
			worker: []observedEvent{workerActive, {source: "w/run/2", event: engine.Event{Type: engine.TypeThinking, Text: "checking", Time: at.Add(2 * time.Second), TurnID: "active"}}},
			want:   []string{"previous prompt", "previous reply", "active prompt", "checking"},
		},
		{
			name:   "unmatched allows for a skewed native prompt",
			native: []observedEvent{previous, nativeActive},
			worker: []observedEvent{workerActive},
			want:   []string{"previous prompt", "active prompt"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var texts []string
			for _, row := range reconcileConversation(tc.native, tc.worker, latest, nil) {
				texts = append(texts, row.Event.Text)
			}
			if !reflect.DeepEqual(texts, tc.want) {
				t.Fatalf("conversation = %v, want %v", texts, tc.want)
			}
		})
	}
}

func TestConversationAgyCorroboratesPromptByUnnamedToolUse(t *testing.T) {
	at := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	native := []observedEvent{
		{source: "n/1/0", event: engine.Event{Type: engine.TypeUser, Text: "check git status", Time: at}},
		{source: "n/2/0", event: engine.Event{Type: engine.TypeToolUse, Tool: "run_command", Summary: "git status", Time: at.Add(time.Second)}},
		{source: "n/3/0", event: engine.Event{Type: engine.TypeAssistant, Text: "truncated reply", Time: at.Add(3 * time.Second)}},
	}
	worker := []observedEvent{
		{source: "w/run/1", event: engine.Event{Type: engine.TypeUser, Text: "check git status", Time: at.Add(200 * time.Millisecond), TurnID: "turn_1"}},
		{source: "w/run/2", event: engine.Event{Type: engine.TypeToolUse, Tool: "run_command", CallID: "call_1", Summary: "git status", Time: at.Add(2 * time.Second), TurnID: "turn_1"}},
		{source: "w/run/3", event: engine.Event{Type: engine.TypeAssistant, Text: "full worker reply", Time: at.Add(4 * time.Second), TurnID: "turn_1"}},
	}
	got := reconcileConversation(native, worker, session.Session{Engine: "agy", TurnID: "turn_1", Status: session.StatusCompleted, Updated: at.Add(5 * time.Second)}, nil)
	if len(got) != 3 || len(got[0].Sources) != 2 || got[2].Event.Text != "full worker reply" {
		t.Fatalf("AGY tool-corroborated turn duplicated or failed to link: %+v", got)
	}
}

func TestContextSnapshotPreservesNativeBilling(t *testing.T) {
	at := time.Now().UTC()
	native := []observedEvent{
		{source: "n/1/0", event: engine.Event{Type: engine.TypeUser, Text: "hello", ClientMessageID: "oneagent-test", Time: at}},
		{source: "n/2/0", event: engine.Event{Type: engine.TypeUsage, Usage: &engine.TokenUsage{Input: 100}, Time: at.Add(time.Second)}},
	}
	worker := []observedEvent{
		{source: "w/run/1", event: engine.Event{Type: engine.TypeUser, Text: "hello", ClientMessageID: "oneagent-test", TurnID: "t", Time: at}},
		{source: "w/run/2", event: engine.Event{Type: engine.TypeUsage, Kind: engine.ContextSnapshotKind, Input: []byte(`{"window":1000,"tokens":50}`), TurnID: "t", Time: at.Add(2 * time.Second)}},
	}
	got := reconcileConversation(native, worker, session.Session{Engine: "codex", TurnID: "t", Status: session.StatusCompleted, Updated: at.Add(3 * time.Second)}, nil)
	if len(got) != 3 || got[1].Event.Usage == nil || got[1].Event.Usage.Input != 100 || got[2].Event.Usage != nil {
		t.Fatalf("unexpected merge %+v", got)
	}
}

func TestReconcileConversationBoundedIgnoresNativeEventsAfterNextChainAt(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	nextChainAt := t0.Add(10 * time.Second)
	worker := []observedEvent{
		{source: "w/runA/1", event: engine.Event{Type: engine.TypeUser, Text: "same prompt", Time: t0, Turn: 1, TurnID: "turn_a1"}},
		{source: "w/runA/2", event: engine.Event{Type: engine.TypeAssistant, Text: "same reply", Time: t0.Add(20 * time.Second), Turn: 1, TurnID: "turn_a1"}},
	}
	native := []observedEvent{
		{source: "n/500/0", offset: 500, index: 0, event: engine.Event{Type: engine.TypeUser, Text: "same prompt", Time: t0.Add(12 * time.Second), MessageID: "msg-B-user"}},
		{source: "n/600/0", offset: 600, index: 0, event: engine.Event{Type: engine.TypeAssistant, Text: "same reply", Time: t0.Add(13 * time.Second), MessageID: "msg-B-asst"}},
	}
	latest := session.Session{Engine: "codex", TurnID: "turn_a1", Status: session.StatusCompleted, Updated: t0.Add(20 * time.Second)}
	got := reconcileConversationBounded(native, worker, latest, t0, nextChainAt, nil)
	if len(got) != 2 {
		t.Fatalf("got %d events, want 2 worker events only: %+v", len(got), got)
	}
	for _, ev := range got {
		if ev.Event.MessageID != "" {
			t.Fatalf("chain A matched subsequent chain B native MessageID %q: %+v", ev.Event.MessageID, ev)
		}
		if ev.NativeLink != nil {
			t.Fatalf("chain A attached subsequent chain B NativeLink %+v: %+v", ev.NativeLink, ev)
		}
		for _, src := range ev.Sources {
			if strings.HasPrefix(src, "n/") {
				t.Fatalf("chain A pulled subsequent chain B native source %q: %+v", src, ev)
			}
		}
	}
	// Same-timestamp roots (rootCreated == nextChainAt == t0): a native event at
	// exact boundary t0 must also be excluded from chain A (neither unmatched nor
	// matched to A's worker turn).
	nativeAtBoundary := []observedEvent{
		{source: "n/700/0", offset: 700, index: 0, event: engine.Event{Type: engine.TypeUser, Text: "same prompt", Time: t0, MessageID: "msg-B-boundary-user"}},
		{source: "n/800/0", offset: 800, index: 0, event: engine.Event{Type: engine.TypeAssistant, Text: "same reply", Time: t0, MessageID: "msg-B-boundary-asst"}},
		{source: "n/900/0", offset: 900, index: 0, event: engine.Event{Type: engine.TypeAssistant, Text: "unmatched B boundary", Time: t0, MessageID: "msg-B-boundary-only"}},
	}
	gotSameTS := reconcileConversationBounded(nativeAtBoundary, worker, latest, t0, t0, nil)
	if len(gotSameTS) != 2 {
		t.Fatalf("same-timestamp boundary leaked native event into chain A: %+v", gotSameTS)
	}
	for _, ev := range gotSameTS {
		if ev.Event.MessageID != "" || ev.NativeLink != nil {
			t.Fatalf("same-timestamp boundary matched chain B native event into chain A: %+v", ev)
		}
		if strings.Contains(ev.Event.Text, "unmatched B boundary") {
			t.Fatalf("same-timestamp boundary emitted chain B event into chain A: %+v", ev)
		}
	}
}

func TestClaudeNativeAndManagedSteers(t *testing.T) {
	at := time.Now().UTC()
	native := []observedEvent{
		{source: "n/1/0", event: engine.Event{Type: engine.TypeUser, Text: "start", Time: at}},
		{source: "n/2/0", event: engine.Event{Type: engine.TypeUser, Kind: engine.UserSteer, Text: "start", Time: at.Add(time.Second)}},
		{source: "n/3/0", event: engine.Event{Type: engine.TypeUser, Kind: engine.UserSteer, Text: "status", Time: at.Add(2 * time.Second)}},
		{source: "n/4/0", event: engine.Event{Type: engine.TypeUser, Kind: engine.UserSteer, Text: "status", Time: at.Add(3 * time.Second)}},
		{source: "n/5/0", event: engine.Event{Type: engine.TypeAssistant, Text: "answer", Time: at.Add(4 * time.Second)}},
	}
	worker := []observedEvent{
		{source: "w/run/1", event: engine.Event{Type: engine.TypeUser, Text: "start", Time: at, TurnID: "turn"}},
		{source: "w/run/2", event: engine.Event{Type: engine.TypeUser, Text: "status", Time: at.Add(2 * time.Second), TurnID: "turn"}},
		{source: "w/run/3", event: engine.Event{Type: engine.TypeAssistant, Text: "answer", Time: at.Add(4 * time.Second), TurnID: "turn"}},
	}
	got := reconcileConversation(native, worker, session.Session{Engine: "claude", TurnID: "turn", Status: session.StatusCompleted, Updated: at.Add(5 * time.Second)}, nil)
	if len(got) != len(native) {
		t.Fatalf("lost or duplicated steers: %+v", got)
	}
	for i, item := range got {
		if item.Event.Text != native[i].event.Text || item.Event.TurnID != "turn" {
			t.Fatalf("out of turn: %+v", got)
		}
	}
}

func TestPublishedOrderedSummaryPagesWholeOversizedTurns(t *testing.T) {
	machine := newMachine(t, nil, "test")
	service := newConversations(machine.d.sessions, machine.d.db)
	ctx := t.Context()
	ref := store.Ref{Engine: "codex", NativeID: "oversized-turns"}
	id := "codex:" + ref.NativeID
	reply := strings.Repeat("文", 180000) + "尾"
	now := time.Now().UTC()
	var events []local.ConversationEvent
	for _, key := range []string{"first", "middle", "last"} {
		events = append(events,
			local.ConversationEvent{Sources: []string{key + "-u"}, Event: engine.Event{Type: engine.TypeUser, TurnID: key, Text: key, Time: now}},
			local.ConversationEvent{Sources: []string{key + "-a"}, Event: engine.Event{Type: engine.TypeAssistant, TurnID: key, Text: reply, Time: now.Add(time.Second)}},
		)
		now = now.Add(2 * time.Second)
	}
	if _, err := machine.d.db.PublishConversation(ctx, id, ref, local.CollectedPosition{}, events); err != nil {
		t.Fatal(err)
	}
	query := ConversationRead{ID: id, View: session.ViewSummary, Published: true, IncludeReplies: true}
	for _, key := range []string{"last", "middle", "first"} {
		page, err := service.Read(ctx, query)
		if err != nil || len(page.Turns) != 1 || page.HasEarlier != (key != "first") {
			t.Fatalf("page for %s: %d turns, earlier %t, %v", key, len(page.Turns), page.HasEarlier, err)
		}
		row := page.Turns[0]
		if row.ID != key || len(row.Blocks) != 2 || row.Blocks[0].Text != key || row.Blocks[1].Text != reply || row.ReplyTruncated {
			t.Fatalf("expected complete %s, got %s with %d blocks", key, row.ID, len(row.Blocks))
		}
		query.Before = page.Previous
	}
}
