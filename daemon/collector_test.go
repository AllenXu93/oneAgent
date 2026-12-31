//go:build darwin || linux

package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/collect"
	"github.com/AllenXu93/oneAgent/pkg/workspace"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

func TestCodexV2InheritedHeaderRepairPreservesEventsAndExecution(t *testing.T) {
	for _, named := range []bool{false, true} {
		t.Run(fmt.Sprint("named=", named), func(t *testing.T) {
			a := newMachine(t, nil, "a")
			ctx := context.Background()
			id := "019a0000-0000-7000-8000-000000000011"
			path := filepath.Join(a.cfg.Collect.Dirs["codex"], "sessions", "rollout-"+id+".jsonl")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			header := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":"/worktree","parent_thread_id":"parent","agent_path":"/root/backend"}}`, id) + "\n"
			foreign := `{"type":"session_meta","payload":{"id":"parent","cwd":"/parent-project"}}` + "\n"
			user := "# Files mentioned by the user:\n\n" + strings.Repeat("attachment details\n", 30) + "\n## My request:\n修复分支隔离"
			message, _ := json.Marshal(map[string]any{"type": "response_item", "payload": map[string]any{"type": "message", "role": "user", "content": user}})
			body := header + foreign + string(message) + "\n"
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			key := local.Key{Engine: "codex", NativeID: id}
			st := local.Step{Path: path, Offset: int64(len(body)), Size: info.Size(), ModTime: info.ModTime(), Updated: info.ModTime(), Complete: true,
				Meta:   engine.SessionMeta{CWD: "/latest-execution", InitialCWD: "/parent-project", Title: engine.Title(user), TitleNamed: named, CodexMetadataVersion: 2, Model: "saved-model", State: engine.StateOpen, StateFromFile: engine.StateOpen, UsageTotal: true, UsageTotalLast: engine.TokenUsage{Input: 123}},
				Events: []store.Event{{Offset: int64(len(header) + len(foreign)), Event: engine.Event{Type: engine.TypeUser, Text: user}}},
			}
			if err = a.d.db.Commit(ctx, key, st); err != nil {
				t.Fatal(err)
			}
			ref := store.Ref{Engine: key.Engine, NativeID: id}
			before, last, err := a.d.db.ReadEvents(ctx, ref, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			a.sync()
			progress, err := a.d.db.Progress(ctx)
			if err != nil {
				t.Fatal(err)
			}
			have := progress[key]
			wantTitle := "修复分支隔离"
			if named {
				wantTitle = st.Meta.Title
			}
			if have.Meta.NativeID != id || have.Meta.ParentThreadID != "parent" || have.Meta.AgentPath != "/root/backend" || have.Meta.InitialCWD != "/worktree" || have.Meta.Title != wantTitle || have.Meta.CWD != st.Meta.CWD || have.Meta.Model != st.Meta.Model || have.Meta.State != st.Meta.State || have.Meta.UsageTotalLast.Input != 123 || have.Offset != st.Offset || have.Meta.CodexMetadataVersion != engine.CodexMetadataVersion {
				t.Fatalf("metadata repair changed execution or failed identity: %+v", have)
			}
			after, afterLast, err := a.d.db.ReadEvents(ctx, ref, 0, 0)
			if err != nil || !reflect.DeepEqual(before, after) || last != afterLast {
				t.Fatalf("repair replayed events: before=%+v after=%+v err=%v", before, after, err)
			}
			// Resume parsing after migration, where another copied header may appear.
			tail := foreign + `{"type":"turn_context","payload":{"cwd":"/next-execution"}}` + "\n"
			if err = os.WriteFile(path, []byte(body+tail), 0600); err != nil {
				t.Fatal(err)
			}
			meta := have.Meta
			_, _, err = collect.Read(collect.Source{Engine: "codex", NativeID: id, Path: path}, have.Offset, 100, &meta)
			if err != nil || meta.ParentThreadID != "parent" || meta.AgentPath != "/root/backend" || meta.InitialCWD != "/worktree" || meta.CWD != "/next-execution" {
				t.Fatalf("incremental identity: %+v %v", meta, err)
			}
		})
	}
}

// agy names a conversation after the first turn ends without writing its transcript,
// so a pass that skips the unchanged file must still take the new name.
func TestAgyTitleChangesWithoutAFileChange(t *testing.T) {
	a := newMachine(t, nil, "a")
	root := a.cfg.Collect.Dirs["agy"]
	path := filepath.Join(root, "brain", "s1", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	line := `{"source":"USER_EXPLICIT","type":"USER_INPUT","created_at":"2026-01-01T00:00:00Z","content":"hello"}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	// A session whose workspace is unknown is not stored at all.
	work := t.TempDir()
	registry, err := workspace.Open(a.state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Create("ws", work); err != nil {
		t.Fatal(err)
	}
	history := fmt.Sprintf(`{"conversationId":"s1","workspace":%q}`, work) + "\n"
	if err := os.WriteFile(filepath.Join(root, "history.jsonl"), []byte(history), 0600); err != nil {
		t.Fatal(err)
	}
	setAgySummary(t, root, "s1", "Casual Greeting", "hello")
	a.sync()
	ref := store.Ref{Engine: "agy", NativeID: "s1"}
	got, err := a.d.db.GetSession(context.Background(), ref)
	if err != nil || got.Title != "Casual Greeting" || got.Workspace != "ws" {
		t.Fatalf("title = %q, workspace = %q, err = %v", got.Title, got.Workspace, err)
	}
	if got.WorkspaceID != "name:ws" {
		t.Fatalf("workspace id = %q, want name:ws", got.WorkspaceID)
	}

	// Only the summaries database changes; the transcript keeps its size and time.
	setAgySummary(t, root, "s1", "Learning To Say Hi", "hello")
	a.sync()
	got, err = a.d.db.GetSession(context.Background(), ref)
	if err != nil || got.Title != "Learning To Say Hi" || got.Workspace != "ws" {
		t.Fatalf("after a rename: title = %q, workspace = %q, err = %v", got.Title, got.Workspace, err)
	}
}

// setAgySummary writes the one row agy keeps for a conversation, as its own process does.
func setAgySummary(t *testing.T, root, id, title, preview string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(root, "conversation_summaries.db")+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`CREATE TABLE IF NOT EXISTS conversation_summaries (conversation_id text, title text, preview text)`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`DELETE FROM conversation_summaries WHERE conversation_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO conversation_summaries VALUES (?, ?, ?)`, id, title, preview); err != nil {
		t.Fatal(err)
	}
}

// A turn that agy reports as running must go back to the file's state when it stops,
// even though the transcript did not change after the last read.
func TestAgyStateReturnsToTheFileWhenTheTurnEnds(t *testing.T) {
	a := newMachine(t, nil, "a")
	root := a.cfg.Collect.Dirs["agy"]
	path := filepath.Join(root, "brain", "s1", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	transcript := `{"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>hi</USER_REQUEST>"}` + "\n" +
		`{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"done"}` + "\n"
	if err := os.WriteFile(path, []byte(transcript), 0600); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	registry, err := workspace.Open(a.state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = registry.Create("ws", work); err != nil {
		t.Fatal(err)
	}
	history := fmt.Sprintf(`{"conversationId":"s1","workspace":%q}`, work) + "\n"
	if err := os.WriteFile(filepath.Join(root, "history.jsonl"), []byte(history), 0600); err != nil {
		t.Fatal(err)
	}

	setAgySummaryState(t, root, "s1", "CASCADE_RUN_STATUS_RUNNING", 1)
	a.sync()
	ref := store.Ref{Engine: "agy", NativeID: "s1"}
	got, err := a.d.db.GetSession(context.Background(), ref)
	if err != nil || got.State != engine.StateRunning || got.Workspace != "ws" {
		t.Fatalf("while running: state = %q, workspace = %q, err = %v", got.State, got.Workspace, err)
	}

	// Only the summaries database changes; the transcript keeps its size and time.
	setAgySummaryState(t, root, "s1", "CASCADE_RUN_STATUS_IDLE", 0)
	a.sync()
	got, err = a.d.db.GetSession(context.Background(), ref)
	if err != nil || got.State != engine.StateDone || got.Workspace != "ws" {
		t.Fatalf("after the turn: state = %q, workspace = %q, err = %v", got.State, got.Workspace, err)
	}
}

// setAgySummaryState writes the row agy keeps for a conversation, including the columns
// that say whether it is running now.
func setAgySummaryState(t *testing.T, root, id, status string, notIdle int) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(root, "conversation_summaries.db")+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`CREATE TABLE IF NOT EXISTS conversation_summaries (conversation_id text, title text, preview text, workspace_uris text, status text, not_fully_idle numeric)`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`DELETE FROM conversation_summaries WHERE conversation_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO conversation_summaries VALUES (?, 'State Test', '', '', ?, ?)`, id, status, notIdle); err != nil {
		t.Fatal(err)
	}
}

// Old progress is upgraded from the header without replaying events, moving the
// read cursor, changing the saved cwd, or re-uploading already acknowledged events.
func TestCodexHistoricalThreadMetadataOnlyRefresh(t *testing.T) {
	for _, tc := range []struct{ name, relationship, parent, path string }{
		{"child", `,"parent_thread_id":"parent","agent_path":"/root/worker"`, "parent", "/root/worker"},
		{"ordinary fork", `,"forked_from_id":"original","source":"vscode"`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newMachine(t, nil, "a")
			ctx := context.Background()
			id := "019a0000-0000-7000-8000-000000000001"
			path := filepath.Join(a.cfg.Collect.Dirs["codex"], "sessions", "rollout-"+id+".jsonl")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			// Native base instructions regularly exceed Scanner's default 64K token.
			header := `{"type":"session_meta","payload":{"cwd":"/header-cwd","base_instructions":"` + strings.Repeat("x", 70<<10) + `"` + tc.relationship + `}}` + "\n"
			body := header + `{"type":"response_item","payload":{"type":"message","role":"user","content":"hello"}}` + "\n"
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			key := local.Key{Engine: "codex", NativeID: id}
			st := local.Step{Path: path, Offset: int64(len(body)), Size: info.Size(), ModTime: info.ModTime(), Updated: info.ModTime(), Complete: true,
				Meta:   engine.SessionMeta{CWD: "/saved-cwd", Title: "saved title", Model: "saved-model", State: engine.StateDone},
				Events: []store.Event{{Offset: int64(len(header)), Event: engine.Event{Type: engine.TypeUser, Text: "hello"}}},
			}
			if tc.parent == "" {
				st.Meta.CodexMetadataVersion = 2
				st.Meta.InitialCWD, st.Meta.ParentThreadID, st.Meta.AgentPath = "/wrong", "wrong-parent", "/root/wrong-agent"
			}
			if err = a.d.db.Commit(ctx, key, st); err != nil {
				t.Fatal(err)
			}
			ref := store.Ref{Engine: key.Engine, NativeID: key.NativeID}
			before, last, err := a.d.db.ReadEvents(ctx, ref, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			dirty, err := a.d.db.Dirty(ctx)
			if err != nil || len(dirty) != 1 {
				t.Fatalf("dirty = %+v, %v", dirty, err)
			}
			if err = a.d.db.Uploaded(ctx, dirty[0], last, true); err != nil {
				t.Fatal(err)
			}
			a.sync()
			row, err := a.d.db.GetSession(ctx, ref)
			if err != nil || row.ParentThreadID != tc.parent || row.AgentPath != tc.path || row.Parent != "" || row.CWD != st.Meta.CWD || row.Title != st.Meta.Title || row.Model != st.Meta.Model {
				t.Fatalf("row = %+v, %v", row, err)
			}
			progress, err := a.d.db.Progress(ctx)
			if err != nil {
				t.Fatal(err)
			}
			have := progress[key]
			if have.Offset != st.Offset || have.Size != st.Size || !have.ModTime.Equal(st.ModTime) || have.Meta.CodexMetadataVersion != engine.CodexMetadataVersion || have.Meta.InitialCWD != "/header-cwd" {
				t.Fatalf("progress = %+v", have)
			}
			after, afterLast, err := a.d.db.ReadEvents(ctx, ref, 0, 0)
			if err != nil || !reflect.DeepEqual(before, after) || last != afterLast {
				t.Fatalf("events changed: before=%+v after=%+v last=%d/%d err=%v", before, after, last, afterLast, err)
			}
			dirty, err = a.d.db.Dirty(ctx)
			if err != nil || len(dirty) != 1 || dirty[0].Uploaded != last || dirty[0].Row.ParentThreadID != tc.parent {
				t.Fatalf("upload progress = %+v, %v", dirty, err)
			}
			generation := dirty[0].Gen
			a.sync()
			dirty, err = a.d.db.Dirty(ctx)
			if err != nil || len(dirty) != 1 || dirty[0].Gen != generation {
				t.Fatalf("header refreshed again: %+v, %v", dirty, err)
			}
		})
	}
}

func TestCodexProjectChangesWithoutReplayingRollout(t *testing.T) {
	a := newMachine(t, nil, "a")
	ctx := context.Background()
	root := a.cfg.Collect.Dirs["codex"]
	if err := os.MkdirAll(filepath.Join(root, "sessions"), 0700); err != nil {
		t.Fatal(err)
	}
	id := "019a0000-0000-7000-8000-000000000010"
	path := filepath.Join(root, "sessions", "rollout-"+id+".jsonl")
	body := `{"type":"session_meta","payload":{"cwd":"/initial","parent_thread_id":"parent","agent_path":"/root/child"}}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	native, err := sql.Open("sqlite", "file:"+filepath.Join(root, "state_5.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer native.Close()
	for _, statement := range []string{
		`CREATE TABLE projects (id TEXT PRIMARY KEY,name TEXT)`,
		`CREATE TABLE project_roots (project_id TEXT,position INTEGER,path TEXT)`,
		`CREATE TABLE threads (id TEXT PRIMARY KEY,project_id TEXT)`,
		`INSERT INTO projects VALUES ('first','First'),('second','Second')`,
		`INSERT INTO project_roots VALUES ('first',0,'/first'),('second',0,'/second')`,
		`INSERT INTO threads VALUES ('` + id + `','first')`,
	} {
		if _, err = native.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	key := local.Key{Engine: "codex", NativeID: id}
	st := local.Step{Path: path, Offset: int64(len(body)), Size: info.Size(), ModTime: info.ModTime(), Updated: info.ModTime(), Complete: true,
		Meta:   engine.SessionMeta{CWD: "/worktree/execution", Title: "Saved", CodexMetadataVersion: 1, ParentThreadID: "parent", AgentPath: "/root/child", UsageTotal: true, UsageTotalLast: engine.TokenUsage{Input: 123}},
		Events: []store.Event{{Event: engine.Event{Type: engine.TypeUser, Text: "saved event"}}},
	}
	if err = a.d.db.Commit(ctx, key, st); err != nil {
		t.Fatal(err)
	}
	ref := store.Ref{Engine: key.Engine, NativeID: key.NativeID}
	before, last, err := a.d.db.ReadEvents(ctx, ref, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	assertProject := func(project, name, path string) {
		t.Helper()
		a.sync()
		progress, err := a.d.db.Progress(ctx)
		if err != nil {
			t.Fatal(err)
		}
		have := progress[key]
		if have.Meta.ProjectID != project || have.Meta.ProjectName != name || have.Meta.ProjectPath != path || have.Meta.CWD != st.Meta.CWD || have.Meta.InitialCWD != "/initial" || have.Meta.ParentThreadID != "parent" || have.Meta.AgentPath != "/root/child" || have.Meta.UsageTotalLast.Input != 123 || have.Offset != st.Offset || have.Size != st.Size {
			t.Fatalf("project refresh changed execution state: %+v", have)
		}
		after, afterLast, err := a.d.db.ReadEvents(ctx, ref, 0, 0)
		if err != nil || !reflect.DeepEqual(before, after) || last != afterLast {
			t.Fatalf("project refresh replayed events: %+v %v", after, err)
		}
	}
	assertProject("first", "First", "/first")
	if _, err = native.Exec(`UPDATE projects SET name='Renamed' WHERE id='first'`); err != nil {
		t.Fatal(err)
	}
	assertProject("first", "Renamed", "/first")
	if _, err = native.Exec(`UPDATE threads SET project_id='second' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	assertProject("second", "Second", "/second")
	if _, err = native.Exec(`UPDATE threads SET project_id=NULL WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"projectless-thread-ids": []string{id}})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, ".codex-global-state.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	assertProject("", "", "")
}

func TestCodexLiteralRecommendationIsRecoveredFromExistingRollout(t *testing.T) {
	a := newMachine(t, nil, "a")
	ctx := t.Context()
	id := "019a0000-0000-7000-8000-000000000019"
	path := filepath.Join(a.cfg.Collect.Dirs["codex"], "sessions", "rollout-"+id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	const title = "<recommended_plugins>问一下这个标签"
	header := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":"/worktree"}}`, id) + "\n"
	user, _ := json.Marshal(map[string]any{"type": "response_item", "payload": map[string]any{
		"type": "message", "role": "user", "content": title,
	}})
	answer := `{"type":"response_item","payload":{"type":"message","role":"assistant","content":"answer"}}`
	body := header + string(user) + "\n" + answer + "\n"
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	key := local.Key{Engine: "codex", NativeID: id}
	if err = a.d.db.Commit(ctx, key, local.Step{
		Path: path, Offset: int64(len(body)), Size: info.Size(), Updated: info.ModTime(), ModTime: info.ModTime(), Complete: true,
		Meta:   engine.SessionMeta{CWD: "/worktree"},
		Events: []store.Event{{Offset: int64(len(header) + len(user) + 1), Event: engine.Event{Type: engine.TypeAssistant, Text: "answer"}}},
	}); err != nil {
		t.Fatal(err)
	}

	ref := store.Ref{Engine: key.Engine, NativeID: key.NativeID}
	a.sync()
	events, cursor, err := a.d.db.ReadEvents(ctx, ref, 0, 0)
	if err != nil || len(events) != 2 || events[0].Text != title || events[1].Text != "answer" {
		t.Fatalf("missing literal historical message: %+v %v", events, err)
	}
	a.sync()
	again, next, err := a.d.db.ReadEvents(ctx, ref, 0, 0)
	if err != nil || next != cursor || !reflect.DeepEqual(events, again) {
		t.Fatalf("replayed an already repaired session: %+v %v", again, err)
	}
}

func TestCodexReplaySeparatesScheduledTurnsFromOlderPrompts(t *testing.T) {
	a := newMachine(t, nil, "a")
	ctx := t.Context()
	const id = "019a0000-0000-7000-8000-000000000028"
	const first = "019a0000-0000-7000-8000-000000000029"
	const second = "019a0000-0000-7000-8000-000000000030"
	path := filepath.Join(a.cfg.Collect.Dirs["codex"], "sessions", "rollout-"+id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":"/worktree"}}
{"type":"response_item","timestamp":"2026-12-05T15:00:00Z","payload":{"type":"message","role":"user","content":"old question"}}
{"type":"response_item","timestamp":"2026-12-05T15:04:00Z","payload":{"type":"message","role":"assistant","content":"old answer"}}
{"type":"event_msg","payload":{"type":"task_started","turn_id":%q,"turn_attribution":{"turn_trigger":"automation_heartbeat_scheduled"}}}
{"type":"response_item","timestamp":"2026-12-06T01:56:00Z","payload":{"type":"function_call","name":"exec_command","call_id":"one","arguments":"{}"}}
{"type":"response_item","timestamp":"2026-12-06T01:57:00Z","payload":{"type":"function_call_output","call_id":"one","output":"ok"}}
{"type":"response_item","timestamp":"2026-12-06T02:07:00Z","payload":{"type":"message","role":"assistant","phase":"final_answer","content":"first scheduled answer"}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":%q}}
{"type":"event_msg","payload":{"type":"task_started","turn_id":%q,"turn_attribution":{"turn_trigger":"automation_heartbeat_scheduled"}}}
{"type":"response_item","timestamp":"2026-12-06T10:05:00Z","payload":{"type":"message","role":"assistant","phase":"final_answer","content":"second scheduled answer"}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":%q}}
{"type":"response_item","timestamp":"2026-12-06T10:06:00Z","payload":{"type":"message","role":"user","content":"new question"}}
`, id, first, first, second, second)
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	key := local.Key{Engine: "codex", NativeID: id}
	if err = a.d.db.Commit(ctx, key, local.Step{
		Path: path, Offset: int64(len(body)), Size: info.Size(), Updated: info.ModTime(), ModTime: info.ModTime(), Complete: true,
		Meta:   engine.SessionMeta{CWD: "/worktree", CodexRolloutVersion: 2},
		Events: []store.Event{{Event: engine.Event{Type: engine.TypeUser, Text: "old question"}}},
	}); err != nil {
		t.Fatal(err)
	}

	a.sync()
	conversations := newConversations(a.d.sessions, a.d.db)
	read := ConversationRead{ID: key.Engine + ":" + key.NativeID, View: session.ViewSummary}
	page, err := conversations.Read(ctx, read)
	if err != nil || len(page.Turns) != 4 {
		t.Fatalf("summary turns = %+v, err = %v", page.Turns, err)
	}
	old, firstRun, secondRun, next := page.Turns[0], page.Turns[1], page.Turns[2], page.Turns[3]
	if old.User != "old question" || old.Reply != "old answer" ||
		firstRun.ID != first || firstRun.User != "" || firstRun.Reply != "first scheduled answer" || firstRun.Tools != 1 ||
		secondRun.ID != second || secondRun.User != "" || secondRun.Reply != "second scheduled answer" ||
		next.User != "new question" {
		t.Fatalf("summary grouped different rounds: %+v", page.Turns)
	}
	// A tail starting on the scheduled reply must keep the next prompt separate.
	read.Tail = 2
	tail, err := conversations.Read(ctx, read)
	if err != nil || len(tail.Turns) != 2 || tail.Turns[0].Key != secondRun.Key || tail.Turns[1].Key != next.Key {
		t.Fatalf("summary window changed its turn keys: %+v, err = %v", tail.Turns, err)
	}
	a.sync()
	read.Tail = 0
	again, err := conversations.Read(ctx, read)
	if err != nil || !reflect.DeepEqual(again.Turns, page.Turns) {
		t.Fatalf("reopening changed the repaired transcript: %+v, err = %v", again.Turns, err)
	}
}

func TestCodexReceiptLinksAnEarlierNativePromptAcrossCollectionBatches(t *testing.T) {
	a := newMachine(t, nil, "test")
	ctx := context.Background()
	const thread = "019a0000-0000-7000-8000-000000000019"
	const managed = "1234567890abcdef12345678"
	const workerTurn = "turn_queue"
	const prompt = "look at the screenshot"
	const nativePrompt = "provider representation of the prompt"
	const image = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGNgYPgPAAEDAQAIicLsAAAAAElFTkSuQmCC"
	clientID := engine.CodexClientMessageID(workerTurn)
	at := time.Now().UTC().Add(-time.Minute)
	root := a.d.sessions.Root()
	path := filepath.Join(a.cfg.Collect.Dirs["codex"], "sessions", "rollout-"+thread+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(
		`{"type":"session_meta","timestamp":%q,"payload":{"id":%q,"cwd":%q}}`+"\n"+
			`{"type":"response_item","timestamp":%q,"payload":{"type":"message","role":"user","content":[{"type":"input_text","text":%q}],"internal_chat_message_metadata_passthrough":{"turn_id":"another-turn"}}}`+"\n"+
			`{"type":"event_msg","payload":{"type":"item_completed","thread_id":%q,"turn_id":"another-turn","item":{"type":"UserMessage","client_id":"external-client"}}}`+"\n"+
			`{"type":"response_item","timestamp":%q,"payload":{"type":"message","role":"user","content":[{"type":"input_text","text":%q},{"type":"input_image","image_url":%q}],"internal_chat_message_metadata_passthrough":{"turn_id":"native-turn"}}}`+"\n"+
			`{"type":"event_msg","payload":{"type":"item_completed","thread_id":"foreign-thread","turn_id":"native-turn","item":{"type":"UserMessage","client_id":"wrong-client"}}}`+"\n",
		at.Format(time.RFC3339Nano), thread, root,
		at.Add(time.Second).Format(time.RFC3339Nano), prompt, thread,
		at.Add(55*time.Second).Format(time.RFC3339Nano), nativePrompt, image)
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, managed)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	run := session.Session{ID: managed, Engine: "codex", NativeID: thread, ResumedFrom: thread, Status: session.StatusCompleted,
		TurnID: workerTurn, Created: at, Updated: at.Add(2 * time.Second)}
	body, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "metadata.json"), body, 0600); err != nil {
		t.Fatal(err)
	}
	body, err = json.Marshal(engine.Event{Type: engine.TypeUser, Text: engine.MessageWithImages(prompt, []string{filepath.Join(root, "unavailable.png")}),
		Time: at, TurnID: workerTurn, Turn: 1, ClientMessageID: clientID})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "events.jsonl"), append(body, '\n'), 0600); err != nil {
		t.Fatal(err)
	}

	a.sync()
	ref := store.Ref{Engine: "codex", NativeID: thread}
	beforePos, err := a.d.db.CollectedPosition(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	c := newConversations(a.d.sessions, a.d.db)
	query := ConversationRead{ID: "codex:" + thread, Raw: true}
	page, err := c.Read(ctx, query)
	if err != nil || len(page.Events) != 3 {
		t.Fatalf("want three independent events before a valid receipt, got %+v, %v", page.Events, err)
	}
	identity := page.Events[0].MessageID
	raw += fmt.Sprintf(
		`{"type":"event_msg","payload":{"type":"item_completed","thread_id":%q,"turn_id":"native-turn","item":{"type":"UserMessage","client_id":%q}}}`+"\n",
		thread, clientID)
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	a.sync()
	afterPos, err := a.d.db.CollectedPosition(ctx, ref)
	if err != nil || beforePos.Tip != afterPos.Tip || afterPos.ClientMessageRevision != beforePos.ClientMessageRevision+1 {
		t.Fatalf("receipt should change identity revision without appending a visible event: %v -> %v, %v", beforePos, afterPos, err)
	}
	events, _, err := a.d.db.CollectedEvents(ctx, ref)
	if err != nil || len(events) != 2 || events[0].Event.ClientMessageID != "external-client" || events[1].Event.ClientMessageID != clientID {
		t.Fatalf("durable receipts = %+v, %v", events, err)
	}
	// The original file is now unavailable. The already published source and
	// the persisted receipt are sufficient when the view is built again.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	page, err = c.Read(ctx, query)
	if err != nil || len(page.Events) != 2 {
		t.Fatalf("want separate sends preserved, with only one bubble for the managed send: %+v, %v", page.Events, err)
	}
	got := page.Events[0]
	if got.TurnID != workerTurn || got.MessageID != identity || messageMatchText(got.Text) != prompt ||
		len(got.Parts) < 2 || got.Parts[1].Status != "ready" || page.Events[1].Text != prompt {
		t.Fatalf("merged message lost its identity, authored text, attachment, or independent send: %+v", page.Events)
	}
}

func TestClaudeSteerRepairsCollectedHistory(t *testing.T) {
	a := newMachine(t, nil, "a")
	ctx := t.Context()
	key := local.Key{Engine: "claude", NativeID: "steer"}
	body := claudeLine("/work", "start") + `{"type":"assistant","timestamp":"2024-01-01T10:00:05Z","message":{"content":"working"}}
{"type":"queue-operation","operation":"enqueue","content":"如何了"}
{"type":"queue-operation","operation":"remove","reason":"absorbed_mid_turn","content":"如何了"}
{"type":"attachment","timestamp":"2024-01-01T10:00:03Z","uuid":"steer-id","attachment":{"type":"queued_command","commandMode":"prompt","origin":{"kind":"human"},"humanTurn":true,"prompt":"如何了"}}
{"type":"assistant","timestamp":"2024-01-01T10:00:08Z","message":{"content":"done","stop_reason":"end_turn"}}
`
	path := a.writeClaude(key.NativeID, body)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = a.d.db.Commit(ctx, key, local.Step{
		Path: path, Offset: info.Size(), Size: info.Size(), Updated: info.ModTime(), ModTime: info.ModTime(), Complete: true,
		Meta:   engine.SessionMeta{CWD: "/work"},
		Events: []store.Event{{Event: engine.Event{Type: engine.TypeUser, Text: "start"}}},
	}); err != nil {
		t.Fatal(err)
	}
	c := newConversations(a.d.sessions, a.d.db)
	for pass := 0; pass < 2; pass++ {
		a.sync()
		progress, _, err := a.d.db.ProgressOf(ctx, key)
		if err != nil || progress.Meta.ClaudeSteerVersion != engine.ClaudeSteerVersion {
			t.Fatalf("checkpoint: %+v %v", progress, err)
		}
		raw, err := c.Read(ctx, ConversationRead{ID: "claude:steer", Raw: true})
		if err != nil || len(raw.Events) != 4 {
			t.Fatalf("read: %+v %v", raw.Events, err)
		}
		for i, want := range []string{"start", "working", "如何了", "done"} {
			if e := raw.Events[i]; e.Text != want || e.TurnID != raw.Events[0].TurnID || (i == 2 && e.Kind != engine.UserSteer) {
				t.Fatalf("order or turn changed: %+v", raw.Events)
			}
		}
		page, err := c.Read(ctx, ConversationRead{ID: "claude:steer", View: session.ViewSummary})
		if err != nil || len(page.Turns) != 1 || len(page.Turns[0].Steers) != 1 || page.Turns[0].Steers[0].Text != "如何了" {
			t.Fatalf("summary: %+v %v", page.Turns, err)
		}
	}
}

func TestCodexScheduledHeartbeatReplay(t *testing.T) {
	t.Run("standalone", func(t *testing.T) { testScheduledReplay(t, 6, "", "all clear") })
	t.Run("trailing", func(t *testing.T) { testScheduledReplay(t, 7, `[report](report.md)\n\n`, "[report](report.md)") })
}

func testScheduledReplay(t *testing.T, version int, prefix, want string) {
	a := newMachine(t, nil, "a")
	ctx := t.Context()
	const id = "019a0000-0000-7000-8000-000000000088"
	root := a.cfg.Collect.Dirs["codex"]
	t.Setenv("CODEX_HOME", root)
	path := filepath.Join(root, "sessions", "rollout-"+id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":"/worktree"}}
{"type":"event_msg","payload":{"type":"task_started","turn_id":"run","turn_attribution":{"turn_trigger":"automation_heartbeat_scheduled"}}}
{"type":"response_item","timestamp":"2026-12-31T10:00:02Z","payload":{"type":"function_call_output","namespace":"agent","name":"automation_run","output":"<heartbeat><automation_id>test</automation_id><current_time_iso>2026-12-31T10:00:02Z</current_time_iso><instructions>check reviews</instructions></heartbeat>"}}
{"type":"response_item","timestamp":"2026-12-31T10:00:03Z","payload":{"type":"custom_tool_call","name":"exec_command","call_id":"one","input":"{}"}}
{"type":"response_item","timestamp":"2026-12-31T10:00:04Z","payload":{"type":"custom_tool_call_output","call_id":"one","output":"ok"}}
{"type":"response_item","timestamp":"2026-12-31T10:01:55Z","payload":{"type":"message","role":"assistant","phase":"final_answer","content":"%s<heartbeat><automation_id>test</automation_id><decision>DONT_NOTIFY</decision><message>all clear</message></heartbeat>"}}
{"type":"event_msg","payload":{"type":"task_complete","turn_id":"run"}}
`, id, prefix)
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	key := local.Key{Engine: "codex", NativeID: id}
	if err = a.d.db.Commit(ctx, key, local.Step{Path: path, Offset: info.Size(), Size: info.Size(), ModTime: info.ModTime(), Updated: info.ModTime(), Complete: true,
		Meta:   engine.SessionMeta{CWD: "/worktree", CodexRolloutVersion: version},
		Events: []store.Event{{Event: engine.Event{Type: engine.TypeAssistant, Text: "<heartbeat>old</heartbeat>"}}}}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		a.sync()
		page, err := newConversations(a.d.sessions, a.d.db).Read(ctx, ConversationRead{ID: "codex:" + id, View: session.ViewSummary})
		if err != nil || len(page.Turns) != 1 {
			t.Fatalf("summary: %+v, err = %v", page.Turns, err)
		}
		run := page.Turns[0]
		if run.Scheduled == nil || run.Scheduled.Prompt != "check reviews" || !run.Scheduled.Quiet || run.Scheduled.Name != "test" || run.User != "" || run.Reply != want || run.Tools != 1 || run.ID != "run" {
			t.Fatalf("run: %+v, task: %+v", run, run.Scheduled)
		}
	}
}
