package coordinator

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

func TestKeyedSendSurvivesCoordinatorUpgrade(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	const machine = "gpu"
	command := store.Command{Kind: "send_message", Text: "first", RequestKey: "same-request"}
	data, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	old, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if _, err = old.db.ExecContext(ctx, `DROP INDEX command_request_key;
		CREATE INDEX command_request ON commands(machine,json_extract(body,'$.request_key'))
		WHERE json_extract(body,'$.kind')='run'`); err != nil {
		t.Fatal(err)
	}
	inserted, err := old.db.ExecContext(ctx, insertCommand, machine, data, time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	id, err := inserted.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	old.Close()

	db, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if retry, err := db.Enqueue(ctx, machine, command); err != nil || retry != id {
		t.Fatalf("retry = %d, %v; want existing command %d", retry, err, id)
	}
	changed := command
	changed.Text = "different"
	if _, err = db.Enqueue(ctx, machine, changed); !errors.Is(err, store.ErrRequestConflict) {
		t.Fatalf("changed payload = %v; want conflict", err)
	}
	changed = command
	changed.Kind = "run"
	if _, err = db.Enqueue(ctx, machine, changed); !errors.Is(err, store.ErrRequestConflict) {
		t.Fatalf("changed kind = %v; want conflict", err)
	}
	if claimed, _, err := db.Claim(ctx, machine); err != nil || claimed != id {
		t.Fatalf("claim = %d, %v; want %d", claimed, err, id)
	}
	if duplicate, _, err := db.Claim(ctx, machine); err != nil || duplicate != 0 {
		t.Fatalf("duplicate command = %d, %v", duplicate, err)
	}
}

func TestUpgradeBackfillsEventSourceGeneration(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	path := filepath.Join(dir, "gateway.db")
	u := url.URL{Scheme: "file", Path: path}
	rawDB, err := sql.Open("sqlite", u.String()+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a Round 31 database before events.source_generation existed.
	if _, err := rawDB.ExecContext(ctx, `
		CREATE TABLE sessions(ref TEXT PRIMARY KEY,machine TEXT NOT NULL,body BLOB NOT NULL);
		CREATE TABLE session_generation_floors(ref TEXT PRIMARY KEY,min_generation INTEGER NOT NULL DEFAULT 0);
		CREATE TABLE events(id INTEGER PRIMARY KEY AUTOINCREMENT,ref TEXT NOT NULL,pos INTEGER NOT NULL,idx INTEGER NOT NULL,body BLOB NOT NULL,UNIQUE(ref,pos,idx));
	`); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	ref := store.Ref{Machine: "mac", Engine: "codex", NativeID: "upgrade-gen4"}
	sess := store.Session{Ref: ref, CWD: "/repo", Updated: now, SourceGeneration: 4}
	sessBody, _ := json.Marshal(sess)
	origEv := engine.Event{Time: now, Type: engine.TypeAssistant, Text: "confirmed gen4"}
	evBody, _ := json.Marshal(origEv)
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO sessions(ref, machine, body) VALUES(?,?,?)`, ref.String(), ref.Machine, sessBody); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO events(ref, pos, idx, body) VALUES(?,?,?,?)`, ref.String(), 10, 0, evBody); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	rawDB.Close()

	db, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Delayed gen-4 request with different text must NOT overwrite confirmed gen-4 event.
	staleEv := engine.Event{Time: now, Type: engine.TypeAssistant, Text: "delayed gen4 overwrite"}
	if revised, err := db.WriteBatchWithRevision(ctx, sess, []store.Event{{Offset: 10, Index: 0, Event: staleEv}}); err != nil {
		t.Fatalf("delayed gen-4 WriteBatch: %v", err)
	} else if revised {
		t.Fatalf("delayed gen-4 WriteBatch unexpectedly revised confirmed event")
	}
	got, _, err := db.ReadEvents(ctx, ref, 0, 0)
	if err != nil || len(got) != 1 || got[0].Text != "confirmed gen4" {
		t.Fatalf("delayed gen-4 overwrote upgraded event: %+v err=%v", got, err)
	}

	// Strictly higher gen-5 request MAY revise it, while leaving untouched events at gen-4 on reopen.
	sess5 := sess
	sess5.SourceGeneration = 5
	ev2 := engine.Event{Time: now, Type: engine.TypeAssistant, Text: "extra gen5"}
	if _, err := db.WriteBatchWithRevision(ctx, sess5, []store.Event{{Offset: 20, Index: 0, Event: ev2}}); err != nil {
		t.Fatal(err)
	}
	db.Close()

	// Reopening after upgrade must NOT bump untouched gen-4 event to gen-5.
	db2, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	rev5 := engine.Event{Time: now, Type: engine.TypeAssistant, Text: "legit gen5 revision"}
	if revised, err := db2.WriteBatchWithRevision(ctx, sess5, []store.Event{{Offset: 10, Index: 0, Event: rev5}}); err != nil || !revised {
		t.Fatalf("gen-5 revision after reopen failed: revised=%v err=%v", revised, err)
	}
	got, _, err = db2.ReadEvents(ctx, ref, 0, 0)
	if err != nil || len(got) != 2 || got[0].Text != "legit gen5 revision" {
		t.Fatalf("unexpected events after gen-5 revision: %+v err=%v", got, err)
	}
}

func TestCompactedInputJSONAndImportedFieldRevision(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	db, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	now := time.Now().UTC().Truncate(time.Second)
	ref := store.Ref{Machine: "mac", Engine: "codex", NativeID: "json-imported"}
	row := store.Session{Ref: ref, CWD: "/repo", Updated: now, SourceGeneration: 1}
	indentedInput := json.RawMessage("{\n  \"cmd\": \"ls\",\n  \"flag\": true\n}")
	ev := engine.Event{
		Time:  now,
		Type:  engine.TypeToolUse,
		Tool:  "bash",
		Input: indentedInput,
	}
	if _, err := db.WriteBatchWithRevision(ctx, row, []store.Event{{Offset: 10, Index: 0, Event: ev}}); err != nil {
		t.Fatal(err)
	}
	// Backfilling Parts at the same generation with the same indented Input JSON must match SQLite's compacted copy.
	evWithParts := ev
	evWithParts.Parts = []engine.MessagePart{{Type: "image", AttachmentID: "att-1", Status: "ready"}}
	if revised, err := db.WriteBatchWithRevision(ctx, row, []store.Event{{Offset: 10, Index: 0, Event: evWithParts}}); err != nil || !revised {
		t.Fatalf("same-gen Parts backfill with indented Input failed: revised=%v err=%v", revised, err)
	}
	got, _, err := db.ReadEvents(ctx, ref, 0, 0)
	if err != nil || len(got) != 1 || len(got[0].Parts) != 1 || got[0].Parts[0].Status != "ready" {
		t.Fatalf("Parts backfill dropped after JSON compaction: %+v err=%v", got, err)
	}

	// Backfilling Parts at the same generation with unescaped HTML characters (<, >, &)
	// in Input JSON must match SQLite's json.Marshal-escaped copy.
	unescapedInput := json.RawMessage(`{"cmd": "cat < in.txt && echo yes > out.txt"}`)
	evHTML := engine.Event{
		Time:  now,
		Type:  engine.TypeToolUse,
		Tool:  "bash",
		Input: unescapedInput,
	}
	if _, err := db.WriteBatchWithRevision(ctx, row, []store.Event{{Offset: 20, Index: 0, Event: evHTML}}); err != nil {
		t.Fatal(err)
	}
	evHTMLParts := evHTML
	evHTMLParts.Parts = []engine.MessagePart{{Type: "image", AttachmentID: "att-html", Status: "ready"}}
	if revised, err := db.WriteBatchWithRevision(ctx, row, []store.Event{{Offset: 20, Index: 0, Event: evHTMLParts}}); err != nil || !revised {
		t.Fatalf("same-gen Parts backfill with unescaped < & > in Input failed: revised=%v err=%v", revised, err)
	}
	got, _, err = db.ReadEvents(ctx, ref, 0, 0)
	if err != nil || len(got) != 2 || len(got[1].Parts) != 1 || got[1].Parts[0].AttachmentID != "att-html" || got[1].Parts[0].Status != "ready" {
		t.Fatalf("Parts backfill dropped due to HTML escaping mismatch: %+v err=%v", got, err)
	}

	// Updating only Imported at a higher generation must trigger revision and preserve ready Parts.
	row2 := row
	row2.SourceGeneration = 2
	evImported := evWithParts
	evImported.Imported = true
	evImported.Parts = []engine.MessagePart{{Type: "image", AttachmentID: "att-1", Status: "missing"}}
	if revised, err := db.WriteBatchWithRevision(ctx, row2, []store.Event{{Offset: 10, Index: 0, Event: evImported}}); err != nil || !revised {
		t.Fatalf("higher-gen Imported-only update did not revise: revised=%v err=%v", revised, err)
	}
	got, _, err = db.ReadEvents(ctx, ref, 0, 0)
	if err != nil || len(got) != 2 || !got[0].Imported || len(got[0].Parts) != 1 || got[0].Parts[0].Status != "ready" {
		t.Fatalf("Imported revision lost field or ready Parts: %+v err=%v", got, err)
	}
}

func TestBrowseCleanupPreservesOtherCommands(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, kind := range []string{"browse_dirs", "turn_result", "send_message"} {
		id, err := db.Enqueue(ctx, "mac", store.Command{Kind: kind})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.ForgetTurnResult(ctx, id); err != nil {
			t.Fatal(err)
		}
		_, _, _, err = db.Result(ctx, id)
		if kind == "send_message" && err != nil || kind != "send_message" && !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("unexpected cleanup for %s: %v", kind, err)
		}
	}
}
