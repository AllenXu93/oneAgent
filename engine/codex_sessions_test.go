package engine

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

// codex names a thread in its own stores: the desktop catalog, and the state file older
// versions wrote.
func TestCodexTitlesComeFromItsStores(t *testing.T) {
	root := t.TempDir()
	ids := []string{
		"019a0000-0000-7000-8000-000000000001",
		"019a0000-0000-7000-8000-000000000002",
		"019a0000-0000-7000-8000-000000000003",
		"019a0000-0000-7000-8000-000000000004",
		"019a0000-0000-7000-8000-000000000005",
	}
	for _, id := range ids {
		path := filepath.Join(root, "sessions", "2024", "01", "01", "rollout-2024-01-01T10-00-00-"+id+".jsonl")
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	execTestDB(t, filepath.Join(root, "state_5.sqlite"),
		`CREATE TABLE threads (id text primary key, name text, title text)`,
		`INSERT INTO threads VALUES ('`+ids[0]+`', 'Old Name', 'First message')`,
		`INSERT INTO threads VALUES ('`+ids[1]+`', '', 'First message')`,
		`INSERT INTO threads VALUES ('`+ids[3]+`', '', '')`,
	)
	// A state file from before the name column: the title still names the thread.
	execTestDB(t, filepath.Join(root, "state_6.sqlite"),
		`CREATE TABLE threads (id text primary key, title text)`,
		`INSERT INTO threads VALUES ('`+ids[4]+`', 'Only Title')`,
	)
	execTestDB(t, filepath.Join(root, "sqlite", "codex.db"),
		`CREATE TABLE local_thread_catalog (thread_id text, display_title text)`,
		`INSERT INTO local_thread_catalog VALUES ('`+ids[0]+`', 'Catalog Name')`,
		`INSERT INTO local_thread_catalog VALUES ('`+ids[2]+`', 'Catalog Only')`,
		`INSERT INTO local_thread_catalog VALUES ('`+ids[3]+`', '')`,
	)

	files, err := (codexSessions{}).Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	titles := map[string]string{}
	for _, file := range files {
		titles[file.NativeID] = file.Title
	}
	want := map[string]string{
		ids[0]: "Catalog Name", // the catalog is newer than the state file
		ids[1]: "First message",
		ids[2]: "Catalog Only",
		ids[3]: "",
		ids[4]: "Only Title",
	}
	for id, title := range want {
		if titles[id] != title {
			t.Errorf("%s: title %q, want %q", id, titles[id], title)
		}
	}
}

// A machine that never ran codex has no stores, and that is not an error.
func TestCodexDiscoverWithoutTitleStores(t *testing.T) {
	root := t.TempDir()
	id := "019a0000-0000-7000-8000-000000000001"
	path := filepath.Join(root, "sessions", "2024", "01", "01", "rollout-2024-01-01T10-00-00-"+id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	files, err := (codexSessions{}).Discover(root)
	if err != nil || len(files) != 1 || files[0].Title != "" {
		t.Fatalf("files = %+v, err = %v", files, err)
	}
}

// execTestDB writes a sqlite file and closes it, so the read-only open sees everything.
func execTestDB(t *testing.T, path string, statements ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range statements {
		if _, err = db.Exec(statement); err != nil {
			_ = db.Close()
			t.Fatal(err)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCodexThreadRelationships(t *testing.T) {
	for _, tc := range []struct {
		name, payload, parent, path string
		forked                      bool
	}{
		{"ordinary", `{"source":"vscode","cwd":"/work"}`, "", "", false},
		{"user fork", `{"forked_from_id":"original","source":"cli"}`, "", "", true},
		{"top level", `{"parent_thread_id":"parent","agent_path":"/root/worker","source":"cli"}`, "parent", "/root/worker", false},
		{"spawn fallback", `{"source":{"subagent":{"thread_spawn":{"parent_thread_id":"parent","agent_path":"/root/worker","depth":1}}}}`, "parent", "/root/worker", false},
		{"top level wins", `{"parent_thread_id":"top","agent_path":"/root/top","source":{"subagent":{"thread_spawn":{"parent_thread_id":"nested","agent_path":"/root/nested"}}}}`, "top", "/root/top", false},
		{"other subagent mode", `{"forked_from_id":"original","source":{"subagent":"review"}}`, "", "", true},
		{"legacy", `{"cwd":"/work"}`, "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var meta SessionMeta
			line := []byte(`{"type":"session_meta","payload":` + tc.payload + `}`)
			(codexSessions{}).ParseLine(line, &meta)
			if meta.ParentThreadID != tc.parent || meta.AgentPath != tc.path || meta.Forked != tc.forked || meta.CodexMetadataVersion != CodexMetadataVersion {
				t.Fatalf("metadata = %+v", meta)
			}
			// A later turn_context has no relationships and must not clear them.
			(codexSessions{}).ParseLine([]byte(`{"type":"turn_context","payload":{"model":"m1"}}`), &meta)
			if meta.ParentThreadID != tc.parent || meta.AgentPath != tc.path {
				t.Fatalf("turn_context cleared relationships: %+v", meta)
			}
		})
	}
}
