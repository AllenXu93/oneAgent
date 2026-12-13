package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/storetest"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/postgres"
)

// The row carries everything a session has, including what the managed status and the
// owner say, and a second write replaces it. The memory store follows the same rules.
func TestSyncRowFieldsAndMachineInfo(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store, url string) {
		ctx := context.Background()
		ref := store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"}
		row := store.Session{Ref: ref, CWD: "/work", Title: "t", Updated: time.Now().UTC(), Model: "m1", Effort: "high", State: engine.StateDone, Owner: "senate", ParentThreadID: "parent", AgentPath: "/root/worker", ProjectID: "native-project", ProjectName: "原生项目", ProjectPath: "/project"}
		events := []store.Event{{Event: engine.Event{Type: "tool_result", Output: "boom", IsError: true, OutputBytes: 9000, NativeMessageID: "r1"}}}
		if err := db.WriteBatch(ctx, row, events); err != nil {
			t.Fatal(err)
		}
		got, err := db.GetSession(ctx, ref)
		if err != nil || got.Model != "m1" || got.Effort != "high" || got.Owner != "senate" || got.Status != store.StatusCompleted || got.ManagedID != "" || got.ParentThreadID != "parent" || got.AgentPath != "/root/worker" || got.ProjectID != "native-project" || got.ProjectName != "原生项目" || got.ProjectPath != "/project" || got.CWD != "/work" {
			t.Fatalf("row = %+v, %v", got, err)
		}
		listed, err := db.ListSessions(ctx, "a", 0)
		if err != nil || len(listed) != 1 || listed[0].ProjectID != "native-project" || listed[0].ProjectName != "原生项目" || listed[0].ProjectPath != "/project" {
			t.Fatalf("listed = %+v, %v", listed, err)
		}
		searcher, ok := db.(store.Searcher)
		if !ok {
			t.Fatal("store cannot search project-associated sessions")
		}
		found, err := searcher.SearchSessions(ctx, store.SearchOptions{Query: "t"})
		if err != nil || len(found) != 1 || found[0].ProjectID != "native-project" || found[0].ProjectName != "原生项目" || found[0].ProjectPath != "/project" {
			t.Fatalf("search = %+v, %v", found, err)
		}
		row.ManagedID, row.Status, row.Owner, row.Model = "m1d", store.StatusInProgress, "", "m2"
		row.ParentThreadID, row.AgentPath = "", ""
		row.ProjectID, row.ProjectName, row.ProjectPath = "", "", ""
		if err = db.WriteBatch(ctx, row, nil); err != nil {
			t.Fatal(err)
		}
		if got, err = db.GetSession(ctx, ref); err != nil || got.ManagedID != "m1d" || got.Status != store.StatusInProgress || got.Owner != "" || got.Model != "m2" || got.ParentThreadID != "" || got.AgentPath != "" || got.ProjectID != "" || got.ProjectName != "" || got.ProjectPath != "" || got.CWD != "/work" {
			t.Fatalf("row = %+v, %v", got, err)
		}
		read, _, err := db.ReadEvents(ctx, ref, 0, 0)
		if err != nil || len(read) != 1 || !read[0].IsError || read[0].OutputBytes != 9000 || read[0].NativeMessageID != "r1" {
			t.Fatalf("events = %+v, %v", read, err)
		}

		if _, err = db.ReadMachine(ctx, "a"); err == nil {
			t.Fatal("a machine that never reported has info")
		}
		info := store.MachineInfo{CLIs: []store.CLI{{CLI: "claude", Installed: true, Version: "1"}}, Models: map[string]engine.Catalog{"claude": {Source: "builtin", Models: []engine.Model{{ID: "haiku"}}}}}
		if err = db.WriteMachine(ctx, "a", info); err != nil {
			t.Fatal(err)
		}
		info.CLIs[0].Version = "2"
		if err = db.WriteMachine(ctx, "a", info); err != nil {
			t.Fatal(err)
		}
		back, err := db.ReadMachine(ctx, "a")
		if err != nil || back.CLIs[0].Version != "2" || back.Models["claude"].Models[0].ID != "haiku" || back.Updated.IsZero() {
			t.Fatalf("info = %+v, %v", back, err)
		}
	})
}

// The migration can run again and again, as machines start one after another.
func TestSyncOpenIsIdempotent(t *testing.T) {
	_, url := storetest.Postgres(t)
	for i := 0; i < 2; i++ {
		db, err := postgres.Open(context.Background(), url)
		if err != nil {
			t.Fatal(err)
		}
		db.Close()
	}
}

func TestIngestReplacesDirectoryTitleWithSessionTitle(t *testing.T) {
	db, _ := storetest.Postgres(t)
	ctx := t.Context()
	row := store.Session{Ref: store.Ref{Machine: "a", Engine: "codex", NativeID: "t"}, CWD: "/repo", Title: "/repo", Updated: time.Now()}
	for _, update := range []struct{ title, want string }{{"/repo", "/repo"}, {"Real title", "Real title"}, {"New automatic title", "Real title"}} {
		row.Title = update.title
		if err := db.WriteBatch(ctx, row, nil); err != nil {
			t.Fatal(err)
		}
		got, err := db.GetSession(ctx, row.Ref)
		if err != nil || got.Title != update.want {
			t.Fatalf("title after %q = %q, %v", update.title, got.Title, err)
		}
	}
	for _, id := range []string{"u", "v"} {
		candidate := row
		candidate.NativeID, candidate.Title = id, "Real title"
		if err := db.WriteBatch(ctx, candidate, nil); err != nil {
			t.Fatal(err)
		}
	}
	rows, _, err := db.QuerySessions(ctx, store.SessionQuery{Query: "REAL", Machines: []string{"a"}, Limit: 1})
	if err != nil || len(rows) != 1 || rows[0].NativeID != "t" {
		t.Fatalf("first page = %+v, %v", rows, err)
	}
	rows, _, err = db.QuerySessions(ctx, store.SessionQuery{
		Query: "real", Limit: 1, After: &store.SessionPosition{Ref: rows[0].Ref, Updated: rows[0].Updated},
	})
	if err != nil || len(rows) != 1 || rows[0].NativeID != "u" {
		t.Fatalf("second page = %+v, %v", rows, err)
	}
}

func TestUploadedSessionMetadataUsesSharedTitleAndActivity(t *testing.T) {
	db, _ := storetest.Postgres(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	old := store.Session{Ref: store.Ref{Machine: "mac", Engine: "codex", NativeID: "old"}, Title: "first prompt", Updated: now}
	recent := store.Session{Ref: store.Ref{Machine: "mac", Engine: "codex", NativeID: "recent"}, Updated: now.Add(-time.Hour)}
	if err := db.WriteBatch(ctx, old, []store.Event{{Offset: 1, Event: engine.Event{Time: now.Add(-12 * time.Hour), Type: engine.TypeUser}}}); err != nil {
		t.Fatal(err)
	}
	if err := db.WriteBatch(ctx, recent, nil); err != nil {
		t.Fatal(err)
	}
	old.Title, old.CustomTitle, old.TitleSynced = "original title", "chosen title", true
	if err := db.WriteBatch(ctx, old, nil); err != nil {
		t.Fatal(err)
	}
	// An older daemon can still upload without clearing the shared override.
	legacy := old
	legacy.Title, legacy.CustomTitle, legacy.TitleSynced = "old metadata", "", false
	if err := db.WriteBatch(ctx, legacy, nil); err != nil {
		t.Fatal(err)
	}
	rows, total, err := db.QuerySessions(ctx, store.SessionQuery{Limit: 1})
	if err != nil || total != 2 || len(rows) != 1 || rows[0].Ref != recent.Ref {
		t.Fatalf("first page = %+v, %d, %v", rows, total, err)
	}
	rows, _, err = db.QuerySessions(ctx, store.SessionQuery{Limit: 1,
		After: &store.SessionPosition{Ref: rows[0].Ref, Updated: rows[0].Updated}})
	if err != nil || len(rows) != 1 || rows[0].Title != "chosen title" ||
		rows[0].OriginalTitle != "original title" || !rows[0].Updated.Equal(now.Add(-12*time.Hour)) {
		t.Fatalf("second page = %+v, %v", rows, err)
	}
	old.CustomTitle = ""
	if err := db.WriteBatch(ctx, old, nil); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetSession(ctx, old.Ref)
	if err != nil || got.Title != "original title" || got.CustomTitle != "" || !got.Updated.Equal(rows[0].Updated) {
		t.Fatalf("reset title = %+v, %v", got, err)
	}
}

// Filtering in the database gives the same rows as store.Session.IsActive on what is read
// back, for every status word that can be stored.
func TestQuerySessions(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store, url string) {
		ctx := context.Background()
		now := time.Now().UTC()
		stale := now.Add(-2 * store.ActiveWindow)
		cases := []struct {
			native, status, state string
			reason                string
			updated               time.Time
			managed, active       bool
		}{
			{native: "fresh-open", state: engine.StateOpen, updated: now, active: true},
			{native: "stale-open", state: engine.StateOpen, updated: stale},
			{native: "asking", state: engine.StateAsking, updated: stale, active: true},
			{native: "done", state: engine.StateDone, updated: now},
			{native: "failed", state: engine.StateFailed, updated: now},
			{native: "managed-running", status: store.StatusInProgress, state: engine.StateDone, updated: stale, managed: true, active: true},
			{native: "managed-done", status: store.StatusCompleted, state: engine.StateAsking, updated: now, managed: true},
			{native: "managed-held", status: store.StatusHeld, state: engine.StateDone, updated: stale, managed: true, active: true},
			{native: "managed-question", status: store.StatusIncomplete, reason: store.ReasonInputRequired, state: engine.StateDone, updated: stale, managed: true, active: true},
			{native: "managed-timeout", status: store.StatusIncomplete, reason: store.ReasonTimeout, state: engine.StateAsking, updated: stale, managed: true},
			{native: "managed-open", status: store.StatusCompleted, state: engine.StateOpen, updated: now, managed: true},
			{native: "old-working", status: "working", state: engine.StateDone, updated: stale, managed: true, active: true},
			{native: "old-waiting", status: "waiting", state: engine.StateAsking, updated: stale, managed: true, active: true},
			{native: "old-interrupted", status: "interrupted", state: engine.StateOpen, updated: stale, managed: true},
		}
		for i, c := range cases {
			row := store.Session{Ref: store.Ref{Machine: "a", Engine: "claude", NativeID: c.native}, Updated: c.updated.Add(time.Duration(i) * time.Millisecond), State: c.state, Status: c.status}
			row.IncompleteReason = c.reason
			if c.managed {
				row.ManagedID = "m-" + c.native
			}
			if err := db.WriteBatch(ctx, row, nil); err != nil {
				t.Fatal(err)
			}
		}
		other := store.Session{Ref: store.Ref{Machine: "b", Engine: "claude", NativeID: "other"}, Updated: now, State: engine.StateOpen}
		if err := db.WriteBatch(ctx, other, nil); err != nil {
			t.Fatal(err)
		}

		names := func(rows []store.Session) map[string]bool {
			out := map[string]bool{}
			for _, row := range rows {
				out[row.NativeID] = true
			}
			return out
		}
		rows, total, err := db.QuerySessions(ctx, store.SessionQuery{Machine: "a", Active: true})
		if err != nil {
			t.Fatal(err)
		}
		got := names(rows)
		wantActive, wantManaged := 0, 0
		for _, c := range cases {
			if c.active {
				wantActive++
			}
			if c.managed {
				wantManaged++
			}
			if got[c.native] != c.active {
				t.Errorf("%s: active = %v, want %v", c.native, got[c.native], c.active)
			}
		}
		if total != wantActive {
			t.Errorf("active total = %d, want %d", total, wantActive)
		}
		for _, row := range rows {
			if !row.IsActive() {
				t.Errorf("not active once read back: %+v", row)
			}
		}

		if rows, total, err = db.QuerySessions(ctx, store.SessionQuery{Limit: 2}); err != nil || len(rows) != 2 || total != len(cases)+1 {
			t.Fatalf("limit: %d rows, total %d, %v", len(rows), total, err)
		}
		if rows[0].Updated.Before(rows[1].Updated) {
			t.Fatalf("not newest first: %+v", rows)
		}
		if rows, total, err = db.QuerySessions(ctx, store.SessionQuery{Machine: "a", Managed: true, Limit: 1}); err != nil || len(rows) != 1 || total != wantManaged || rows[0].ManagedID == "" {
			t.Fatalf("managed: %+v, total %d, %v", rows, total, err)
		}
		if rows, total, err = db.QuerySessions(ctx, store.SessionQuery{Machine: "none"}); err != nil || len(rows) != 0 || total != 0 {
			t.Fatalf("other machine: %+v, total %d, %v", rows, total, err)
		}

		// A directory matches itself and what is below it, not a sibling with the same prefix.
		for native, cwd := range map[string]string{"dir": "/work/app", "below": "/work/app/sub", "sibling": "/work/app2"} {
			row := store.Session{Ref: store.Ref{Machine: "c", Engine: "codex", NativeID: native}, CWD: cwd, Updated: now, State: engine.StateDone}
			if err = db.WriteBatch(ctx, row, nil); err != nil {
				t.Fatal(err)
			}
		}
		for _, dir := range []string{"/work/app", "/work/app/"} {
			rows, total, err = db.QuerySessions(ctx, store.SessionQuery{Machine: "c", CWD: dir})
			if got = names(rows); err != nil || total != 2 || !got["dir"] || !got["below"] {
				t.Fatalf("cwd %s: %+v, total %d, %v", dir, rows, total, err)
			}
		}
		if rows, total, err = db.QuerySessions(ctx, store.SessionQuery{Engine: "codex"}); err != nil || total != 3 || len(rows) != 3 {
			t.Fatalf("engine: %+v, total %d, %v", rows, total, err)
		}
		if _, total, err = db.QuerySessions(ctx, store.SessionQuery{Machine: "c", Engine: "claude"}); err != nil || total != 0 {
			t.Fatalf("machine and engine: total %d, %v", total, err)
		}
	})
}

// A repository registered on two machines is one server workspace with two
// members; directory workspaces stay apart but can be merged by name, and the
// merged key keeps reporting into the group it was merged into.
func TestWorkspaceGroupsLinkMachinesAndMerge(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store, url string) {
		ctx := context.Background()
		repo := "git:github.com/acme/oneAgent"
		for machine, path := range map[string]string{"mac": "/Users/me/oneAgent", "cloud": "/srv/oneAgent"} {
			if err := db.WriteMachine(ctx, machine, store.MachineInfo{Workspaces: []store.WorkspaceRef{
				{Key: repo, Name: "oneAgent", Path: path},
			}}); err != nil {
				t.Fatal(err)
			}
		}
		groups, err := db.WorkspaceGroups(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(groups) != 1 {
			t.Fatalf("groups = %+v", groups)
		}
		group := groups[0]
		if group.ID != store.WorkspaceIDFor(repo) || group.Repo != "github.com/acme/oneAgent" || len(group.Members) != 2 {
			t.Fatalf("group = %+v", group)
		}
		if group.Members[0].Machine != "cloud" || group.Members[1].Machine != "mac" {
			t.Fatalf("members = %+v", group.Members)
		}
		// Naming one workspace without merging is the "new multi-machine
		// workspace" action: no member moves, only the heading changes.
		named, err := db.MergeWorkspaces(ctx, []string{group.ID}, "oneAgent shared")
		if err != nil {
			t.Fatal(err)
		}
		if named.ID != group.ID || named.Name != "oneAgent shared" || len(named.Members) != 2 {
			t.Fatalf("named = %+v", named)
		}
		if _, err = db.MergeWorkspaces(ctx, []string{group.ID}, " "); err == nil {
			t.Fatal("naming one workspace without a name was allowed")
		}

		// Two directory workspaces on one machine are separate groups.
		for _, key := range []string{"name:scratch", "name:notes"} {
			if err = db.WriteMachine(ctx, "mac", store.MachineInfo{Workspaces: []store.WorkspaceRef{{Key: key, Name: key[5:], Path: "/tmp/" + key[5:]}}}); err != nil {
				t.Fatal(err)
			}
		}
		groups, err = db.WorkspaceGroups(ctx)
		if err != nil || len(groups) != 3 {
			t.Fatalf("groups = %+v, %v", groups, err)
		}
		scratch, notes := store.WorkspaceIDFor("name:scratch"), store.WorkspaceIDFor("name:notes")
		if _, err = db.MergeWorkspaces(ctx, []string{scratch, store.WorkspaceIDFor(repo)}, ""); err == nil {
			t.Fatal("merged workspaces with different git addresses")
		}
		merged, err := db.MergeWorkspaces(ctx, []string{scratch, notes}, "scratch")
		if err != nil {
			t.Fatal(err)
		}
		if merged.ID != scratch || merged.Name != "scratch" || len(merged.Members) != 2 {
			t.Fatalf("merged = %+v", merged)
		}
		if groups, err = db.WorkspaceGroups(ctx); err != nil || len(groups) != 2 {
			t.Fatalf("groups after merge = %+v, %v", groups, err)
		}
		// The next report of the merged key keeps the server group it joined.
		if err = db.WriteMachine(ctx, "cloud", store.MachineInfo{Workspaces: []store.WorkspaceRef{{Key: "name:notes", Name: "notes", Path: "/srv/notes"}}}); err != nil {
			t.Fatal(err)
		}
		groups, err = db.WorkspaceGroups(ctx)
		if err != nil || len(groups) != 2 {
			t.Fatalf("groups after report = %+v, %v", groups, err)
		}
		for _, g := range groups {
			if g.ID == scratch && len(g.Members) != 3 {
				t.Fatalf("group after report = %+v", g)
			}
		}
	})
}

func TestRequestDigestReusesFirstRoutedCommand(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store, _ string) {
		ctx := t.Context()
		first := store.Command{Kind: "run", Version: 1, Engine: "claude", NativeID: "old", CWD: "/repo",
			Resume: "old", Prompt: "same", RequestKey: "rolling", RequestDigest: "same-input"}
		id, err := db.Enqueue(ctx, "machine", first)
		if err != nil {
			t.Fatal(err)
		}
		current := store.Command{Kind: "send_message", Version: 6, Engine: first.Engine, NativeID: first.NativeID,
			Text: first.Prompt, RequestKey: first.RequestKey, RequestDigest: first.RequestDigest}
		if retry, err := db.Enqueue(ctx, "machine", current); err != nil || retry != id {
			t.Fatalf("retry = %d %v, want command %d", retry, err, id)
		}
		current.RequestDigest = "other-input"
		if _, err := db.Enqueue(ctx, "machine", current); !errors.Is(err, store.ErrRequestConflict) {
			t.Fatalf("modified send: %v", err)
		}
		claimed, raw, err := db.Claim(ctx, "machine")
		var payload store.Command
		if err != nil || json.Unmarshal(raw, &payload) != nil || claimed != id || payload.Kind != first.Kind {
			t.Fatalf("claim = %d %+v %v", claimed, payload, err)
		}
		if again, _, err := db.Claim(ctx, "machine"); err != nil || again != 0 {
			t.Fatalf("extra command: %d %v", again, err)
		}
	})
}

func TestSyncTranscriptOrderAcrossPagesAndLateWrites(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store, _ string) {
		ctx := t.Context()
		ref := store.Ref{Machine: "host", Engine: "claude", NativeID: "old-threads"}
		base := time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC)
		row := store.Session{Ref: ref, Updated: base.Add(2 * time.Hour)}
		record := func(offset int64, minutes int, kind, text string) store.Event {
			return store.Event{Offset: offset, Event: engine.Event{
				Time: base.Add(time.Duration(minutes) * time.Minute), Type: kind, Text: text,
			}}
		}
		if err := db.WriteBatch(ctx, row, []store.Event{
			record(10, 0, engine.TypeUser, "first"),
			record(30, 2, engine.TypeAssistant, "answer"),
			record(50, 10, engine.TypeUser, "second"),
			record(60, 11, engine.TypeAssistant, "next answer"),
		}); err != nil {
			t.Fatal(err)
		}
		reader := db.(store.EventWindowReader)
		tail, err := reader.ReadEventWindow(ctx, ref, 0, 3)
		if err != nil || len(tail.Events) != 3 || tail.Previous == 0 {
			t.Fatalf("tail: %+v, %v", tail, err)
		}
		oldKey := "history_" + store.NativeMessageIdentity(ref, 10, 0)
		prompt, err := reader.ReadEventWindow(ctx, ref, tail.Previous, 3)
		if err != nil || len(prompt.Events) != 1 || prompt.Events[0].TurnID != oldKey ||
			tail.Events[0].TurnID != oldKey || tail.Events[0].TurnOrder != 1 || !tail.Events[0].TurnStarted.Equal(base) {
			t.Fatalf("a page beginning mid-turn changed its identity or start: %+v %+v %v", prompt, tail, err)
		}
		if err := db.WriteBatch(ctx, row, []store.Event{record(20, 1, engine.TypeThinking, "late old step")}); err != nil {
			t.Fatal(err)
		}
		latest, err := reader.ReadEventWindow(ctx, ref, 0, 2)
		if err != nil || len(latest.Events) != 2 || latest.Events[0].Text != "second" ||
			latest.Events[0].TurnID != tail.Events[1].TurnID || latest.Events[0].TurnOrder != 2 || latest.Next <= tail.Next {
			t.Fatalf("late event moved or renamed the latest turn: %+v %v", latest, err)
		}
		older, err := reader.ReadEventWindow(ctx, ref, latest.Previous, 3)
		if err != nil || len(older.Events) != 3 || older.Events[1].Text != "late old step" ||
			older.Events[1].TurnID != oldKey || older.Events[1].Position != 2 {
			t.Fatalf("late event did not appear in its historical round: %+v %v", older, err)
		}
	})
}

func TestSyncTranscriptOrderPreservesFileOrderForAgy(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store, _ string) {
		ctx := t.Context()
		ref := store.Ref{Machine: "mac", Engine: "agy", NativeID: "agy-file-order"}
		base := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
		row := store.Session{Ref: ref, Updated: base.Add(time.Minute)}
		// Offset 20 (tool_use) carries a later timestamp than offset 30 (tool_result).
		// AGY declares NativeFileOrder, so both SQLite and Postgres must keep byte-offset order.
		if err := db.WriteBatch(ctx, row, []store.Event{
			{Offset: 10, Event: engine.Event{Time: base, Type: engine.TypeUser, Text: "run check"}},
			{Offset: 20, Event: engine.Event{Time: base.Add(10 * time.Second), Type: engine.TypeToolUse, Tool: "run_command"}},
			{Offset: 30, Event: engine.Event{Time: base.Add(3 * time.Second), Type: engine.TypeToolResult, Output: "ok"}},
			{Offset: 40, Event: engine.Event{Time: base.Add(12 * time.Second), Type: engine.TypeAssistant, Text: "done"}},
		}); err != nil {
			t.Fatal(err)
		}
		reader := db.(store.EventWindowReader)
		page, err := reader.ReadEventWindow(ctx, ref, 0, 10)
		if err != nil || len(page.Events) != 4 {
			t.Fatalf("ReadEventWindow = %+v, %v", page, err)
		}
		want := []string{engine.TypeUser, engine.TypeToolUse, engine.TypeToolResult, engine.TypeAssistant}
		for i, kind := range want {
			if page.Events[i].Type != kind || page.Events[i].Position != i+1 {
				t.Fatalf("event[%d] = type:%s pos:%d, want type:%s pos:%d",
					i, page.Events[i].Type, page.Events[i].Position, kind, i+1)
			}
		}
	})
}
