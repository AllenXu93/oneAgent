package engine

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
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

// A step that is still running, or that failed, is not a finished assistant reply.
func TestAgyTranscriptReadsStatus(t *testing.T) {
	for _, tc := range []struct {
		name  string
		line  string
		state string
		types string
	}{
		{"running", `{"source":"MODEL","type":"GENERIC","status":"RUNNING","content":"Tool is running"}`, StateOpen, "notice"},
		{"running with a call", `{"source":"MODEL","type":"PLANNER_RESPONSE","status":"RUNNING","thinking":"hm","content":"Tool is running","tool_calls":[{"name":"run","args":{}}]}`, StateOpen, "thinking notice tool_use"},
		{"error", `{"source":"MODEL","type":"GENERIC","status":"ERROR","content":"Encountered error in step execution"}`, StateFailed, "error"},
		{"error with a call", `{"source":"MODEL","type":"PLANNER_RESPONSE","status":"ERROR","thinking":"hm","content":"boom","tool_calls":[{"name":"run","args":{}}]}`, StateFailed, "thinking error tool_use"},
		{"invalid", `{"source":"MODEL","type":"GENERIC","status":"INVALID","content":"Error invalid tool call"}`, StateFailed, "error"},
		{"done", `{"source":"MODEL","type":"GENERIC","status":"DONE","content":"answer"}`, StateDone, "assistant"},
		{"done with a tool", `{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"answer","tool_calls":[{"name":"run","args":{}}]}`, StateOpen, "assistant tool_use"},
		{"thinking", `{"source":"MODEL","type":"GENERIC","status":"DONE","thinking":"hm","content":"answer"}`, StateDone, "thinking assistant"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			meta := &SessionMeta{State: StateDone}
			events, _ := (agySessions{}).ParseLine([]byte(tc.line), meta)
			if meta.State != tc.state {
				t.Fatalf("state = %q, want %q", meta.State, tc.state)
			}
			var types []string
			for _, event := range events {
				types = append(types, event.Type)
			}
			if got := strings.Join(types, " "); got != tc.types {
				t.Fatalf("types = %q, want %q", got, tc.types)
			}
		})
	}
}

// agy writes content as a string or as text blocks. A row whose content is not a
// string must still give its text and its tool calls.
func TestAgyTranscriptReadsBlockContent(t *testing.T) {
	line := `{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":[{"text":"look "},{"text":"here"}],"tool_calls":[{"name":"run","args":{"cmd":"ls"}}]}`
	meta := &SessionMeta{}
	events, _ := (agySessions{}).ParseLine([]byte(line), meta)
	if len(events) != 2 || events[0].Text != "look here" || events[1].Type != TypeToolUse || events[1].Tool != "run" {
		t.Fatalf("events = %+v", events)
	}
}

func TestAgyUserTextWrappers(t *testing.T) {
	for _, tc := range []struct{ name, content, want string }{
		{"plain request", "<USER_REQUEST>fix it</USER_REQUEST><ADDITIONAL_METADATA>cwd: /x</ADDITIONAL_METADATA>", "fix it"},
		{"closing tag in the prompt", "<USER_REQUEST>why does </USER_REQUEST> appear</USER_REQUEST>", "why does </USER_REQUEST> appear"},
		{"settings first", "<USER_SETTINGS_CHANGE>model: x</USER_SETTINGS_CHANGE><USER_REQUEST>please fix</USER_REQUEST>", "please fix"},
		{"metadata only", "<ADDITIONAL_METADATA>cwd: /x</ADDITIONAL_METADATA>", ""},
		{"both context blocks only", "<ADDITIONAL_METADATA>cwd: /x</ADDITIONAL_METADATA><USER_SETTINGS_CHANGE>model: x</USER_SETTINGS_CHANGE>", ""},
		{"settings only", "<USER_SETTINGS_CHANGE>model: x</USER_SETTINGS_CHANGE>", ""},
		{"unclosed request", "<USER_REQUEST>half written<ADDITIONAL_METADATA>cwd: /x</ADDITIONAL_METADATA>", "half written<ADDITIONAL_METADATA>cwd: /x</ADDITIONAL_METADATA>"},
		{"no wrapper", "just words", "just words"},
		{"unwrapped prompt mentioning the tag", "why does agy emit <USER_REQUEST> around prompts?", "why does agy emit <USER_REQUEST> around prompts?"},
		{"trailing metadata with a closing tag", "<USER_REQUEST>fix it</USER_REQUEST><ADDITIONAL_METADATA>old: </USER_REQUEST></ADDITIONAL_METADATA>", "fix it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := agyUserText(tc.content); got != tc.want {
				t.Fatalf("text = %q, want %q", got, tc.want)
			}
		})
	}
}

// A metadata-only user row produces no event and does not reopen a finished session.
func TestAgyMetadataRowLeavesState(t *testing.T) {
	meta := &SessionMeta{State: StateDone}
	events, _ := (agySessions{}).ParseLine([]byte(`{"source":"USER_EXPLICIT","type":"USER_INPUT","content":"<ADDITIONAL_METADATA>cwd: /x</ADDITIONAL_METADATA>"}`), meta)
	if len(events) != 0 || meta.State != StateDone {
		t.Fatalf("events = %+v, state = %q", events, meta.State)
	}
}

// The summaries database knows the workspace of conversations the index files forgot,
// and which conversation is running now.
func TestAgySummariesGiveWorkspaceAndState(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "brain", "running", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(root, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TABLE conversation_summaries (conversation_id text, title text, preview text, workspace_uris text, status text, not_fully_idle numeric)`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO conversation_summaries VALUES (?, ?, ?, ?, ?, ?)`,
		"running", "A Name", "", `["file:///tmp/work"]`, "CASCADE_RUN_STATUS_RUNNING", 1); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}

	files, err := (agySessions{}).Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Fatalf("files = %+v", files)
	}
	if files[0].Title != "A Name" || files[0].CWD != "/tmp/work" || files[0].State != StateRunning {
		t.Fatalf("file = %+v", files[0])
	}
}

// A row written before agy added one of the newer columns has a NULL there; that must
// not cost the title and workspace it does have.
func TestAgySummariesTolerateNullColumns(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "brain", "old", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(root, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TABLE conversation_summaries (conversation_id text, title text, preview text, workspace_uris text, status text, not_fully_idle numeric)`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO conversation_summaries VALUES (?, 'Old Name', '', NULL, NULL, NULL)`, "old"); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	files, err := (agySessions{}).Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Title != "Old Name" {
		t.Fatalf("files = %+v", files)
	}
}

// A notice after a failed row does not turn the failure into an open session.
func TestAgySystemRowKeepsFailure(t *testing.T) {
	meta := &SessionMeta{}
	(agySessions{}).ParseLine([]byte(`{"source":"MODEL","type":"GENERIC","status":"ERROR","content":"boom"}`), meta)
	(agySessions{}).ParseLine([]byte(`{"source":"SYSTEM","type":"SYSTEM_MESSAGE","content":"note"}`), meta)
	if meta.State != StateFailed {
		t.Fatalf("state = %q", meta.State)
	}
}

// A newer agy transcript records the model and the tokens of each model row; both
// belong to the session, so the list shows its model and cost can be counted.
func TestAgyTranscriptRecordsModelAndUsage(t *testing.T) {
	line := `{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-3.8-flash-medium","input_tokens":900,"output_tokens":20,"cache_read_tokens":100,"content":"done"}`
	meta := &SessionMeta{}
	events, _ := (agySessions{}).ParseLine([]byte(line), meta)
	if meta.Model != "gemini-3.8-flash-medium" {
		t.Fatalf("model = %q", meta.Model)
	}
	var usage *Event
	for i := range events {
		if events[i].Type == TypeUsage {
			usage = &events[i]
		}
	}
	if usage == nil || usage.Usage == nil {
		t.Fatalf("events = %+v", events)
	}
	if usage.Usage.Model != meta.Model || usage.Usage.Input != 900 || usage.Usage.Output != 20 || usage.Usage.CacheRead != 100 {
		t.Fatalf("usage = %+v", usage.Usage)
	}
	if usage.UsageID != "step-2" {
		t.Fatalf("usage id = %q", usage.UsageID)
	}
}
