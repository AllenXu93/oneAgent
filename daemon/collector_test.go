//go:build darwin || linux

package daemon

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/workspace"
)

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
