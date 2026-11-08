package engine

import (
	"os"
	"path/filepath"
	"testing"
)

// Claude Code records its own session names in the transcript: a custom-title row when
// someone names the session (--name, /rename), an ai-title row when it generates one. A
// generated name replaces an earlier guess but never a name someone chose.
func TestClaudeSessionTitles(t *testing.T) {
	var meta SessionMeta
	// collect.Read derives this from the first user message before any title row.
	meta.Title = "Now: injected context"
	row := func(raw string) {
		t.Helper()
		if events, _ := (claudeSessions{}).ParseLine([]byte(raw), &meta); len(events) != 0 {
			t.Fatalf("a title row produced events: %+v", events)
		}
	}
	row(`{"type":"ai-title","aiTitle":"  Reconcile   the  two titles ","sessionId":"s"}`)
	if meta.Title != "Reconcile the two titles" || meta.TitleNamed {
		t.Fatalf("ai title = %q, named = %v", meta.Title, meta.TitleNamed)
	}
	row(`{"type":"ai-title","aiTitle":"A later guess","sessionId":"s"}`)
	if meta.Title != "A later guess" || meta.TitleNamed {
		t.Fatalf("second ai title = %q, named = %v", meta.Title, meta.TitleNamed)
	}
	row(`{"type":"custom-title","customTitle":"fix login","sessionId":"s"}`)
	if meta.Title != "fix login" || !meta.TitleNamed {
		t.Fatalf("custom title = %q, named = %v", meta.Title, meta.TitleNamed)
	}
	row(`{"type":"ai-title","aiTitle":"Ignored guess","sessionId":"s"}`)
	if meta.Title != "fix login" {
		t.Fatalf("a guess replaced the chosen name: %q", meta.Title)
	}
	row(`{"type":"custom-title","customTitle":"second name","sessionId":"s"}`)
	if meta.Title != "second name" {
		t.Fatalf("rename = %q", meta.Title)
	}
}

// A session's subagents write their own transcripts beside it. They hold real
// model calls, so Discover lists them as files of their session, with an id no
// session file can collide with.
func TestClaudeDiscoversSubagentTranscripts(t *testing.T) {
	root := t.TempDir()
	write := func(rel string) {
		t.Helper()
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("projects/-w-src/session-1.jsonl")
	write("projects/-w-src/session-1/subagents/agent-a.jsonl")
	write("projects/-w-src/session-1/subagents/agent-b.jsonl")
	files, err := (claudeSessions{}).Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]SessionFile{}
	for _, file := range files {
		byID[file.NativeID] = file
	}
	if parent := byID["session-1"]; parent.Parent != "" || parent.Path == "" {
		t.Errorf("session file = %+v", parent)
	}
	for _, id := range []string{"session-1/agent-a", "session-1/agent-b"} {
		file, ok := byID[id]
		if !ok || file.Parent != "session-1" {
			t.Fatalf("%s = %+v, present %v", id, file, ok)
		}
	}
}
