package postgres_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/storetest"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The row carries everything a session has, including what the managed status and the
// owner say, and a second write replaces it. The memory store follows the same rules.
func TestSyncRowFieldsAndMachineInfo(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store, url string) {
		ctx := context.Background()
		ref := store.Ref{Machine: "a", Engine: "claude", NativeID: "s1"}
		row := store.Session{Ref: ref, CWD: "/work", Title: "t", Updated: time.Now().UTC(), Model: "m1", Effort: "high", State: engine.StateDone, Owner: "senate", ParentThreadID: "parent", AgentPath: "/root/worker", ProjectID: "native-project", ProjectName: "原生项目", ProjectPath: "/project", IsWorktree: true}
		events := []store.Event{{Event: engine.Event{Type: "tool_result", Output: "boom", IsError: true, OutputBytes: 9000, NativeMessageID: "r1"}}}
		if err := db.WriteBatch(ctx, row, events); err != nil {
			t.Fatal(err)
		}
		got, err := db.GetSession(ctx, ref)
		if err != nil || got.Model != "m1" || got.Effort != "high" || got.Owner != "senate" || got.Status != store.StatusCompleted || got.ManagedID != "" || got.ParentThreadID != "parent" || got.AgentPath != "/root/worker" || got.ProjectID != "native-project" || got.ProjectName != "原生项目" || !got.IsWorktree || got.ProjectPath != "/project" || got.CWD != "/work" {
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
		row.IsWorktree = false
		if err = db.WriteBatch(ctx, row, nil); err != nil {
			t.Fatal(err)
		}
		if got, err = db.GetSession(ctx, ref); err != nil || got.ManagedID != "m1d" || got.Status != store.StatusInProgress || got.Owner != "" || got.Model != "m2" || got.ParentThreadID != "" || got.AgentPath != "" || got.ProjectID != "" || got.ProjectName != "" || got.IsWorktree || got.ProjectPath != "" || got.CWD != "/work" {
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

func TestWriteBatchDuplicatePositionSameBatchAndCompactedInput(t *testing.T) {
	storetest.EachWithCoordinator(t, func(t *testing.T, db store.Store, _ string) {
		ctx := t.Context()
		now := time.Now().UTC().Truncate(time.Second)
		ref := store.Ref{Machine: "mac", Engine: "codex", NativeID: "dup-pos-batch"}
		row := store.Session{Ref: ref, CWD: "/repo", Updated: now, SourceGeneration: 1}
		evA := engine.Event{Time: now, Type: engine.TypeAssistant, Text: "first"}
		evB := engine.Event{Time: now, Type: engine.TypeAssistant, Text: "second"}
		if err := db.WriteBatch(ctx, row, []store.Event{
			{Offset: 10, Index: 0, Event: evA},
			{Offset: 10, Index: 0, Event: evB},
		}); err != nil {
			t.Fatal(err)
		}
		got, _, err := db.ReadEvents(ctx, ref, 0, 0)
		if err != nil || len(got) != 1 || got[0].Text != "first" {
			t.Fatalf("duplicate same-batch position overwrote first event: %+v err=%v", got, err)
		}

		// Higher-gen replacement with two different events at the same offset must also keep the first.
		row2 := row
		row2.SourceGeneration = 2
		evC := engine.Event{Time: now, Type: engine.TypeAssistant, Text: "v2-first"}
		evD := engine.Event{Time: now, Type: engine.TypeAssistant, Text: "v2-second"}
		if err := db.WriteBatch(ctx, row2, []store.Event{
			{Offset: 10, Index: 0, Event: evC},
			{Offset: 10, Index: 0, Event: evD},
		}); err != nil {
			t.Fatal(err)
		}
		got, _, err = db.ReadEvents(ctx, ref, 0, 0)
		if err != nil || len(got) != 1 || got[0].Text != "v2-first" {
			t.Fatalf("higher-gen duplicate same-batch position overwrote first event: %+v err=%v", got, err)
		}

		// Indented + unescaped HTML Input JSON backfill of Parts at the same generation must succeed on every backend.
		indented := json.RawMessage("{\n  \"cmd\": \"cat < in.txt && echo hi > out.txt\"\n}")
		toolEv := engine.Event{Time: now, Type: engine.TypeToolUse, Tool: "bash", Input: indented, Imported: true}
		if err := db.WriteBatch(ctx, row2, []store.Event{{Offset: 20, Index: 0, Event: toolEv}}); err != nil {
			t.Fatal(err)
		}
		toolEvParts := toolEv
		toolEvParts.Parts = []engine.MessagePart{{Type: "image", AttachmentID: "att-json", Status: "ready"}}
		if err := db.WriteBatch(ctx, row2, []store.Event{{Offset: 20, Index: 0, Event: toolEvParts}}); err != nil {
			t.Fatal(err)
		}
		got, _, err = db.ReadEvents(ctx, ref, 0, 0)
		if err != nil || len(got) != 2 || len(got[1].Parts) != 1 || got[1].Parts[0].Status != "ready" {
			t.Fatalf("indented/unescaped Input JSON Parts backfill failed: %+v err=%v", got, err)
		}

		// Same-generation duplicate events with identical Event.Text must NOT overwrite rendered text Parts.
		partEv1 := engine.Event{
			Time: now, Type: engine.TypeAssistant, Text: "same text",
			Parts: []engine.MessagePart{{Type: "text", Text: "first rendered part"}},
		}
		partEv2 := engine.Event{
			Time: now, Type: engine.TypeAssistant, Text: "same text",
			Parts: []engine.MessagePart{{Type: "text", Text: "tampered rendered part"}},
		}
		if err := db.WriteBatch(ctx, row2, []store.Event{
			{Offset: 30, Index: 0, Event: partEv1},
			{Offset: 30, Index: 0, Event: partEv2},
		}); err != nil {
			t.Fatal(err)
		}
		// Plain-text event without Parts must also reject forged text-only or image-only Parts in the same generation.
		plainEv1 := engine.Event{Time: now, Type: engine.TypeAssistant, Text: "plain body"}
		plainEv2 := engine.Event{
			Time: now, Type: engine.TypeAssistant, Text: "plain body",
			Parts: []engine.MessagePart{{Type: "text", Text: "forged body"}},
		}
		plainEv3 := engine.Event{
			Time: now, Type: engine.TypeAssistant, Text: "plain body",
			Parts: []engine.MessagePart{{Type: "image", AttachmentID: "att-hide-text", Status: "ready"}},
		}
		if err := db.WriteBatch(ctx, row2, []store.Event{
			{Offset: 40, Index: 0, Event: plainEv1},
			{Offset: 40, Index: 0, Event: plainEv2},
			{Offset: 40, Index: 0, Event: plainEv3},
		}); err != nil {
			t.Fatal(err)
		}
		// Image-bearing text event without Parts must reject image-only backfill that drops its text part.
		mixedEv1 := engine.Event{Time: now, Type: engine.TypeAssistant, Text: "keep text ![pic](a.png)"}
		mixedEv2 := engine.Event{
			Time: now, Type: engine.TypeAssistant, Text: "keep text ![pic](a.png)",
			Parts: []engine.MessagePart{{Type: "image", AttachmentID: "att-drop-text", Status: "ready"}},
		}
		if err := db.WriteBatch(ctx, row2, []store.Event{
			{Offset: 50, Index: 0, Event: mixedEv1},
			{Offset: 50, Index: 0, Event: mixedEv2},
		}); err != nil {
			t.Fatal(err)
		}
		// Text containing NUL must still allow valid same-gen Parts backfill (including PostgreSQL after NUL stripping).
		nulEv1 := engine.Event{Time: now, Type: engine.TypeAssistant, Text: "hi\x00 ![pic](a.png)"}
		nulEv2 := engine.Event{
			Time: now, Type: engine.TypeAssistant, Text: "hi\x00 ![pic](a.png)",
			Parts: []engine.MessagePart{
				{Type: "text", Text: "hi\x00 "},
				{Type: "image", AttachmentID: "att-nul", Status: "ready"},
			},
		}
		if err := db.WriteBatch(ctx, row2, []store.Event{{Offset: 60, Index: 0, Event: nulEv1}}); err != nil {
			t.Fatal(err)
		}
		if err := db.WriteBatch(ctx, row2, []store.Event{{Offset: 60, Index: 0, Event: nulEv2}}); err != nil {
			t.Fatal(err)
		}
		// Legacy broken image-only Parts on a text-bearing event must allow same-gen canonical repair.
		legacyEv := engine.Event{
			Time: now, Type: engine.TypeAssistant, Text: "caption ![pic](a.png)",
			Parts: []engine.MessagePart{{Type: "image", AttachmentID: "att-legacy", Status: "missing"}},
		}
		repairedEv := engine.Event{
			Time: now, Type: engine.TypeAssistant, Text: "caption ![pic](a.png)",
			Parts: []engine.MessagePart{
				{Type: "text", Text: "caption "},
				{Type: "image", AttachmentID: "att-legacy", Status: "ready"},
			},
		}
		if err := db.WriteBatch(ctx, row2, []store.Event{{Offset: 70, Index: 0, Event: legacyEv}}); err != nil {
			t.Fatal(err)
		}
		if err := db.WriteBatch(ctx, row2, []store.Event{{Offset: 70, Index: 0, Event: repairedEv}}); err != nil {
			t.Fatal(err)
		}
		got, _, err = db.ReadEvents(ctx, ref, 0, 0)
		if err != nil || len(got) != 7 {
			t.Fatalf("expected 7 events, got %+v err=%v", got, err)
		}
		if len(got[2].Parts) != 1 || got[2].Parts[0].Text != "first rendered part" {
			t.Fatalf("same-gen duplicate overwrote rendered text Parts: %+v", got[2].Parts)
		}
		if len(got[3].Parts) != 0 {
			t.Fatalf("same-gen duplicate injected forged text/image-only Parts into plain event: %+v", got[3].Parts)
		}
		if len(got[4].Parts) != 0 {
			t.Fatalf("same-gen image-only backfill dropped text part: %+v", got[4].Parts)
		}
		if len(got[5].Parts) != 2 || got[5].Parts[1].AttachmentID != "att-nul" || got[5].Parts[1].Status != "ready" {
			t.Fatalf("NUL-containing event dropped valid same-gen Parts backfill: %+v", got[5].Parts)
		}
		if len(got[6].Parts) != 2 || got[6].Parts[0].Type != "text" || got[6].Parts[0].Text != "caption " || got[6].Parts[1].Status != "ready" {
			t.Fatalf("legacy broken image-only Parts failed canonical same-gen repair: %+v", got[6].Parts)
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

func TestPostgresUpgradeBackfillsEventSourceGeneration(t *testing.T) {
	rawURL := os.Getenv("ONEAGENT_TEST_DATABASE_URL")
	if rawURL == "" {
		t.Skip("ONEAGENT_TEST_DATABASE_URL not set")
	}
	ctx := t.Context()
	schemaName := fmt.Sprintf("upgrade_test_%d", time.Now().UnixNano())
	adminPool, err := pgxpool.New(ctx, rawURL)
	if err != nil {
		t.Fatal(err)
	}
	defer adminPool.Close()
	if _, err := adminPool.Exec(ctx, "CREATE SCHEMA "+schemaName); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = adminPool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schemaName+" CASCADE")
	})
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	q := parsed.Query()
	q.Set("search_path", schemaName)
	parsed.RawQuery = q.Encode()
	scopedURL := parsed.String()

	// Initialize schema in isolated namespace, then drop events.source_generation to simulate Round 31 schema.
	initDB, err := postgres.Open(ctx, scopedURL)
	if err != nil {
		t.Fatal(err)
	}
	initDB.Close()
	pool, err := pgxpool.New(ctx, scopedURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	now := time.Now().UTC().Truncate(time.Second)
	ref := store.Ref{Machine: "mac", Engine: "codex", NativeID: "pg-upgrade-gen4"}
	if _, err := pool.Exec(ctx, `ALTER TABLE events DROP COLUMN IF EXISTS source_generation`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO sessions (machine, engine, native_id, cwd, updated_at, source_generation) VALUES ($1,$2,$3,$4,$5,$6)`,
		ref.Machine, ref.Engine, ref.NativeID, "/repo", now, 4); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO events (machine, engine, native_id, file_offset, idx, ts, type, body) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		ref.Machine, ref.Engine, ref.NativeID, 10, 0, now, engine.TypeAssistant, "confirmed pg gen4"); err != nil {
		t.Fatal(err)
	}

	db, err := postgres.Open(ctx, scopedURL)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Delayed gen-4 WriteBatch must NOT overwrite the upgraded event.
	sess4 := store.Session{Ref: ref, CWD: "/repo", Updated: now, SourceGeneration: 4}
	staleEv := engine.Event{Time: now, Type: engine.TypeAssistant, Text: "delayed pg overwrite"}
	if revised, err := db.WriteBatchWithRevision(ctx, sess4, []store.Event{{Offset: 10, Index: 0, Event: staleEv}}); err != nil {
		t.Fatalf("delayed gen-4 WriteBatch: %v", err)
	} else if revised {
		t.Fatalf("delayed gen-4 WriteBatch unexpectedly revised upgraded PG event")
	}
	got, _, err := db.ReadEvents(ctx, ref, 0, 0)
	if err != nil || len(got) != 1 || got[0].Text != "confirmed pg gen4" {
		t.Fatalf("delayed gen-4 overwrote upgraded PG event: %+v err=%v", got, err)
	}

	// Advancing session to gen 5 with a new event and reopening must NOT bump untouched gen-4 event to gen 5.
	sess5 := sess4
	sess5.SourceGeneration = 5
	if _, err := db.WriteBatchWithRevision(ctx, sess5, []store.Event{{Offset: 20, Index: 0, Event: engine.Event{Time: now, Type: engine.TypeAssistant, Text: "gen5 extra"}}}); err != nil {
		t.Fatal(err)
	}
	db.Close()

	db2, err := postgres.Open(ctx, scopedURL)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	rev5 := engine.Event{Time: now, Type: engine.TypeAssistant, Text: "legit pg gen5 revision"}
	if revised, err := db2.WriteBatchWithRevision(ctx, sess5, []store.Event{{Offset: 10, Index: 0, Event: rev5}}); err != nil || !revised {
		t.Fatalf("gen-5 revision after PG reopen failed: revised=%v err=%v", revised, err)
	}
	got, _, err = db2.ReadEvents(ctx, ref, 0, 0)
	if err != nil || len(got) != 2 || got[0].Text != "legit pg gen5 revision" {
		t.Fatalf("unexpected PG events after gen-5 revision: %+v err=%v", got, err)
	}
}

func TestPostgresOpenUpgradesFromPreBranch69f3b63Schema(t *testing.T) {
	rawURL := os.Getenv("ONEAGENT_TEST_DATABASE_URL")
	if rawURL == "" {
		t.Skip("ONEAGENT_TEST_DATABASE_URL not set")
	}
	ctx := t.Context()
	schemaName := fmt.Sprintf("upgrade_69f3b63_%d", time.Now().UnixNano())
	adminPool, err := pgxpool.New(ctx, rawURL)
	if err != nil {
		t.Fatal(err)
	}
	defer adminPool.Close()
	if _, err := adminPool.Exec(ctx, "CREATE SCHEMA "+schemaName); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = adminPool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+schemaName+" CASCADE")
	})
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	q := parsed.Query()
	q.Set("search_path", schemaName)
	parsed.RawQuery = q.Encode()
	scopedURL := parsed.String()

	pool, err := pgxpool.New(ctx, scopedURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	// Seed the exact pre-branch 69f3b63 schema (no source_generation on sessions,
	// events, turn_images, or turn_result_summaries, and no bound_cwd on turn_images).
	legacyDDL := `
CREATE TABLE sessions (
	machine    text NOT NULL,
	engine     text NOT NULL,
	native_id  text NOT NULL,
	cwd        text NOT NULL,
	workspace  text NOT NULL DEFAULT '',
	workspace_id text NOT NULL DEFAULT '',
	title      text NOT NULL DEFAULT '',
	started_at timestamptz,
	updated_at timestamptz NOT NULL,
	managed_id text,
	status     text,
	state      text NOT NULL DEFAULT '',
	model      text NOT NULL DEFAULT '',
	effort     text NOT NULL DEFAULT '',
	owner      text NOT NULL DEFAULT '',
	archived   boolean NOT NULL DEFAULT false,
	parent     text NOT NULL DEFAULT '',
	parent_thread_id text NOT NULL DEFAULT '',
	agent_path text NOT NULL DEFAULT '',
	project_id text NOT NULL DEFAULT '',
	project_name text NOT NULL DEFAULT '',
	project_path text NOT NULL DEFAULT '',
	PRIMARY KEY (machine, engine, native_id)
);
CREATE TABLE events (
	id          bigserial PRIMARY KEY,
	machine     text NOT NULL,
	engine      text NOT NULL,
	native_id   text NOT NULL,
	file_offset bigint NOT NULL,
	idx         int NOT NULL,
	ts          timestamptz,
	type        text NOT NULL,
	body        text NOT NULL DEFAULT '',
	tool        text NOT NULL DEFAULT '',
	call_id     text NOT NULL DEFAULT '',
	input       text NOT NULL DEFAULT '',
	output      text NOT NULL DEFAULT '',
	parts       jsonb NOT NULL DEFAULT 'null',
	UNIQUE (machine, engine, native_id, file_offset, idx)
);
CREATE TABLE commands (
	id          bigserial PRIMARY KEY,
	machine     text NOT NULL,
	payload     jsonb NOT NULL,
	created_at  timestamptz NOT NULL DEFAULT now(),
	claimed_at  timestamptz,
	finished_at timestamptz,
	output      text NOT NULL DEFAULT '',
	error       text NOT NULL DEFAULT ''
);
CREATE TABLE turn_image_blobs (
	digest text PRIMARY KEY,
	data bytea NOT NULL
);
CREATE TABLE turn_images (
	machine text NOT NULL,
	engine text NOT NULL,
	native_id text NOT NULL,
	id text NOT NULL,
	turn_id text NOT NULL,
	asset jsonb NOT NULL,
	digest text REFERENCES turn_image_blobs(digest),
	PRIMARY KEY (machine, engine, native_id, id)
);
CREATE TABLE turn_result_summaries (
	machine text NOT NULL,
	engine text NOT NULL,
	native_id text NOT NULL,
	turn_id text NOT NULL,
	body jsonb NOT NULL,
	PRIMARY KEY (machine, engine, native_id, turn_id)
);
`
	if _, err := pool.Exec(ctx, legacyDDL); err != nil {
		t.Fatalf("seed legacy 69f3b63 schema: %v", err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	ref := store.Ref{Machine: "mac", Engine: "codex", NativeID: "legacy-69f3b63"}
	// Minimal valid 1x1 PNG bytes.
	pngBytes := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89,
		0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41, 0x54,
		0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00, 0x05, 0x00, 0x01,
		0x0d, 0x0a, 0x2d, 0xb4,
		0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae, 0x42, 0x60, 0x82,
	}
	if _, err := pool.Exec(ctx, `INSERT INTO sessions (machine, engine, native_id, cwd, updated_at) VALUES ($1,$2,$3,$4,$5)`,
		ref.Machine, ref.Engine, ref.NativeID, "/tmp/legacy-dir/", now); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO turn_image_blobs (digest, data) VALUES ($1,$2)`, "legacy-digest", pngBytes); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO turn_images (machine, engine, native_id, id, turn_id, asset, digest) VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		ref.Machine, ref.Engine, ref.NativeID, "img_legacy_ready", "turn_1", `{"id":"img_legacy_ready","name":"shot.png","mime":"image/png","status":"ready"}`, "legacy-digest"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO turn_images (machine, engine, native_id, id, turn_id, asset, digest) VALUES ($1,$2,$3,$4,$5,$6,NULL)`,
		ref.Machine, ref.Engine, ref.NativeID, "img_legacy_missing", "turn_1", `{"id":"img_legacy_missing","name":"miss.png","status":"missing"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO events (machine, engine, native_id, file_offset, idx, ts, type, body, parts) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		ref.Machine, ref.Engine, ref.NativeID, 1, 0, now, engine.TypeAssistant, "old ![a](shot.png)",
		`[{"type":"text","text":"old "},{"type":"image","attachment_id":"img_legacy_ready","status":"ready"}]`); err != nil {
		t.Fatal(err)
	}

	// postgres.Open must migrate cleanly from 69f3b63 without SQLSTATE 42703.
	db, err := postgres.Open(ctx, scopedURL)
	if err != nil {
		t.Fatalf("postgres.Open upgrade from 69f3b63 failed: %v", err)
	}
	defer db.Close()

	var readyBound, missingBound string
	if err := pool.QueryRow(ctx, `SELECT bound_cwd FROM turn_images WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id=$4`,
		ref.Machine, ref.Engine, ref.NativeID, "img_legacy_ready").Scan(&readyBound); err != nil {
		t.Fatal(err)
	}
	if readyBound != "/tmp/legacy-dir" {
		t.Fatalf("expected normalized bound_cwd=/tmp/legacy-dir, got %q", readyBound)
	}
	if err := pool.QueryRow(ctx, `SELECT bound_cwd FROM turn_images WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id=$4`,
		ref.Machine, ref.Engine, ref.NativeID, "img_legacy_missing").Scan(&missingBound); err != nil {
		t.Fatal(err)
	}
	if missingBound != "" {
		t.Fatalf("missing placeholder unexpectedly got bound_cwd=%q", missingBound)
	}

	// Switching CWD at gen=0 without re-uploading must invalidate the upgraded legacy image.
	rowB := store.Session{Ref: ref, CWD: "/tmp/new-dir", Updated: now.Add(time.Second), SourceGeneration: 0}
	if err := db.WriteBatch(ctx, rowB, nil); err != nil {
		t.Fatalf("WriteBatch CWD switch after upgrade: %v", err)
	}
	evs, _, err := db.ReadEvents(ctx, ref, 0, 0)
	if err != nil || len(evs) != 1 || len(evs[0].Parts) != 2 || evs[0].Parts[1].Status != "missing" {
		t.Fatalf("upgraded legacy relative image survived CWD switch: %+v err=%v", evs, err)
	}
	if img, err := db.GetTurnImage(ctx, ref, "img_legacy_ready"); err == nil && (img.Asset.Status == "ready" || len(img.Data) > 0) {
		t.Fatalf("upgraded legacy blob leaked after CWD switch: status=%q len=%d", img.Asset.Status, len(img.Data))
	}

	// Simulate upgrading from Round 57 schema where turn_image_pruned carried
	// single-slot pending_* columns holding an already-uploaded candidate awaiting summary.
	if _, err := pool.Exec(ctx, `DROP TABLE turn_image_pruned_candidates`); err != nil {
		t.Fatalf("drop turn_image_pruned_candidates to simulate r57 schema: %v", err)
	}
	if _, err := pool.Exec(ctx, `ALTER TABLE turn_image_pruned
		ADD COLUMN pending_asset jsonb,
		ADD COLUMN pending_digest text REFERENCES turn_image_blobs(digest),
		ADD COLUMN pending_bound_cwd text NOT NULL DEFAULT ''`); err != nil {
		t.Fatalf("add r57 pending columns: %v", err)
	}
	r57Digest := turnresult.Digest(pngBytes)
	if _, err := pool.Exec(ctx, `INSERT INTO turn_image_blobs(digest, data) VALUES($1, $2) ON CONFLICT DO NOTHING`, r57Digest, pngBytes); err != nil {
		t.Fatal(err)
	}
	r57Asset := turnresult.Asset{ID: "img_r57_pending", Name: "migrated.png", MIME: "image/png", Version: r57Digest, Status: "ready", Size: int64(len(pngBytes))}
	r57AssetJSON, _ := json.Marshal(r57Asset)
	if _, err := pool.Exec(ctx, `INSERT INTO turn_image_pruned(machine, engine, native_id, turn_id, id, source_generation, pending_asset, pending_digest, pending_bound_cwd)
		VALUES($1, $2, $3, $4, $5, 0, $6, $7, $8)`,
		ref.Machine, ref.Engine, ref.NativeID, "turn_r57_mig", r57Asset.ID, r57AssetJSON, r57Digest, "/tmp/new-dir"); err != nil {
		t.Fatal(err)
	}
	db2, err := postgres.Open(ctx, scopedURL)
	if err != nil {
		t.Fatalf("postgres.Open upgrade from r57 pending schema failed: %v", err)
	}
	defer db2.Close()
	// Sending ONLY the matching ready summary after upgrade must promote the migrated candidate.
	if err := db2.PutTurnSummaryAt(ctx, ref, "turn_r57_mig", turnresult.Reply{Images: []turnresult.Asset{r57Asset}}, 0); err != nil {
		t.Fatalf("PutTurnSummaryAt after r57 migration: %v", err)
	}
	migratedImg, err := db2.GetTurnImage(ctx, ref, r57Asset.ID)
	if err != nil || !bytes.Equal(migratedImg.Data, pngBytes) {
		t.Fatalf("migrated r57 pending candidate lost after upgrade: len=%d err=%v", len(migratedImg.Data), err)
	}
	// Legacy r57 pending_* columns must remain intact during rolling upgrades so
	// still-running r57 instances do not hit SQLSTATE 42703, and promoting the
	// migrated candidate clears the legacy pending_digest slot.
	var legacyPendingDigest string
	if err := pool.QueryRow(ctx, `SELECT COALESCE(pending_digest, '') FROM turn_image_pruned WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4 AND id=$5`,
		ref.Machine, ref.Engine, ref.NativeID, "turn_r57_mig", r57Asset.ID).Scan(&legacyPendingDigest); err != nil {
		t.Fatalf("rolling upgrade compatibility broken: r57 pending_digest query failed: %v", err)
	}
	if legacyPendingDigest != "" {
		t.Fatalf("expected legacy pending_digest cleared on promotion, got %q", legacyPendingDigest)
	}
	// Live rolling-upgrade write: while db2 is ALREADY open (after startup
	// migration), simulate a still-running r57 replica parking a new image into
	// turn_image_pruned.pending_* (without touching turn_image_pruned_candidates).
	// db2 receiving the matching ready summary must promote it immediately
	// without reopening.
	liveR57Asset := turnresult.Asset{ID: "img_r57_live_rolling", Name: "live.png", MIME: "image/png", Version: r57Digest, Status: "ready", Size: int64(len(pngBytes))}
	liveR57JSON, _ := json.Marshal(liveR57Asset)
	if _, err := pool.Exec(ctx, `INSERT INTO turn_image_pruned(machine, engine, native_id, turn_id, id, source_generation, pending_asset, pending_digest, pending_bound_cwd)
		VALUES($1, $2, $3, $4, $5, 0, $6, $7, $8)`,
		ref.Machine, ref.Engine, ref.NativeID, "turn_r57_live", liveR57Asset.ID, liveR57JSON, r57Digest, "/tmp/new-dir"); err != nil {
		t.Fatal(err)
	}
	if err := db2.PutTurnSummaryAt(ctx, ref, "turn_r57_live", turnresult.Reply{Images: []turnresult.Asset{liveR57Asset}}, 0); err != nil {
		t.Fatalf("PutTurnSummaryAt for live r57 pending candidate: %v", err)
	}
	liveImg, err := db2.GetTurnImage(ctx, ref, liveR57Asset.ID)
	if err != nil || !bytes.Equal(liveImg.Data, pngBytes) {
		t.Fatalf("live r57 pending candidate not promoted on open store: len=%d err=%v", len(liveImg.Data), err)
	}
	if err := pool.QueryRow(ctx, `SELECT COALESCE(pending_digest, '') FROM turn_image_pruned WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4 AND id=$5`,
		ref.Machine, ref.Engine, ref.NativeID, "turn_r57_live", liveR57Asset.ID).Scan(&legacyPendingDigest); err != nil || legacyPendingDigest != "" {
		t.Fatalf("expected live r57 pending_digest cleared after promotion, got %q err=%v", legacyPendingDigest, err)
	}
	// Rolling-upgrade DB trigger guard: a pre-revision legacy Gateway replica
	// (no set_config oneagent.summary_writer='v2', no summary_revision column)
	// must NOT overwrite a revisioned summary or turn_image at the same
	// generation, while a higher-generation write resets summary_revision to 0.
	var greenBuf bytes.Buffer
	greenImg := image.NewRGBA(image.Rect(0, 0, 2, 2))
	greenImg.SetRGBA(0, 0, color.RGBA{R: 10, G: 210, B: 40, A: 255})
	if err := png.Encode(&greenBuf, greenImg); err != nil {
		t.Fatal(err)
	}
	greenBytes := greenBuf.Bytes()
	greenDigest := turnresult.Digest(greenBytes)
	turnTrig := "turn_r62_trig_guard"
	trigAssetA := turnresult.Asset{ID: "img_r62_trig_guard", Name: "a.png", MIME: "image/png", Version: r57Digest, Status: "ready", Size: int64(len(pngBytes))}
	trigAssetB := turnresult.Asset{ID: "img_r62_trig_guard", Name: "b.png", MIME: "image/png", Version: greenDigest, Status: "ready", Size: int64(len(greenBytes))}
	if err := db2.PutTurnImage(ctx, store.TurnImage{
		Ref: ref, TurnID: turnTrig, Asset: trigAssetB, Data: greenBytes, SourceGeneration: 5, SummaryRevision: 10,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db2.PutTurnSummaryAt(ctx, ref, turnTrig, turnresult.Reply{Revision: 10, Images: []turnresult.Asset{trigAssetB}}, 5); err != nil {
		t.Fatal(err)
	}
	// Legacy pre-revision Gateway UPSERT at gen=5 (attempting to revert to A without touching summary_revision).
	legacySumBodyA, _ := json.Marshal(turnresult.Reply{Images: []turnresult.Asset{trigAssetA}})
	if _, err := pool.Exec(ctx, `INSERT INTO turn_result_summaries(machine,engine,native_id,turn_id,body,source_generation)
		VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT (machine,engine,native_id,turn_id)
		DO UPDATE SET body=EXCLUDED.body, source_generation=EXCLUDED.source_generation
		WHERE EXCLUDED.source_generation >= turn_result_summaries.source_generation`,
		ref.Machine, ref.Engine, ref.NativeID, turnTrig, legacySumBodyA, 5); err != nil {
		t.Fatalf("legacy same-gen summary upsert errored: %v", err)
	}
	legacyAssetAJSON, _ := json.Marshal(trigAssetA)
	if _, err := pool.Exec(ctx, `INSERT INTO turn_images(machine,engine,native_id,id,turn_id,asset,digest,source_generation,bound_cwd)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,'') ON CONFLICT (machine,engine,native_id,id)
		DO UPDATE SET asset=EXCLUDED.asset, digest=EXCLUDED.digest, source_generation=EXCLUDED.source_generation
		WHERE EXCLUDED.source_generation >= turn_images.source_generation`,
		ref.Machine, ref.Engine, ref.NativeID, trigAssetA.ID, turnTrig, legacyAssetAJSON, r57Digest, 5); err != nil {
		t.Fatalf("legacy same-gen image upsert errored: %v", err)
	}
	if gotSum, err := db2.GetTurnSummary(ctx, ref, turnTrig); err != nil || len(gotSum.Images) != 1 || gotSum.Images[0].Version != greenDigest {
		t.Fatalf("legacy gateway overwrote revisioned summary at same gen: %+v err=%v", gotSum, err)
	}
	var keptRev int64
	if err := pool.QueryRow(ctx, `SELECT summary_revision FROM turn_result_summaries WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4`,
		ref.Machine, ref.Engine, ref.NativeID, turnTrig).Scan(&keptRev); err != nil || keptRev != 10 {
		t.Fatalf("expected summary_revision=10 intact, got %d err=%v", keptRev, err)
	}
	if gotTrigImg, err := db2.GetTurnImage(ctx, ref, trigAssetA.ID); err != nil || !bytes.Equal(gotTrigImg.Data, greenBytes) {
		t.Fatalf("legacy gateway overwrote revisioned turn_image at same gen: len=%d err=%v", len(gotTrigImg.Data), err)
	}
	// Legacy pre-revision Gateway empty-summary prune transaction at gen=5:
	// even after summary UPSERT is blocked by trigger, subsequent legacy DELETE
	// on turn_images / turn_image_cwd_staging and INSERT into turn_image_pruned
	// must NOT delete revisioned B@10 or plant a bogus tombstone.
	legacyEmptyBody, _ := json.Marshal(turnresult.Reply{})
	if _, err := pool.Exec(ctx, `INSERT INTO turn_result_summaries(machine,engine,native_id,turn_id,body,source_generation)
		VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT (machine,engine,native_id,turn_id)
		DO UPDATE SET body=EXCLUDED.body, source_generation=EXCLUDED.source_generation
		WHERE EXCLUDED.source_generation >= turn_result_summaries.source_generation`,
		ref.Machine, ref.Engine, ref.NativeID, turnTrig, legacyEmptyBody, 5); err != nil {
		t.Fatalf("legacy same-gen empty summary upsert errored: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM turn_images
		WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4 AND source_generation<=$5 AND id=ANY($6::text[])`,
		ref.Machine, ref.Engine, ref.NativeID, turnTrig, 5, []string{trigAssetB.ID}); err != nil {
		t.Fatalf("legacy same-gen image delete errored: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO turn_image_pruned(machine,engine,native_id,turn_id,id,source_generation)
		VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT (machine,engine,native_id,turn_id,id)
		DO UPDATE SET source_generation=GREATEST(turn_image_pruned.source_generation, EXCLUDED.source_generation)`,
		ref.Machine, ref.Engine, ref.NativeID, turnTrig, trigAssetB.ID, 5); err != nil {
		t.Fatalf("legacy same-gen prune tombstone insert errored: %v", err)
	}
	if gotSumAfterPrune, err := db2.GetTurnSummary(ctx, ref, turnTrig); err != nil || len(gotSumAfterPrune.Images) != 1 || gotSumAfterPrune.Images[0].Version != greenDigest {
		t.Fatalf("legacy same-gen prune altered revisioned summary: %+v err=%v", gotSumAfterPrune, err)
	}
	if gotImgAfterPrune, err := db2.GetTurnImage(ctx, ref, trigAssetB.ID); err != nil || !bytes.Equal(gotImgAfterPrune.Data, greenBytes) {
		t.Fatalf("legacy same-gen prune deleted revisioned turn_image B@10: len=%d err=%v", len(gotImgAfterPrune.Data), err)
	}
	var bogusPruned int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM turn_image_pruned WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4 AND id=$5`,
		ref.Machine, ref.Engine, ref.NativeID, turnTrig, trigAssetB.ID).Scan(&bogusPruned); err != nil || bogusPruned != 0 {
		t.Fatalf("legacy same-gen prune inserted bogus tombstone: count=%d err=%v", bogusPruned, err)
	}
	// Legacy Gateway UPSERT + prune at strictly higher gen=6 MUST succeed and reset summary_revision to 0.
	if _, err := pool.Exec(ctx, `INSERT INTO turn_result_summaries(machine,engine,native_id,turn_id,body,source_generation)
		VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT (machine,engine,native_id,turn_id)
		DO UPDATE SET body=EXCLUDED.body, source_generation=EXCLUDED.source_generation
		WHERE EXCLUDED.source_generation >= turn_result_summaries.source_generation`,
		ref.Machine, ref.Engine, ref.NativeID, turnTrig, legacySumBodyA, 6); err != nil {
		t.Fatalf("legacy higher-gen summary upsert errored: %v", err)
	}
	if gotSum6, err := db2.GetTurnSummary(ctx, ref, turnTrig); err != nil || len(gotSum6.Images) != 1 || gotSum6.Images[0].Version != r57Digest {
		t.Fatalf("legacy higher-gen summary upsert did not advance to gen=6: %+v err=%v", gotSum6, err)
	}
	if err := pool.QueryRow(ctx, `SELECT summary_revision FROM turn_result_summaries WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4`,
		ref.Machine, ref.Engine, ref.NativeID, turnTrig).Scan(&keptRev); err != nil || keptRev != 0 {
		t.Fatalf("expected legacy higher-gen upsert to reset summary_revision=0, got %d err=%v", keptRev, err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM turn_images
		WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4 AND source_generation<=$5 AND id=ANY($6::text[])`,
		ref.Machine, ref.Engine, ref.NativeID, turnTrig, 6, []string{trigAssetB.ID}); err != nil {
		t.Fatalf("legacy higher-gen image delete errored: %v", err)
	}
	if _, err := db2.GetTurnImage(ctx, ref, trigAssetB.ID); !errors.Is(err, turnresult.ErrNotFound) {
		t.Fatalf("expected legacy higher-gen delete to remove gen=5 image, got err=%v", err)
	}
	// Rolling-upgrade mixed sequence: OLD replica uploads unversioned image
	// (summary_revision=0) at gen=5 FIRST, NEW replica publishes revisioned
	// summary (summary_revision=10) referencing it, then OLD replica attempts
	// same-gen empty prune + DELETE turn_images -> image must NOT be deleted.
	turnUnverImg := "turn_r64_unver_img_trig"
	unverImgAsset := turnresult.Asset{ID: "img_r64_unver_trig", Name: "u.png", MIME: "image/png", Version: greenDigest, Status: "ready", Size: int64(len(greenBytes))}
	unverImgJSON, _ := json.Marshal(unverImgAsset)
	if _, err := pool.Exec(ctx, `INSERT INTO turn_images(machine,engine,native_id,id,turn_id,asset,digest,source_generation,bound_cwd,summary_revision)
		VALUES($1,$2,$3,$4,$5,$6,$7,5,'',0)`,
		ref.Machine, ref.Engine, ref.NativeID, unverImgAsset.ID, turnUnverImg, unverImgJSON, greenDigest); err != nil {
		t.Fatal(err)
	}
	if err := db2.PutTurnSummaryAt(ctx, ref, turnUnverImg, turnresult.Reply{Revision: 10, Images: []turnresult.Asset{unverImgAsset}}, 5); err != nil {
		t.Fatal(err)
	}
	// Legacy OLD replica same-gen UPDATE trying to overwrite unversioned B@0
	// (referenced by revisioned summary rev=10) with stale bytes A MUST be blocked.
	unverImgAssetA := unverImgAsset
	unverImgAssetA.Version = r57Digest
	unverImgAssetA.Size = int64(len(pngBytes))
	unverImgAJSON, _ := json.Marshal(unverImgAssetA)
	if _, err := pool.Exec(ctx, `INSERT INTO turn_images(machine,engine,native_id,id,turn_id,asset,digest,source_generation,bound_cwd)
		VALUES($1,$2,$3,$4,$5,$6,$7,5,'') ON CONFLICT (machine,engine,native_id,id)
		DO UPDATE SET asset=EXCLUDED.asset, digest=EXCLUDED.digest, source_generation=EXCLUDED.source_generation
		WHERE EXCLUDED.source_generation >= turn_images.source_generation`,
		ref.Machine, ref.Engine, ref.NativeID, unverImgAsset.ID, turnUnverImg, unverImgAJSON, r57Digest); err != nil {
		t.Fatalf("legacy same-gen image upsert for unversioned image errored: %v", err)
	}
	if gotUnverAfterUpd, err := db2.GetTurnImage(ctx, ref, unverImgAsset.ID); err != nil || !bytes.Equal(gotUnverAfterUpd.Data, greenBytes) {
		t.Fatalf("legacy same-gen UPDATE overwrote unversioned image referenced by revisioned summary: len=%d err=%v", len(gotUnverAfterUpd.Data), err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO turn_result_summaries(machine,engine,native_id,turn_id,body,source_generation)
		VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT (machine,engine,native_id,turn_id)
		DO UPDATE SET body=EXCLUDED.body, source_generation=EXCLUDED.source_generation
		WHERE EXCLUDED.source_generation >= turn_result_summaries.source_generation`,
		ref.Machine, ref.Engine, ref.NativeID, turnUnverImg, legacyEmptyBody, 5); err != nil {
		t.Fatalf("legacy empty summary upsert for unversioned image errored: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM turn_images
		WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4 AND source_generation<=$5 AND id=ANY($6::text[])`,
		ref.Machine, ref.Engine, ref.NativeID, turnUnverImg, 5, []string{unverImgAsset.ID}); err != nil {
		t.Fatalf("legacy image delete for unversioned image errored: %v", err)
	}
	if gotUnverImg, err := db2.GetTurnImage(ctx, ref, unverImgAsset.ID); err != nil || !bytes.Equal(gotUnverImg.Data, greenBytes) {
		t.Fatalf("legacy same-gen prune deleted unversioned image referenced by revisioned summary: len=%d err=%v", len(gotUnverImg.Data), err)
	}
	// Cross-turn unversioned image (turn_id=turn_cross_old, rev=0) referenced by
	// another turn's revisioned summary (turn_cross_new, rev=10) must also resist
	// legacy same-gen UPDATE and DELETE.
	turnCrossOld := "turn_r65_cross_old"
	turnCrossNew := "turn_r65_cross_new"
	crossImgAsset := turnresult.Asset{ID: "img_r65_cross_unver", Name: "c.png", MIME: "image/png", Version: greenDigest, Status: "ready", Size: int64(len(greenBytes))}
	crossImgJSON, _ := json.Marshal(crossImgAsset)
	crossImgAssetA := crossImgAsset
	crossImgAssetA.Version = r57Digest
	crossImgAssetA.Size = int64(len(pngBytes))
	crossImgAJSON, _ := json.Marshal(crossImgAssetA)
	if _, err := pool.Exec(ctx, `INSERT INTO turn_images(machine,engine,native_id,id,turn_id,asset,digest,source_generation,bound_cwd,summary_revision)
		VALUES($1,$2,$3,$4,$5,$6,$7,5,'',0)`,
		ref.Machine, ref.Engine, ref.NativeID, crossImgAsset.ID, turnCrossOld, crossImgJSON, greenDigest); err != nil {
		t.Fatal(err)
	}
	if err := db2.PutTurnSummaryAt(ctx, ref, turnCrossNew, turnresult.Reply{Revision: 10, Images: []turnresult.Asset{crossImgAsset}}, 5); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO turn_images(machine,engine,native_id,id,turn_id,asset,digest,source_generation,bound_cwd)
		VALUES($1,$2,$3,$4,$5,$6,$7,5,'') ON CONFLICT (machine,engine,native_id,id)
		DO UPDATE SET asset=EXCLUDED.asset, digest=EXCLUDED.digest, source_generation=EXCLUDED.source_generation
		WHERE EXCLUDED.source_generation >= turn_images.source_generation`,
		ref.Machine, ref.Engine, ref.NativeID, crossImgAsset.ID, turnCrossOld, crossImgAJSON, r57Digest); err != nil {
		t.Fatalf("legacy cross-turn image upsert errored: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM turn_images
		WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4 AND source_generation<=$5 AND id=ANY($6::text[])`,
		ref.Machine, ref.Engine, ref.NativeID, turnCrossOld, 5, []string{crossImgAsset.ID}); err != nil {
		t.Fatalf("legacy cross-turn image delete errored: %v", err)
	}
	if gotCrossImg, err := db2.GetTurnImage(ctx, ref, crossImgAsset.ID); err != nil || !bytes.Equal(gotCrossImg.Data, greenBytes) {
		t.Fatalf("legacy same-gen op modified/deleted cross-turn unversioned image: len=%d err=%v", len(gotCrossImg.Data), err)
	}
	// Legacy higher-gen (gen=6) UPDATE on unversioned image when no gen>=6
	// revisioned summary exists must still succeed (rolling-upgrade gen reset).
	if _, err := pool.Exec(ctx, `INSERT INTO turn_images(machine,engine,native_id,id,turn_id,asset,digest,source_generation,bound_cwd)
		VALUES($1,$2,$3,$4,$5,$6,$7,6,'') ON CONFLICT (machine,engine,native_id,id)
		DO UPDATE SET asset=EXCLUDED.asset, digest=EXCLUDED.digest, source_generation=EXCLUDED.source_generation
		WHERE EXCLUDED.source_generation >= turn_images.source_generation`,
		ref.Machine, ref.Engine, ref.NativeID, unverImgAsset.ID, turnUnverImg, unverImgAJSON, r57Digest); err != nil {
		t.Fatalf("legacy higher-gen image upsert for unversioned image errored: %v", err)
	}
	if gotUnverHigher, err := db2.GetTurnImage(ctx, ref, unverImgAsset.ID); err != nil || !bytes.Equal(gotUnverHigher.Data, pngBytes) {
		t.Fatalf("expected legacy higher-gen UPDATE to advance unversioned image to gen=6: len=%d err=%v", len(gotUnverHigher.Data), err)
	}
	// Rolling-upgrade cross-gen delete protection: unversioned gen=5 image
	// referenced as ready by a gen=6 revisioned summary on another turn must NOT
	// be deleted by a legacy replica pruning the original gen=5 turn.
	turnCrossGenOld := "turn_r66_xgen_old"
	turnCrossGenNew := "turn_r66_xgen_new"
	xgenAsset := turnresult.Asset{ID: "img_r66_xgen_unver", Name: "x.png", MIME: "image/png", Version: greenDigest, Status: "ready", Size: int64(len(greenBytes))}
	xgenAssetJSON, _ := json.Marshal(xgenAsset)
	if _, err := pool.Exec(ctx, `INSERT INTO turn_images(machine,engine,native_id,id,turn_id,asset,digest,source_generation,bound_cwd,summary_revision)
		VALUES($1,$2,$3,$4,$5,$6,$7,5,'',0)`,
		ref.Machine, ref.Engine, ref.NativeID, xgenAsset.ID, turnCrossGenOld, xgenAssetJSON, greenDigest); err != nil {
		t.Fatal(err)
	}
	if err := db2.PutTurnSummaryAt(ctx, ref, turnCrossGenNew, turnresult.Reply{Revision: 10, Images: []turnresult.Asset{xgenAsset}}, 6); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM turn_images
		WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4 AND source_generation<=$5 AND id=ANY($6::text[])`,
		ref.Machine, ref.Engine, ref.NativeID, turnCrossGenOld, 6, []string{xgenAsset.ID}); err != nil {
		t.Fatalf("legacy cross-gen delete errored: %v", err)
	}
	if gotXGen, err := db2.GetTurnImage(ctx, ref, xgenAsset.ID); err != nil || !bytes.Equal(gotXGen.Data, greenBytes) {
		t.Fatalf("legacy replica deleted gen=5 unversioned image referenced as ready by gen=6 revisioned summary: len=%d err=%v", len(gotXGen.Data), err)
	}
	// Round 68 Finding #5: Rolling-upgrade BEFORE INSERT guard: after A hands
	// off to B and B removes the last reference (leaving turn_images empty and
	// turn_image_pruned tombstones at gen=5), an old 69f3b63 Gateway executing
	// raw INSERT INTO turn_images ... ON CONFLICT DO NOTHING must NOT resurrect
	// the pruned image (for turn A, turn B, or empty TurnID).
	turnLegInsA := "turn_r68_leg_ins_a"
	turnLegInsB := "turn_r68_leg_ins_b"
	legInsAsset := turnresult.Asset{ID: "img_r68_leg_ins_01", Name: "ins.png", MIME: "image/png", Version: greenDigest, Status: "ready", Size: int64(len(greenBytes))}
	legInsJSON, _ := json.Marshal(legInsAsset)
	if err := db2.PutTurnImage(ctx, store.TurnImage{Ref: ref, TurnID: turnLegInsA, Asset: legInsAsset, Data: greenBytes, SourceGeneration: 6, SummaryRevision: 1}); err != nil {
		t.Fatal(err)
	}
	if err := db2.PutTurnSummaryAt(ctx, ref, turnLegInsA, turnresult.Reply{Revision: 1, Images: []turnresult.Asset{legInsAsset}}, 6); err != nil {
		t.Fatal(err)
	}
	if err := db2.PutTurnSummaryAt(ctx, ref, turnLegInsB, turnresult.Reply{Revision: 1, Images: []turnresult.Asset{legInsAsset}}, 6); err != nil {
		t.Fatal(err)
	}
	if err := db2.PutTurnSummaryAt(ctx, ref, turnLegInsA, turnresult.Reply{Revision: 2}, 6); err != nil {
		t.Fatal(err)
	}
	if err := db2.PutTurnSummaryAt(ctx, ref, turnLegInsB, turnresult.Reply{Revision: 2}, 6); err != nil {
		t.Fatal(err)
	}
	if _, err := db2.GetTurnImage(ctx, ref, legInsAsset.ID); !errors.Is(err, turnresult.ErrNotFound) {
		t.Fatalf("expected pruned image deleted before legacy insert replay, got err=%v", err)
	}
	for _, replayTurn := range []string{turnLegInsA, turnLegInsB, ""} {
		if _, err := pool.Exec(ctx, `INSERT INTO turn_images(machine,engine,native_id,id,turn_id,asset,digest,source_generation)
			VALUES($1,$2,$3,$4,$5,$6,$7,6) ON CONFLICT DO NOTHING`,
			ref.Machine, ref.Engine, ref.NativeID, legInsAsset.ID, replayTurn, legInsJSON, greenDigest); err != nil {
			t.Fatalf("legacy 69f3b63 insert replay (%q) errored: %v", replayTurn, err)
		}
		if _, err := db2.GetTurnImage(ctx, ref, legInsAsset.ID); !errors.Is(err, turnresult.ErrNotFound) {
			t.Fatalf("legacy 69f3b63 INSERT (%q) resurrected pruned image: err=%v", replayTurn, err)
		}
	}
	// Round 69 Finding #1: Concurrent legacy 69f3b63 INSERT while a v2 prune
	// transaction is still uncommitted MUST serialize behind the same per-ref
	// advisory lock so it observes the committed tombstone and cannot resurrect
	// the pruned image after the v2 transaction commits.
	turnConc := "turn_r69_conc_prune"
	concAsset := turnresult.Asset{ID: "img_r69_conc_00001", Name: "conc.png", MIME: "image/png", Version: greenDigest, Status: "ready", Size: int64(len(greenBytes))}
	concAssetJSON, _ := json.Marshal(concAsset)
	if err := db2.PutTurnImage(ctx, store.TurnImage{Ref: ref, TurnID: turnConc, Asset: concAsset, Data: greenBytes, SourceGeneration: 6, SummaryRevision: 1}); err != nil {
		t.Fatal(err)
	}
	if err := db2.PutTurnSummaryAt(ctx, ref, turnConc, turnresult.Reply{Revision: 1, Images: []turnresult.Asset{concAsset}}, 6); err != nil {
		t.Fatal(err)
	}
	v2Tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = v2Tx.Rollback(ctx) }()
	if _, err := v2Tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 7501002)), set_config('oneagent.summary_writer', 'v2', true)`, ref.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := v2Tx.Exec(ctx, `UPDATE turn_result_summaries SET body=$5, summary_revision=2
		WHERE machine=$1 AND engine=$2 AND native_id=$3 AND turn_id=$4`,
		ref.Machine, ref.Engine, ref.NativeID, turnConc, legacyEmptyBody); err != nil {
		t.Fatal(err)
	}
	if _, err := v2Tx.Exec(ctx, `DELETE FROM turn_images WHERE machine=$1 AND engine=$2 AND native_id=$3 AND id=$4`,
		ref.Machine, ref.Engine, ref.NativeID, concAsset.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := v2Tx.Exec(ctx, `INSERT INTO turn_image_pruned(machine,engine,native_id,turn_id,id,source_generation,pruned_digests,summary_revision)
		VALUES($1,$2,$3,$4,$5,6,$6,2)`,
		ref.Machine, ref.Engine, ref.NativeID, turnConc, concAsset.ID, []string{greenDigest}); err != nil {
		t.Fatal(err)
	}
	legacyDone := make(chan error, 1)
	go func() {
		_, execErr := pool.Exec(ctx, `INSERT INTO turn_images(machine,engine,native_id,id,turn_id,asset,digest,source_generation)
			VALUES($1,$2,$3,$4,$5,$6,$7,6) ON CONFLICT DO NOTHING`,
			ref.Machine, ref.Engine, ref.NativeID, concAsset.ID, turnConc, concAssetJSON, greenDigest)
		legacyDone <- execErr
	}()
	select {
	case err := <-legacyDone:
		t.Fatalf("concurrent legacy INSERT did not block behind v2 per-ref advisory lock (err=%v)", err)
	case <-time.After(80 * time.Millisecond):
	}
	if err := v2Tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-legacyDone; err != nil {
		t.Fatalf("concurrent legacy INSERT returned error after v2 commit: %v", err)
	}
	if _, err := db2.GetTurnImage(ctx, ref, concAsset.ID); !errors.Is(err, turnresult.ErrNotFound) {
		t.Fatalf("concurrent legacy 69f3b63 INSERT resurrected image pruned by v2 transaction: err=%v", err)
	}
	// Round 70 Finding #1: Concurrent legacy 69f3b63 PutTurnImage (which inserts
	// into turn_image_blobs before guard_turn_image_revision_insert acquires the
	// per-ref advisory lock) and v2 db2.PutTurnImage uploading the EXACT same
	// brand-new digest on the same ref MUST NOT deadlock (SQLSTATE 40P01).
	dlImg := image.NewRGBA(image.Rect(0, 0, 2, 2))
	dlImg.Set(0, 0, color.RGBA{R: 12, G: 34, B: 56, A: 255})
	dlImg.Set(1, 1, color.RGBA{R: 78, G: 90, B: 123, A: 255})
	var dlBuf bytes.Buffer
	if err := png.Encode(&dlBuf, dlImg); err != nil {
		t.Fatal(err)
	}
	dlBytes := dlBuf.Bytes()
	dlDigest := turnresult.Digest(dlBytes)
	dlAsset := turnresult.Asset{ID: "img_r70_deadlock_01", Name: "dl.png", MIME: "image/png", Version: dlDigest, Status: "ready", Size: int64(len(dlBytes))}
	dlAssetJSON, _ := json.Marshal(dlAsset)
	legacyTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = legacyTx.Rollback(ctx) }()
	if _, err := legacyTx.Exec(ctx, `INSERT INTO turn_image_blobs(digest, data) VALUES($1, $2) ON CONFLICT DO NOTHING`, dlDigest, dlBytes); err != nil {
		t.Fatal(err)
	}
	v2DL := make(chan error, 1)
	go func() {
		v2DL <- db2.PutTurnImage(ctx, store.TurnImage{
			Ref: ref, TurnID: "turn_r70_dl_v2_0001", Asset: dlAsset, Data: dlBytes,
			SourceGeneration: 6, SummaryRevision: 2,
		})
	}()
	// Wait briefly so db2.PutTurnImage is blocked on the uncommitted blob key
	// BEFORE acquiring the per-ref advisory lock; legacyTx must now acquire
	// the per-ref advisory lock inside guard_turn_image_revision_insert and
	// commit without 40P01 deadlock.
	select {
	case err := <-v2DL:
		t.Fatalf("v2 PutTurnImage returned before uncommitted blob tx finished (err=%v)", err)
	case <-time.After(80 * time.Millisecond):
	}
	if _, err := legacyTx.Exec(ctx, `INSERT INTO turn_images(machine,engine,native_id,id,turn_id,asset,digest,source_generation)
		VALUES($1,$2,$3,$4,$5,$6,$7,6) ON CONFLICT DO NOTHING`,
		ref.Machine, ref.Engine, ref.NativeID, dlAsset.ID, "turn_r70_dl_leg_001", dlAssetJSON, dlDigest); err != nil {
		t.Fatalf("legacyTx INSERT INTO turn_images failed (possible 40P01 deadlock): %v", err)
	}
	if err := legacyTx.Commit(ctx); err != nil {
		t.Fatalf("legacyTx commit failed: %v", err)
	}
	if err := <-v2DL; err != nil {
		t.Fatalf("v2 PutTurnImage failed after legacyTx commit (possible 40P01 deadlock): %v", err)
	}
	gotDL, err := db2.GetTurnImage(ctx, ref, dlAsset.ID)
	if err != nil || !bytes.Equal(gotDL.Data, dlBytes) {
		t.Fatalf("Round 70 Finding #1: GetTurnImage after concurrent blob upload failed: len=%d err=%v", len(gotDL.Data), err)
	}
	// Round 71 Finding #5: Rejected (stale generation) AND dropped (unauthorized
	// zero-revision) uploads with brand-new blobs must roll back cleanly without
	// leaving orphan rows in turn_image_blobs.
	makeDistinctPNG := func(r, g, b byte) ([]byte, string) {
		im := image.NewRGBA(image.Rect(0, 0, 3, 3))
		im.Set(0, 0, color.RGBA{R: r, G: g, B: b, A: 255})
		im.Set(2, 2, color.RGBA{R: b, G: r, B: g, A: 255})
		var buf bytes.Buffer
		if err := png.Encode(&buf, im); err != nil {
			t.Fatal(err)
		}
		raw := buf.Bytes()
		return raw, turnresult.Digest(raw)
	}
	orphanStaleBytes, orphanStaleDigest := makeDistinctPNG(91, 12, 203)
	var staleErr *store.StaleGenerationError
	if err := db2.PutTurnImage(ctx, store.TurnImage{
		Ref: ref, TurnID: "turn_r71_orphan_001",
		Asset:            turnresult.Asset{ID: "img_r71_orphan_0001", Name: "o.png", MIME: "image/png", Version: orphanStaleDigest, Status: "ready", Size: int64(len(orphanStaleBytes))},
		Data:             orphanStaleBytes,
		SourceGeneration: 1, // stale: remote is at 6
		SummaryRevision:  1,
	}); !errors.As(err, &staleErr) {
		t.Fatalf("Round 71 Finding #5: expected StaleGenerationError, got %v", err)
	}
	var orphanExists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM turn_image_blobs WHERE digest=$1)`, orphanStaleDigest).Scan(&orphanExists); err != nil {
		t.Fatal(err)
	}
	if orphanExists {
		t.Fatalf("Round 71 Finding #5: stale rejected PutTurnImage left orphan blob %s in turn_image_blobs", orphanStaleDigest)
	}
	orphanZeroBytes, orphanZeroDigest := makeDistinctPNG(44, 188, 77)
	// dlAsset is currently at gen=6, rev=2 in turn_images; an unauthorized zero-rev
	// upload with wrong bytes must be ignored and roll back its new blob too.
	if err := db2.PutTurnImage(ctx, store.TurnImage{
		Ref: ref, TurnID: "",
		Asset:            turnresult.Asset{ID: dlAsset.ID, Name: "u.png", MIME: "image/png", Version: orphanZeroDigest, Status: "ready", Size: int64(len(orphanZeroBytes))},
		Data:             orphanZeroBytes,
		SourceGeneration: 6,
		SummaryRevision:  0,
	}); err != nil {
		t.Fatalf("Round 71 Finding #5: unauthorized zero-rev upload errored: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM turn_image_blobs WHERE digest=$1)`, orphanZeroDigest).Scan(&orphanExists); err != nil {
		t.Fatal(err)
	}
	if orphanExists {
		t.Fatalf("Round 71 Finding #5: unauthorized zero-rev PutTurnImage left orphan blob %s in turn_image_blobs", orphanZeroDigest)
	}
	// Third Open on upgraded schema must remain idempotent.
	db3, err := postgres.Open(ctx, scopedURL)
	if err != nil {
		t.Fatalf("third postgres.Open failed: %v", err)
	}
	db3.Close()
}

func TestCrossCWDHistoricalSummaryImageDoesNotRescanEventsOnSteadyMetadataBatches(t *testing.T) {
	db, dbURL := storetest.Postgres(t)
	ctx := t.Context()

	now := time.Now().UTC().Truncate(time.Second)
	ref := store.Ref{Machine: "mac-r48-perf", Engine: "codex", NativeID: "steady-metadata-noscan"}
	rowB := store.Session{Ref: ref, CWD: "/tmp/dir-b", Updated: now, SourceGeneration: 1}
	evs := make([]store.Event, 0, 64)
	for i := range 64 {
		attID := fmt.Sprintf("img_hist_%02d", i)
		evs = append(evs, store.Event{
			Offset: int64(i + 1),
			Index:  0,
			Event: engine.Event{
				Time: now.Add(time.Duration(i) * time.Millisecond),
				Type: engine.TypeAssistant,
				Text: fmt.Sprintf("pic %d ![p](shot_%d.png)", i, i),
				Parts: []engine.MessagePart{
					{Type: "text", Text: fmt.Sprintf("pic %d ", i)},
					{Type: "image", AttachmentID: attID, Status: "missing"},
				},
			},
		})
	}
	if err := db.WriteBatch(ctx, rowB, evs); err != nil {
		t.Fatal(err)
	}

	// Minimal valid 1x1 PNG representing a historical managed worker summary image from dir-a.
	pngBytes := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89,
		0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41, 0x54,
		0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00, 0x05, 0x00, 0x01,
		0x0d, 0x0a, 0x2d, 0xb4,
		0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae, 0x42, 0x60, 0x82,
	}
	if err := db.PutTurnImage(ctx, store.TurnImage{
		Ref: ref, TurnID: "turn_worker_a", SourceGeneration: 1, SourceCWD: "/tmp/dir-a",
		Asset: turnresult.Asset{
			ID: "img_worker_dir_a", Name: "shot.png", MIME: "image/png",
			Status: "ready", Size: int64(len(pngBytes)),
		},
		Data: pngBytes,
	}); err != nil {
		t.Fatal(err)
	}

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	// Close the setup pool so its backend exits and publishes all prior stats.
	db.Close()

	readTableScans := func(relname string) int64 {
		if _, err := pool.Exec(ctx, `SELECT pg_stat_clear_snapshot()`); err != nil {
			t.Fatal(err)
		}
		var total int64
		if err := pool.QueryRow(ctx, `SELECT COALESCE(seq_scan, 0) + COALESCE(idx_scan, 0) FROM pg_stat_user_tables WHERE relname = $1`, relname).Scan(&total); err != nil {
			t.Fatal(err)
		}
		return total
	}
	waitForScans := func(relname string, minTotal int64) int64 {
		deadline := time.Now().Add(2 * time.Second)
		for {
			cur := readTableScans(relname)
			if cur >= minTotal || time.Now().After(deadline) {
				return cur
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	sessionsBefore := readTableScans("sessions")
	eventsBefore := readTableScans("events")

	db2, err := postgres.Open(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		meta := rowB
		meta.Updated = now.Add(time.Duration(i+1) * time.Second)
		if err := db2.WriteBatch(ctx, meta, nil); err != nil {
			db2.Close()
			t.Fatalf("metadata batch %d: %v", i, err)
		}
	}
	// Closing db2 forces its PostgreSQL backend to flush stats before exiting.
	db2.Close()

	// Confirm db2's session scans are visible in pg_stat_user_tables before asserting events delta == 0.
	if gotSess := waitForScans("sessions", sessionsBefore+3); gotSess < sessionsBefore+3 {
		t.Fatalf("pg_stat_user_tables did not observe sessions scans from db2: before=%d after=%d", sessionsBefore, gotSess)
	}
	eventsAfter := readTableScans("events")
	if eventsAfter != eventsBefore {
		t.Fatalf("steady-state metadata batches rescanned events table: before=%d after=%d", eventsBefore, eventsAfter)
	}

	// Positive control: verify ReadEvents actually increments events scan count, and historical worker image remains readable.
	db3, err := postgres.Open(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db3.ReadEvents(ctx, ref, 0, 0); err != nil {
		db3.Close()
		t.Fatal(err)
	}
	got, err := db3.GetTurnImage(ctx, ref, "img_worker_dir_a")
	db3.Close()
	if err != nil || got.Asset.Status != "ready" || len(got.Data) != len(pngBytes) {
		t.Fatalf("historical worker dir-a summary image lost: status=%q len=%d err=%v", got.Asset.Status, len(got.Data), err)
	}
	if gotEv := waitForScans("events", eventsAfter+1); gotEv < eventsAfter+1 {
		t.Fatalf("positive control failed: ReadEvents did not increment events scans: before=%d after=%d", eventsAfter, gotEv)
	}
}

func TestSameCWDPutTurnImageRetrySkipsBlobTableRead(t *testing.T) {
	db, dbURL := storetest.Postgres(t)
	ctx := t.Context()

	now := time.Now().UTC().Truncate(time.Second)
	ref := store.Ref{Machine: "mac-r50-perf", Engine: "codex", NativeID: "same-cwd-no-blob-read"}
	rowA := store.Session{Ref: ref, CWD: "/tmp/dir-a", Updated: now, SourceGeneration: 1}
	if err := db.WriteBatch(ctx, rowA, nil); err != nil {
		t.Fatal(err)
	}
	// Build a deterministic incompressible ~64 KiB PNG so PostgreSQL stores
	// turn_image_blobs.data out-of-line in TOAST; FK checks only touch the PK
	// index, whereas SELECT data FROM turn_image_blobs must read TOAST blocks.
	img := image.NewRGBA(image.Rect(0, 0, 128, 128))
	var rng uint32 = 0x12345678
	for i := range img.Pix {
		rng = rng*1664525 + 1013904223
		img.Pix[i] = byte(rng >> 24)
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	pngBytes := pngBuf.Bytes()
	if len(pngBytes) < 16<<10 {
		t.Fatalf("expected TOAST-sized PNG (>=16 KiB), got %d bytes", len(pngBytes))
	}
	item := store.TurnImage{
		Ref: ref, TurnID: "turn_r50_same_cwd", SourceGeneration: 1, SourceCWD: "/tmp/dir-a",
		Asset: turnresult.Asset{
			ID: "img_r50_same_cwd", Name: "shot.png", MIME: "image/png",
			Version: turnresult.Digest(pngBytes), Status: "ready", Size: int64(len(pngBytes)),
		},
		Data: pngBytes,
	}
	if err := db.PutTurnImage(ctx, item); err != nil {
		t.Fatal(err)
	}
	db.Close()

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	readTableScans := func(relname string) int64 {
		if _, err := pool.Exec(ctx, `SELECT pg_stat_clear_snapshot()`); err != nil {
			t.Fatal(err)
		}
		var total int64
		if err := pool.QueryRow(ctx, `SELECT COALESCE(seq_scan, 0) + COALESCE(idx_scan, 0) FROM pg_stat_user_tables WHERE schemaname = current_schema() AND relname = $1`, relname).Scan(&total); err != nil {
			t.Fatal(err)
		}
		return total
	}
	readBlobToastBlocks := func() int64 {
		if _, err := pool.Exec(ctx, `SELECT pg_stat_clear_snapshot()`); err != nil {
			t.Fatal(err)
		}
		var total int64
		if err := pool.QueryRow(ctx, `SELECT COALESCE(toast_blks_read, 0) + COALESCE(toast_blks_hit, 0) FROM pg_statio_user_tables WHERE schemaname = current_schema() AND relname = 'turn_image_blobs'`).Scan(&total); err != nil {
			t.Fatal(err)
		}
		return total
	}
	waitFor := func(read func() int64, minTotal int64) int64 {
		deadline := time.Now().Add(2 * time.Second)
		for {
			cur := read()
			if cur >= minTotal || time.Now().After(deadline) {
				return cur
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	turnImagesBefore := readTableScans("turn_images")
	toastBefore := readBlobToastBlocks()

	db2, err := postgres.Open(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if err := db2.PutTurnImage(ctx, item); err != nil {
			db2.Close()
			t.Fatalf("same-CWD retry %d: %v", i, err)
		}
	}
	// Close db2 so its PostgreSQL backend flushes all table/IO stats before exiting.
	db2.Close()

	if gotTI := waitFor(func() int64 { return readTableScans("turn_images") }, turnImagesBefore+3); gotTI < turnImagesBefore+3 {
		t.Fatalf("pg_stat_user_tables did not observe turn_images scans from db2: before=%d after=%d", turnImagesBefore, gotTI)
	}
	toastAfter := readBlobToastBlocks()
	if toastAfter != toastBefore {
		t.Fatalf("same-CWD PutTurnImage retries read TOAST blob data from turn_image_blobs: before=%d after=%d", toastBefore, toastAfter)
	}

	// Positive control: a real GetTurnImage DOES read TOAST data from turn_image_blobs and must be observed.
	db3, err := postgres.Open(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	got, err := db3.GetTurnImage(ctx, ref, item.Asset.ID)
	db3.Close()
	if err != nil || !bytes.Equal(got.Data, pngBytes) {
		t.Fatalf("GetTurnImage mismatch: len=%d want=%d err=%v", len(got.Data), len(pngBytes), err)
	}
	if gotToast := waitFor(readBlobToastBlocks, toastAfter+1); gotToast < toastAfter+1 {
		t.Fatalf("positive control failed: GetTurnImage did not increment turn_image_blobs TOAST reads: before=%d after=%d", toastAfter, gotToast)
	}
}

func TestLookupTurnSummaryAssetUsesGinIndexOnLargeHistory(t *testing.T) {
	db, dbURL := storetest.Postgres(t)
	ctx := t.Context()

	ref := store.Ref{Machine: "mac-r64-gin", Engine: "codex", NativeID: "large-4096-turns"}
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	// Seed 4,096 turn summaries in one SQL statement so the planner has realistic
	// row statistics, then verify LookupTurnSummaryAsset resolves the earliest
	// turn's image via the GIN index without scanning the full history in Go.
	firstID := "img_0000000000000000000000000000000000000000000000000000000000000001"
	firstVer := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if _, err := pool.Exec(ctx, `INSERT INTO turn_result_summaries(machine,engine,native_id,turn_id,body,source_generation,summary_revision)
		SELECT $1, $2, $3,
		       'turn_r64_' || lpad(g::text, 5, '0'),
		       jsonb_build_object('review', jsonb_build_object('summary', jsonb_build_object()), 'images', jsonb_build_array(
		           jsonb_build_object(
		               'id', CASE WHEN g = 1 THEN $4 ELSE 'img_' || lpad(to_hex(g), 64, '0') END,
		               'name', 'p.png', 'mime', 'image/png',
		               'version', CASE WHEN g = 1 THEN $5 ELSE lpad(to_hex(g), 64, 'b') END,
		               'status', 'ready', 'size', 77
		           )
		       )),
		       1, g
		FROM generate_series(1, 4096) AS g`,
		ref.Machine, ref.Engine, ref.NativeID, firstID, firstVer); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `ANALYZE turn_result_summaries`); err != nil {
		t.Fatal(err)
	}

	got, found, err := db.LookupTurnSummaryAsset(ctx, ref, firstID)
	if err != nil || !found || got.ID != firstID || got.Version != firstVer {
		t.Fatalf("LookupTurnSummaryAsset on 4096 turns failed: got=%+v found=%v err=%v", got, found, err)
	}

	rows, err := pool.Query(ctx, `EXPLAIN (FORMAT TEXT) SELECT r.turn_id, r.body, r.source_generation, r.summary_revision FROM turn_result_summaries r
		WHERE r.machine=$1 AND r.engine=$2 AND r.native_id=$3
		  AND r.body->'images' @> jsonb_build_array(jsonb_build_object('id', $4::text))
		  AND NOT EXISTS (
		      SELECT 1 FROM sessions s
		      WHERE s.machine=r.machine AND s.engine=r.engine AND s.native_id=r.native_id AND s.owner<>''
		  )
		ORDER BY r.source_generation DESC, r.summary_revision DESC, r.turn_id DESC
		LIMIT 1`, ref.Machine, ref.Engine, ref.NativeID, firstID)
	if err != nil {
		t.Fatal(err)
	}
	var planLines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		planLines = append(planLines, line)
	}
	rows.Close()
	plan := ""
	for _, l := range planLines {
		plan += l + "\n"
	}
	if !bytes.Contains([]byte(plan), []byte("turn_result_summaries_images_gin")) {
		t.Fatalf("expected LookupTurnSummaryAsset plan to use turn_result_summaries_images_gin, got:\n%s", plan)
	}
}
