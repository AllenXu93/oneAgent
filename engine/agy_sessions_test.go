package engine

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
		// A GENERIC row is a call's return value, so neither its success nor its
		// failure ends the turn.
		{"error", `{"source":"MODEL","type":"GENERIC","status":"ERROR","content":"Encountered error in step execution"}`, StateOpen, "tool_result"},
		{"error with a call", `{"source":"MODEL","type":"PLANNER_RESPONSE","status":"ERROR","thinking":"hm","content":"boom","tool_calls":[{"name":"run","args":{}}]}`, StateFailed, "thinking error tool_use"},
		{"invalid", `{"source":"MODEL","type":"GENERIC","status":"INVALID","content":"Error invalid tool call"}`, StateOpen, "tool_result"},
		{"done", `{"source":"MODEL","type":"GENERIC","status":"DONE","content":"answer"}`, StateOpen, "tool_result"},
		{"done with a tool", `{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"answer","tool_calls":[{"name":"run","args":{}}]}`, StateOpen, "assistant tool_use"},
		{"thinking", `{"source":"MODEL","type":"GENERIC","status":"DONE","thinking":"hm","content":"answer"}`, StateOpen, "thinking tool_result"},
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

// A GENERIC row frames the tool's output with agy's own timestamps, and a
// backgrounded call adds instructions meant for the model. What a tool block
// shows is only what the tool returned.
func TestAgyToolResultKeepsOnlyTheOutput(t *testing.T) {
	header := `Created At: 2026-09-18T20:16:17+08:00\nCompleted At: 2026-09-18T20:16:18+08:00\n`
	cases := []struct {
		name, row, output, types string
		isError                  bool
	}{
		{
			"command output",
			`{"source":"MODEL","type":"GENERIC","status":"DONE","content":"` + header + `\nThe command exited with code 70.\nOutput:\nfailed\n"}`,
			"The command exited with code 70.\nOutput:\nfailed", "tool_result", true,
		},
		{
			"successful call",
			`{"source":"MODEL","type":"GENERIC","status":"DONE","content":"` + header + `\nThe command exited with code 0.\nOutput:\nok\n"}`,
			"The command exited with code 0.\nOutput:\nok", "tool_result", false,
		},
		{
			"failed call",
			`{"source":"MODEL","type":"GENERIC","status":"ERROR","content":"` + header + `Error invalid tool call: bad args"}`,
			"Error invalid tool call: bad args", "tool_result", true,
		},
		{
			"background task",
			`{"source":"MODEL","type":"GENERIC","status":"RUNNING","content":"Created At: 2026-09-18T20:16:17+08:00\nTool is running as a background task with task id: t1\nTask logs are available at: file:///tmp/t1.log\nYOU MUST TAKE ONE OF THE FOLLOWING TWO ACTIONS: A) work on"}`,
			"Tool is running as a background task with task id: t1\nTask logs are available at: file:///tmp/t1.log", "notice", false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			events, _ := (agySessions{}).ParseLine([]byte(tc.row), &SessionMeta{})
			if len(events) != 1 || events[0].Type != tc.types {
				t.Fatalf("events = %+v, want one %s", events, tc.types)
			}
			text := events[0].Text
			if tc.types == TypeToolResult {
				text = events[0].Output
			}
			if text != tc.output {
				t.Fatalf("text = %q, want %q", text, tc.output)
			}
			if events[0].IsError != tc.isError {
				t.Fatalf("is_error = %t, want %t", events[0].IsError, tc.isError)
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

// A failed tool call is the tool's failure, not the turn's: agy goes on after
// one, and a system message that follows does not make the session failed.
func TestAgySystemRowAfterToolFailureStaysOpen(t *testing.T) {
	meta := &SessionMeta{}
	(agySessions{}).ParseLine([]byte(`{"source":"MODEL","type":"GENERIC","status":"ERROR","content":"boom"}`), meta)
	(agySessions{}).ParseLine([]byte(`{"source":"SYSTEM","type":"SYSTEM_MESSAGE","content":"note"}`), meta)
	if meta.State != StateOpen {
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

// agy keeps token counts in protobuf blobs in the conversation database, not in
// the transcript. Each model step becomes one usage line for the collector.
func TestAgyUsageComesFromTheConversationDatabase(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "brain"), 0700); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(root, "brain", "conv1", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "history.jsonl"),
		[]byte(`{"conversationId":"conv1","workspace":"/work"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(root, "conversations", "conv1.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE steps (idx integer, step_type integer, metadata blob)`,
		`CREATE TABLE gen_metadata (idx integer, data blob)`,
	} {
		if _, err = db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	step := agyPBMessage(1, append(agyPBUint(1, 1700000000), agyPBUint(2, 500)...))
	usage := append(agyPBUint(2, 100), agyPBUint(3, 20)...)
	usage = append(usage, agyPBUint(5, 5)...)
	usage = append(usage, agyPBBytes(11, []byte("call-1"))...)
	step = append(step, agyPBMessage(9, usage)...)
	if _, err = db.Exec(`INSERT INTO steps VALUES (1, 15, ?)`, step); err != nil {
		t.Fatal(err)
	}
	// A tool step and a model step with no usage are not calls.
	if _, err = db.Exec(`INSERT INTO steps VALUES (2, 132, ?)`, []byte{}); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO steps VALUES (3, 15, ?)`, []byte{}); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO gen_metadata VALUES (0, ?)`, agyPBMessage(1, agyPBBytes(19, []byte("gemini-3.8-flash")))); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}

	files, err := (agySessions{}).Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	var usageFile *SessionFile
	for i := range files {
		if files[i].NativeID == "conv1/usage" {
			usageFile = &files[i]
		}
	}
	if usageFile == nil || usageFile.Parent != "conv1" || usageFile.CWD != "/work" || !usageFile.Compressed {
		t.Fatalf("files = %+v", files)
	}

	data, err := agyUsageLines(usageFile.Path)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.TrimSpace(string(data))
	if text == "" || strings.Count(text, "\n") != 0 {
		t.Fatalf("usage lines = %q", text)
	}
	var line agyUsageLine
	if err = json.Unmarshal([]byte(text), &line); err != nil {
		t.Fatal(err)
	}
	if line.Source != "USAGE" || line.UsageID != "call-1" || line.Usage == nil {
		t.Fatalf("line = %+v", line)
	}
	want := TokenUsage{Model: "gemini-3.8-flash", Input: 100, Output: 20, CacheRead: 5}
	if *line.Usage != want || line.CreatedAt != "2023-11-14T22:13:20.0000005Z" {
		t.Fatalf("line = %+v, at = %s", line.Usage, line.CreatedAt)
	}

	var meta SessionMeta
	events, at := (agySessions{}).ParseLine([]byte(text), &meta)
	if len(events) != 1 || events[0].Type != TypeUsage || events[0].Usage == nil || *events[0].Usage != want || events[0].UsageID != "call-1" {
		t.Fatalf("events = %+v", events)
	}
	if !at.Equal(time.Unix(1700000000, 500).UTC()) || meta.Model != "gemini-3.8-flash" {
		t.Fatalf("at = %v, meta = %+v", at, meta)
	}
}

func agyPBMessage(field int, data []byte) []byte {
	out := append(agyPBVarint(uint64(field<<3|2)), agyPBVarint(uint64(len(data)))...)
	return append(out, data...)
}

func agyPBBytes(field int, data []byte) []byte { return agyPBMessage(field, data) }

func agyPBUint(field int, value uint64) []byte {
	return append(agyPBVarint(uint64(field<<3)), agyPBVarint(value)...)
}

func agyPBVarint(value uint64) []byte {
	var out []byte
	for value >= 0x80 {
		out = append(out, byte(value)|0x80)
		value >>= 7
	}
	return append(out, byte(value))
}

func TestAgyNativeMediaAndHistoryEcho(t *testing.T) {
	const attachments = `[{"mime_type":"image/png","uri":"/src/upload 1.png"},{"mime_type":"image/jpeg","uri":"file:///src/logs/media/second.jpg"}]`
	for _, tc := range []struct {
		name, source, typ, body string
		want, absent            []string
	}{
		{"user", "USER_EXPLICIT", "USER_INPUT", "<USER_REQUEST>look</USER_REQUEST><ADDITIONAL_METADATA>private</ADDITIONAL_METADATA>", []string{"look", "![图片](</src/upload 1.png>)", "![图片](<file:///src/logs/media/second.jpg>)"}, []string{"private"}},
		{"tool", "MODEL", "GENERIC", "Created At: 2026-09-18T20:16:17+08:00\nresult", []string{"result", "/src/upload 1.png", "second.jpg"}, []string{"Created At"}},
		{"new task in branch", "USER_EXPLICIT", "USER_INPUT", "<USER_REQUEST><oneagent-task-context>runtime details</oneagent-task-context>\n<oneagent-task-context>\noneagent-history-images: 1\nprior history</oneagent-task-context>\nquestion</USER_REQUEST>", []string{"question", "second.jpg"}, []string{"upload 1", "runtime details", "prior history"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row, err := json.Marshal(map[string]any{"source": tc.source, "type": tc.typ, "content": tc.body, "media": json.RawMessage(attachments)})
			if err != nil {
				t.Fatal(err)
			}
			events, _ := (agySessions{}).ParseLine(row, &SessionMeta{})
			if len(events) != 1 {
				t.Fatalf("events = %+v", events)
			}
			text := events[0].MediaText()
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Errorf("missing %q in %q", want, text)
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(text, absent) {
					t.Errorf("unexpected %q in %q", absent, text)
				}
			}
		})
	}
	row := `{"source":"SYSTEM","type":"ERROR_MESSAGE","error":"execution interrupted"}`
	events, _ := (agySessions{}).ParseLine([]byte(row), &SessionMeta{})
	if len(events) != 1 || events[0].Text != "execution interrupted" || events[0].Type != TypeNotice {
		t.Fatalf("error row = %+v", events)
	}
	text := agyUserText("<USER_REQUEST>file</USER_REQUEST>", agyMedia{MIME: "application/pdf", URI: "file:///work/brief.pdf"})
	if !strings.Contains(text, "file:///work/brief.pdf") || strings.Contains(text, "![") {
		t.Fatalf("non-image reference = %q", text)
	}
}
