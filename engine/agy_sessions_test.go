package engine

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

// agy names a conversation in its summaries database, not in the transcript.
func TestAgyTitlesComeFromItsSummaries(t *testing.T) {
	root := t.TempDir()
	for _, id := range []string{"named", "preview", "bare"} {
		path := filepath.Join(root, "brain", id, ".system_generated", "logs", "transcript.jsonl")
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(`{"source":"USER_EXPLICIT","type":"USER_INPUT","content":"hi"}`+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(root, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TABLE conversation_summaries (conversation_id text, title text, preview text)`); err != nil {
		t.Fatal(err)
	}
	for _, row := range [][3]string{
		{"named", "Casual Greeting", "hi"},
		{"preview", "", "Run the tests"},
		{"bare", "", ""},
	} {
		if _, err = db.Exec(`INSERT INTO conversation_summaries VALUES (?, ?, ?)`, row[0], row[1], row[2]); err != nil {
			t.Fatal(err)
		}
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}

	files, err := (agySessions{}).Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	titles := map[string]string{}
	for _, file := range files {
		titles[file.NativeID] = file.Title
	}
	want := map[string]string{"named": "Casual Greeting", "preview": "Run the tests", "bare": ""}
	for id, title := range want {
		if titles[id] != title {
			t.Errorf("%s: title %q, want %q", id, titles[id], title)
		}
	}
}

// A machine that never ran agy has no summaries database, and it is not an error.
func TestAgyDiscoverWithoutSummaries(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "brain", "a1", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	files, err := (agySessions{}).Discover(root)
	if err != nil || len(files) != 1 || files[0].Title != "" {
		t.Fatalf("files = %+v, err = %v", files, err)
	}
}
