package engine

import "testing"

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
