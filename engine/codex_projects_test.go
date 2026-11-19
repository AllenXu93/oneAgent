package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func writeCodexGlobal(t *testing.T, root string, fields map[string]any) {
	t.Helper()
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, ".codex-global-state.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func projectState(t *testing.T, root string) {
	t.Helper()
	execTestDB(t, filepath.Join(root, "state_5.sqlite"),
		`CREATE TABLE projects (id TEXT PRIMARY KEY,name TEXT)`,
		`CREATE TABLE project_roots (project_id TEXT,position INTEGER,path TEXT)`,
		`CREATE TABLE threads (id TEXT PRIMARY KEY,project_id TEXT)`,
		`INSERT INTO projects VALUES ('new','Current Name'),('other','Other')`,
		`INSERT INTO project_roots VALUES ('new',0,'/projects/main'),('new',1,'/projects/secondary'),('other',0,'/other')`,
		`INSERT INTO threads VALUES ('pending',NULL),('assigned','other'),('unassigned',NULL)`,
	)
}

func migrationGlobal(root string, completed bool) map[string]any {
	return map[string]any{
		"local-projects":                                                  map[string]any{"legacy": map[string]any{"id": "legacy", "name": "Old Name", "rootPaths": []string{"/old"}}},
		"thread-project-assignments":                                      map[string]any{"pending": map[string]any{"projectKind": "local", "projectId": "legacy"}, "assigned": map[string]any{"projectKind": "local", "projectId": "legacy"}},
		"thread-project-membership-host-ids":                              map[string]string{"pending": "local", "assigned": "local"},
		"app-server-project-id-by-legacy-project-id-by-host":              map[string]any{"local:" + root: map[string]string{"legacy": "new"}},
		"electron-owner-value:app-server-projects-migration-by-host:test": map[string]any{"local:" + root: map[string]bool{"projectsMigrated": true, "threadAssignmentsMigrated": completed}},
	}
}

func TestCodexProjectsDuringMigration(t *testing.T) {
	root := t.TempDir()
	projectState(t, root)
	writeCodexGlobal(t, root, migrationGlobal(root, false))
	snapshot := codexProjects(root)
	for _, tc := range []struct{ id, wantID, wantName, wantPath string }{
		{"pending", "new", "Current Name", "/projects/main"},
		{"assigned", "other", "Other", "/other"},
	} {
		meta := SessionMeta{CWD: "/worktrees/execution", InitialCWD: "/outside"}
		(SessionFile{NativeID: tc.id, Projects: snapshot}).ApplyProject(&meta)
		if meta.ProjectID != tc.wantID || meta.ProjectName != tc.wantName || meta.ProjectPath != tc.wantPath || meta.CWD != "/worktrees/execution" {
			t.Fatalf("%s metadata = %+v", tc.id, meta)
		}
	}
	// A second native root matches the same project but still displays its first root.
	meta := SessionMeta{InitialCWD: "/projects/secondary/nested", CWD: "/worktree"}
	(SessionFile{NativeID: "inferred", Projects: snapshot}).ApplyProject(&meta)
	if meta.ProjectID != "new" || meta.ProjectPath != "/projects/main" {
		t.Fatalf("secondary root = %+v", meta)
	}
}

func TestCodexProjectsLegacyAndProjectless(t *testing.T) {
	root := t.TempDir()
	global := map[string]any{
		"local-projects":                     map[string]any{"legacy": map[string]any{"id": "legacy", "name": "Old Project", "rootPaths": []string{"/root", "/second"}}},
		"thread-project-assignments":         map[string]any{"thread": map[string]string{"projectKind": "local", "projectId": "legacy"}, "remote": map[string]string{"projectKind": "local", "projectId": "legacy"}},
		"thread-project-membership-host-ids": map[string]string{"remote": "ssh:other"},
		"projectless-thread-ids":             []string{"out"},
	}
	writeCodexGlobal(t, root, global)
	snapshot := codexProjects(root)
	meta := SessionMeta{InitialCWD: "/outside", CWD: "/execution"}
	(SessionFile{NativeID: "thread", Projects: snapshot}).ApplyProject(&meta)
	if meta.ProjectID != "legacy" || meta.ProjectName != "Old Project" || meta.ProjectPath != "/root" {
		t.Fatalf("legacy = %+v", meta)
	}
	meta.InitialCWD = "/root/child"
	(SessionFile{NativeID: "out", Projects: snapshot}).ApplyProject(&meta)
	if meta.ProjectID != "" || meta.ProjectName != "" || meta.ProjectPath != "" || meta.CWD != "/execution" {
		t.Fatalf("projectless = %+v", meta)
	}
	if _, ok := snapshot.Assignments["remote"]; ok {
		t.Fatal("remote assignment leaked into local snapshot")
	}
}

func TestCodexProjectsCompletedMigrationAndUnavailableState(t *testing.T) {
	root := t.TempDir()
	projectState(t, root)
	writeCodexGlobal(t, root, migrationGlobal(root, true))
	meta := SessionMeta{ProjectID: "old", ProjectName: "Old", ProjectPath: "/old", InitialCWD: "/projects/main/work", CWD: "/execution"}
	(SessionFile{NativeID: "pending", Projects: codexProjects(root)}).ApplyProject(&meta)
	if meta.ProjectID != "" || meta.ProjectPath != "" {
		t.Fatalf("completed migration restored legacy assignment: %+v", meta)
	}
	// A temporarily unreadable side store cannot turn an ambiguous DB NULL into
	// an explicit removal, nor replace the last known project by path inference.
	if err := os.WriteFile(filepath.Join(root, ".codex-global-state.json"), []byte(`{"unfinished":`), 0600); err != nil {
		t.Fatal(err)
	}
	meta.ProjectID, meta.ProjectName, meta.ProjectPath = "known", "Known", "/known"
	changed := (SessionFile{NativeID: "pending", Projects: codexProjects(root)}).ApplyProject(&meta)
	if changed || meta.ProjectID != "known" || meta.ProjectName != "Known" || meta.ProjectPath != "/known" {
		t.Fatalf("unavailable state cleared metadata: %+v", meta)
	}
}

func TestCodexProjectInferenceUsesLongestRootAndRejectsTies(t *testing.T) {
	snapshot := &SessionProjects{CanInfer: true, Candidates: []SessionProject{
		sessionProject("wide", "Wide", []string{"/repo"}),
		sessionProject("nested", "Nested", []string{"/repo/nested"}),
	}}
	file := SessionFile{Projects: snapshot}
	meta := SessionMeta{InitialCWD: "/repo/nested/subdir", CWD: "/elsewhere"}
	file.ApplyProject(&meta)
	if meta.ProjectID != "nested" {
		t.Fatalf("longest root = %+v", meta)
	}
	meta.InitialCWD = "/repo-sibling"
	file.ApplyProject(&meta)
	if meta.ProjectID != "" {
		t.Fatalf("matched path without boundary: %+v", meta)
	}
	snapshot.Candidates = append(snapshot.Candidates, sessionProject("tie", "Tie", []string{"/repo/nested"}))
	meta.InitialCWD = "/repo/nested/subdir"
	file.ApplyProject(&meta)
	if meta.ProjectID != "" {
		t.Fatalf("guessed an ambiguous project: %+v", meta)
	}
}

func TestCodexProjectsCatalogAndOlderSchemas(t *testing.T) {
	root := t.TempDir()
	projectState(t, root)
	execTestDB(t, filepath.Join(root, "sqlite", "codex.db"),
		`CREATE TABLE local_thread_catalog (host_id TEXT,thread_id TEXT,project_id TEXT)`,
		`INSERT INTO local_thread_catalog VALUES ('local','catalog-only','new'),('ssh:remote','remote-only','other'),('local','assigned','new')`,
	)
	snapshot := codexProjects(root)
	if snapshot.Assignments["catalog-only"].ID != "new" || snapshot.Assignments["assigned"].ID != "other" {
		t.Fatalf("catalog/state precedence = %+v", snapshot.Assignments)
	}
	if _, ok := snapshot.Assignments["remote-only"]; ok {
		t.Fatal("remote catalog membership leaked")
	}
	old := t.TempDir()
	execTestDB(t, filepath.Join(old, "state_5.sqlite"), `CREATE TABLE threads (id TEXT,title TEXT)`)
	execTestDB(t, filepath.Join(old, "sqlite", "codex.db"), `CREATE TABLE local_thread_catalog (thread_id TEXT,display_title TEXT)`)
	meta := SessionMeta{ProjectID: "retained", InitialCWD: "/root"}
	if (SessionFile{Projects: codexProjects(old)}).ApplyProject(&meta) || meta.ProjectID != "retained" {
		t.Fatalf("old schema destroyed metadata: %+v", meta)
	}
}

func TestCodexIncompleteDatabaseSnapshotCannotRemoveProject(t *testing.T) {
	root := t.TempDir()
	projectState(t, root)
	writeCodexGlobal(t, root, migrationGlobal(root, true))
	if err := os.WriteFile(filepath.Join(root, "state_6.sqlite"), []byte("broken database"), 0600); err != nil {
		t.Fatal(err)
	}
	meta := SessionMeta{ProjectID: "known", ProjectName: "Known", ProjectPath: "/known", InitialCWD: "/projects/main"}
	if (SessionFile{NativeID: "pending", Projects: codexProjects(root)}).ApplyProject(&meta) || meta.ProjectID != "known" {
		t.Fatalf("partial DB snapshot cleared project: %+v", meta)
	}
}

func TestCodexIncompleteSnapshotDoesNotApplyStaleLegacyMembership(t *testing.T) {
	for _, migrated := range []bool{false, true} {
		name := "legacy assignment"
		if migrated {
			name = "legacy projectless"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			projectState(t, root)
			global := migrationGlobal(root, migrated)
			if migrated {
				global["projectless-thread-ids"] = []string{"pending"}
			}
			writeCodexGlobal(t, root, global)
			if err := os.WriteFile(filepath.Join(root, "state_6.sqlite"), []byte("temporarily unreadable database"), 0600); err != nil {
				t.Fatal(err)
			}
			meta := SessionMeta{ProjectID: "known", ProjectName: "Known", ProjectPath: "/known", InitialCWD: "/projects/main"}
			if (SessionFile{NativeID: "pending", Projects: codexProjects(root)}).ApplyProject(&meta) || meta.ProjectID != "known" || meta.ProjectName != "Known" || meta.ProjectPath != "/known" {
				t.Fatalf("incomplete snapshot applied stale legacy ownership: %+v", meta)
			}
		})
	}
}

func TestCodexMigratedProjectsDoNotResurrectDeletedLegacyProject(t *testing.T) {
	root := t.TempDir()
	execTestDB(t, filepath.Join(root, "state_5.sqlite"),
		`CREATE TABLE projects (id TEXT PRIMARY KEY,name TEXT)`,
		`CREATE TABLE project_roots (project_id TEXT,position INTEGER,path TEXT)`,
		`CREATE TABLE threads (id TEXT PRIMARY KEY,project_id TEXT)`,
	)
	writeCodexGlobal(t, root, migrationGlobal(root, true))
	snapshot := codexProjects(root)
	meta := SessionMeta{InitialCWD: "/old/subdir"}
	(SessionFile{NativeID: "new-thread", Projects: snapshot}).ApplyProject(&meta)
	if meta.ProjectID != "" || len(snapshot.Candidates) != 0 {
		t.Fatalf("deleted project resurrected: %+v %+v", meta, snapshot.Candidates)
	}
}
