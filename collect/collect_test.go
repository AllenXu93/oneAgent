package collect

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/engine"
)

const claudeSample = `{"type":"user","timestamp":"2024-01-01T10:00:00Z","message":{"content":"Fix the login bug"},"cwd":"/work/app"}
{"type":"assistant","timestamp":"2024-01-01T10:00:05Z","message":{"content":[{"type":"thinking","thinking":"hm"},{"type":"text","text":"Looking"},{"type":"tool_use","id":"t1","name":"Read","input":{"file_path":"a.ts"}}]}}
{"type":"user","timestamp":"2024-01-01T10:00:06Z","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"body"}]}]}}
{"type":"user","isMeta":true,"timestamp":"2024-01-01T10:00:07Z","message":{"content":"caveat"}}
{"type":"assistant","isSidechain":true,"timestamp":"2024-01-01T10:00:08Z","message":{"content":[{"type":"text","text":"sub agent"}]}}
{"type":"summary","summary":"ignored"}
`

const codexSample = `{"timestamp":"2024-01-01T10:00:00Z","type":"session_meta","payload":{"id":"x","cwd":"/work/codex"}}
{"timestamp":"2024-01-01T10:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>x</environment_context>"}]}}
{"timestamp":"2024-01-01T10:00:02Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Run tests"}]}}
{"timestamp":"2024-01-01T10:00:03Z","type":"event_msg","payload":{"type":"agent_message","message":"dup"}}
{"timestamp":"2024-01-01T10:00:04Z","type":"response_item","payload":{"type":"function_call","name":"shell","call_id":"c1","arguments":"{\"cmd\":\"ls\"}"}}
{"timestamp":"2024-01-01T10:00:05Z","type":"response_item","payload":{"type":"function_call_output","call_id":"c1","output":{"content":"a.txt"}}}
{"timestamp":"2024-01-01T10:00:06Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}}
`

const agySample = `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2024-01-01T10:00:00Z","content":"hello"}
{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2024-01-01T10:00:01Z","content":"hi","thinking":"t","tool_calls":[{"name":"view","args":{"p":"a"}}]}
{"step_index":2,"source":"SYSTEM","type":"VIEW_FILE","status":"DONE","created_at":"2024-01-01T10:00:02Z","content":"file body"}
`

func types(records []Record) string {
	parts := make([]string, len(records))
	for i, record := range records {
		parts[i] = record.Event.Type
	}
	return strings.Join(parts, " ")
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestReadClaude(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeFile(t, path, claudeSample)
	var meta Meta
	records, next, err := Read(Source{Engine: "claude", Path: path}, 0, 100, &meta)
	if err != nil {
		t.Fatal(err)
	}
	if got := types(records); got != "user thinking assistant tool_use tool_result" {
		t.Fatalf("types = %s", got)
	}
	if records[4].Event.Output != "body" || records[3].Event.Tool != "Read" {
		t.Fatalf("records = %+v", records)
	}
	if meta.CWD != "/work/app" || meta.Title != "Fix the login bug" || meta.Started.IsZero() {
		t.Fatalf("meta = %+v", meta)
	}
	if next != int64(len(claudeSample)) {
		t.Fatalf("next = %d", next)
	}
}

func TestReadCodex(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeFile(t, path, codexSample)
	var meta Meta
	records, _, err := Read(Source{Engine: "codex", Path: path}, 0, 100, &meta)
	if err != nil {
		t.Fatal(err)
	}
	if got := types(records); got != "user tool_use tool_result assistant" {
		t.Fatalf("types = %s", got)
	}
	if string(records[1].Event.Input) != `{"cmd":"ls"}` || records[2].Event.Output != "a.txt" {
		t.Fatalf("records = %+v", records)
	}
	if meta.CWD != "/work/codex" || meta.Title != "Run tests" || meta.State != engine.StateDone {
		t.Fatalf("meta = %+v", meta)
	}
}

func TestReadCodexTurnStateAcrossUpdates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	const rollout = `{"type":"event_msg","payload":{"type":"task_started","turn_id":"native-turn"}}
{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"I found the issue and will fix it."}]}}
{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"Fixed."}]}}
{"type":"event_msg","payload":{"type":"task_started"}}
{"type":"event_msg","payload":{"type":"task_complete"}}
`
	writeFile(t, path, rollout)
	source := Source{Engine: "codex", Path: path}
	var meta Meta
	var offset int64
	for _, step := range []struct {
		name, state, text string
	}{
		{name: "start", state: engine.StateOpen},
		{name: "commentary", state: engine.StateOpen, text: "I found the issue and will fix it."},
		{name: "final", state: engine.StateOpen, text: "Fixed."},
		{name: "next turn", state: engine.StateOpen},
		{name: "completion marker", state: engine.StateDone},
	} {
		records, next, err := Read(source, offset, 1, &meta)
		if err != nil || next <= offset {
			t.Fatalf("%s: read offset=%d next=%d err=%v", step.name, offset, next, err)
		}
		if meta.State != step.state || meta.StateFromFile != step.state {
			t.Errorf("%s: state=%q file state=%q, want %q", step.name, meta.State, meta.StateFromFile, step.state)
		}
		if step.text != "" && (len(records) != 1 || records[0].Event.Type != engine.TypeAssistant || records[0].Event.Text != step.text) {
			t.Errorf("%s: assistant message missing: %+v", step.name, records)
		}
		offset = next
	}
}

func TestReadCodexChildIdentityAcrossIncrementalInheritedHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "child.jsonl")
	user := "# Files mentioned by the user:\n\n## screenshot.png: /tmp/screenshot.png\n" + strings.Repeat("attachment context\n", 30) + "\n## My request:\n修复分支隔离\n"
	message, err := json.Marshal(map[string]any{"type": "response_item", "payload": map[string]any{"type": "message", "role": "user", "content": user}})
	if err != nil {
		t.Fatal(err)
	}
	header := `{"type":"session_meta","payload":{"id":"child","cwd":"/worktree","parent_thread_id":"parent","agent_path":"/root/backend"}}` + "\n"
	foreign := `{"type":"session_meta","payload":{"id":"parent","cwd":"/project"}}` + "\n"
	body := header + foreign + string(message) + "\n"
	writeFile(t, path, body)
	source := Source{Engine: "codex", NativeID: "child", Path: path}
	var meta Meta
	var records []Record
	var offset int64
	for offset < int64(len(body)) {
		batch, next, err := Read(source, offset, 1, &meta)
		if err != nil || next <= offset {
			t.Fatalf("read offset=%d next=%d err=%v", offset, next, err)
		}
		records, offset = append(records, batch...), next
	}
	if meta.NativeID != "child" || meta.ParentThreadID != "parent" || meta.AgentPath != "/root/backend" || meta.InitialCWD != "/worktree" || meta.CWD != "/worktree" || meta.Title != "修复分支隔离" {
		t.Fatalf("child identity/title = %+v", meta)
	}
	if len(records) != 1 || records[0].Event.Text != user {
		t.Fatalf("attachment context changed: %+v", records)
	}
	// A read starting inside inherited history still trusts the filename's identity.
	meta = Meta{CWD: "/saved"}
	if _, _, err := Read(source, int64(len(header)), 1, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.NativeID != "child" || meta.CWD != "/saved" {
		t.Fatalf("foreign header replaced source identity: %+v", meta)
	}
}

func TestReadAgy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeFile(t, path, agySample)
	meta := Meta{}
	records, _, err := Read(Source{Engine: "agy", Path: path, CWD: "/work/agy"}, 0, 100, &meta)
	if err != nil {
		t.Fatal(err)
	}
	if got := types(records); got != "user thinking assistant tool_use notice" {
		t.Fatalf("types = %s", got)
	}
	if meta.CWD != "/work/agy" {
		t.Fatalf("meta = %+v", meta)
	}
}

// The name the CLI keeps for a session outranks a title read from its file, and a read
// without one leaves the name it already gave.
func TestReadPrefersTheSourceTitle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeFile(t, path, agySample)
	var meta Meta
	if _, _, err := Read(Source{Engine: "agy", Path: path, Title: "Casual Greeting"}, 0, 100, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.Title != "Casual Greeting" {
		t.Fatalf("title = %q", meta.Title)
	}
	if _, _, err := Read(Source{Engine: "agy", Path: path}, 0, 100, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.Title != "Casual Greeting" {
		t.Fatalf("title after a read without one = %q", meta.Title)
	}
}

func TestReadIsIncrementalAndLeavesPartialLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	first := `{"type":"user","message":{"content":"one"}}` + "\n"
	writeFile(t, path, first+`{"type":"user","mess`)
	var meta Meta
	source := Source{Engine: "claude", Path: path}
	records, next, err := Read(source, 0, 100, &meta)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || next != int64(len(first)) {
		t.Fatalf("records = %+v, next = %d", records, next)
	}
	writeFile(t, path, first+`{"type":"user","message":{"content":"two"}}`+"\n")
	records, _, err = Read(source, next, 100, &meta)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].Event.Text != "two" || records[0].Offset != next {
		t.Fatalf("records = %+v", records)
	}
}

func TestReadLimitStopsAtALine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeFile(t, path, claudeSample)
	var meta Meta
	records, next, err := Read(Source{Engine: "claude", Path: path}, 0, 1, &meta)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || next != int64(strings.Index(claudeSample, "\n")+1) {
		t.Fatalf("records = %+v, next = %d", records, next)
	}
}

func TestReadMatchingSkipsLinesAndKeepsOffsets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	first := `{"type":"user","message":{"content":"one"}}` + "\n"
	image := `{"type":"user","message":{"content":[{"type":"text","text":"look"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"aW1hZ2U="}}]}}` + "\n"
	last := `{"type":"user","message":{"content":"three"}}` + "\n"
	writeFile(t, path, first+image+last)
	var meta Meta
	records, next, err := ReadMatching(Source{Engine: "claude", Path: path}, 0, 100, &meta, func(line []byte) bool {
		return strings.Contains(string(line), "image")
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || !strings.Contains(records[0].Event.Text, "![图片]") {
		t.Fatalf("records = %+v", records)
	}
	if records[0].Offset != int64(len(first)) {
		t.Fatalf("offset = %d, want %d", records[0].Offset, len(first))
	}
	if next != int64(len(first)+len(image)+len(last)) {
		t.Fatalf("next = %d", next)
	}
}

func TestReadCompressedKeepsOffsets(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.jsonl.zst")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	encoder, err := zstd.NewWriter(f)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = encoder.Write([]byte(codexSample)); err != nil {
		t.Fatal(err)
	}
	if err = encoder.Close(); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	offset := int64(strings.Index(codexSample, "\n") + 1)
	var meta Meta
	records, next, err := Read(Source{Engine: "codex", Path: path}, offset, 100, &meta)
	if err != nil {
		t.Fatal(err)
	}
	if got := types(records); got != "user tool_use tool_result assistant" || next != int64(len(codexSample)) {
		t.Fatalf("types = %s, next = %d", got, next)
	}
}

func TestDiscover(t *testing.T) {
	root := t.TempDir()
	var cfg config.Config
	claudeDir, codexDir, agyDir := filepath.Join(root, "claude"), filepath.Join(root, "codex"), filepath.Join(root, "agy")
	// Every engine that has session files needs a directory here, or Discover
	// would scan the real session directories on the machine running the tests.
	cfg.Collect.Dirs = map[string]string{
		"claude": claudeDir, "codex": codexDir, "agy": agyDir,
		"pi": filepath.Join(root, "pi"), "grok": filepath.Join(root, "grok"),
	}
	uuid := "019a0000-0000-7000-8000-000000000001"
	writeFile(t, filepath.Join(claudeDir, "projects", "p", "c1.jsonl"), claudeSample)
	writeFile(t, filepath.Join(claudeDir, "projects", "p", "c1", "subagents", "agent.jsonl"), claudeSample)
	day := filepath.Join(codexDir, "sessions", "2024", "01", "01")
	writeFile(t, filepath.Join(day, "rollout-2024-01-01T10-00-00-"+uuid+".jsonl"), codexSample)
	writeFile(t, filepath.Join(day, "rollout-2024-01-01T10-00-00-"+uuid+".jsonl.zst"), "x")
	writeFile(t, filepath.Join(agyDir, "brain", "a1", ".system_generated", "logs", "transcript.jsonl"), agySample)
	writeFile(t, filepath.Join(agyDir, "history.jsonl"), `{"conversationId":"a1","workspace":"/old"}`+"\n")
	writeFile(t, filepath.Join(agyDir, "cache", "last_conversations.json"), `{"/new":"a1"}`)
	sources, err := Discover(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// The session, its subagent's transcript, the codex rollout and the agy one.
	if len(sources) != 4 {
		t.Fatalf("sources = %+v", sources)
	}
	byID := map[string]Source{}
	for _, source := range sources {
		byID[source.NativeID] = source
	}
	byEngine := map[string]Source{}
	for _, source := range sources {
		byEngine[source.Engine] = source
	}
	if byID["c1"].NativeID != "c1" || byID["c1/agent"].Parent != "c1" {
		t.Fatalf("claude sources = %+v", sources)
	}
	if byEngine["codex"].NativeID != uuid || strings.HasSuffix(byEngine["codex"].Path, ".zst") {
		t.Fatalf("sources = %+v", sources)
	}
	if byEngine["agy"].NativeID != "a1" || byEngine["agy"].CWD != "/new" {
		t.Fatalf("agy = %+v", byEngine["agy"])
	}
	if err = os.Remove(byEngine["codex"].Path); err != nil {
		t.Fatal(err)
	}
	sources, err = Discover(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range sources {
		if source.Engine == "codex" && !source.Compressed {
			t.Fatalf("codex = %+v", source)
		}
	}
}

// A change of model or effort is a status event, so the switch history is in the
// transcript. An unchanged value says nothing more.
func TestModelAndEffortChangesAreStatusEvents(t *testing.T) {
	samples := map[string]string{
		"claude": `{"type":"user","timestamp":"2024-01-01T10:00:00Z","cwd":"/w","message":{"content":"hi"}}
{"type":"assistant","timestamp":"2024-01-01T10:00:01Z","message":{"model":"claude-a","content":[{"type":"text","text":"1"}]}}
{"type":"assistant","timestamp":"2024-01-01T10:00:02Z","message":{"model":"claude-a","content":[{"type":"text","text":"2"}]}}
{"type":"assistant","timestamp":"2024-01-01T10:00:03Z","message":{"model":"<synthetic>","content":[{"type":"text","text":"3"}]}}
{"type":"assistant","timestamp":"2024-01-01T10:00:04Z","message":{"model":"claude-b","content":[{"type":"text","text":"4"}]}}
`,
		"codex": `{"timestamp":"2024-01-01T10:00:00Z","type":"session_meta","payload":{"cwd":"/w"}}
{"timestamp":"2024-01-01T10:00:01Z","type":"turn_context","payload":{"model":"claude-a","effort":"low"}}
{"timestamp":"2024-01-01T10:00:02Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"text":"1"}]}}
{"timestamp":"2024-01-01T10:00:03Z","type":"turn_context","payload":{"model":"claude-a","effort":"low"}}
{"timestamp":"2024-01-01T10:00:04Z","type":"turn_context","payload":{"model":"claude-b","effort":"high"}}
`,
		"pi": `{"type":"session","timestamp":"2024-01-01T10:00:00Z","cwd":"/w"}
{"type":"model_change","timestamp":"2024-01-01T10:00:01Z","provider":"p","modelId":"claude-a"}
{"type":"thinking_level_change","timestamp":"2024-01-01T10:00:02Z","thinkingLevel":"low"}
{"type":"message","timestamp":"2024-01-01T10:00:03Z","message":{"role":"assistant","provider":"p","model":"claude-a","thinkingLevel":"low","content":[{"type":"text","text":"1"}]}}
{"type":"model_change","timestamp":"2024-01-01T10:00:04Z","provider":"p","modelId":"claude-b"}
{"type":"thinking_level_change","timestamp":"2024-01-01T10:00:05Z","thinkingLevel":"high"}
`,
	}
	want := map[string][]string{
		"claude": {"model: claude-a", "model: claude-b"},
		"codex":  {"model: claude-a", "effort: low", "model: claude-b", "effort: high"},
		"pi":     {"model: p/claude-a", "effort: low", "model: p/claude-b", "effort: high"},
	}
	for name, sample := range samples {
		path := filepath.Join(t.TempDir(), "s.jsonl")
		writeFile(t, path, sample)
		var meta Meta
		records, _, err := Read(Source{Engine: name, Path: path}, 0, 100, &meta)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range records {
			if r.Event.Type == engine.TypeNotice {
				got = append(got, r.Event.Text)
			}
		}
		if strings.Join(got, "|") != strings.Join(want[name], "|") {
			t.Errorf("%s status events = %q, want %q", name, got, want[name])
		}
	}
}

// What is stored is cut by engine.Trim, and the size before the cut is kept.
func TestReadTrimsWhatItStores(t *testing.T) {
	big := strings.Repeat("a line of output\\n", 1000)
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeFile(t, path, `{"type":"user","timestamp":"2024-01-01T10:00:00Z","cwd":"/w","message":{"content":"run it"}}
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t","name":"Bash","input":{"command":"make\nall"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t","is_error":true,"content":"`+big+`"}]}}
`)
	var meta Meta
	records, _, err := Read(Source{Engine: "claude", Path: path}, 0, 100, &meta)
	if err != nil || len(records) != 3 {
		t.Fatalf("records = %d, %v", len(records), err)
	}
	call, result := records[1].Event, records[2].Event
	if call.Summary != "make" {
		t.Fatalf("summary = %q", call.Summary)
	}
	// A failure keeps 2 KiB and 6 KiB, and says how much it left out.
	if !result.IsError || result.OutputBytes != len(strings.ReplaceAll(big, `\n`, "\n")) || len(result.Output) > 8300 || !strings.Contains(result.Output, " bytes omitted ...]") {
		t.Fatalf("result: error %v, %d of %d bytes", result.IsError, len(result.Output), result.OutputBytes)
	}
	if records[0].Event.Text != "run it" || meta.Title != "run it" {
		t.Fatalf("the user's words changed: %+v %q", records[0].Event, meta.Title)
	}
}

// ONEAGENT_REAL_SESSION is a real session file of a CLI, named by ONEAGENT_REAL_ENGINE.
// It checks that trimming keeps the conversation and shrinks what is stored.
func TestRealSessionShrinks(t *testing.T) {
	path, engineID := os.Getenv("ONEAGENT_REAL_SESSION"), os.Getenv("ONEAGENT_REAL_ENGINE")
	if path == "" || engineID == "" {
		t.Skip("ONEAGENT_REAL_SESSION and ONEAGENT_REAL_ENGINE not set")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	driver, err := engine.Lookup(engineID)
	if err != nil {
		t.Fatal(err)
	}
	// The same file, read twice: as the driver parses it, and as it would be stored.
	var raw, stored, chat, words, convoBefore, convoAfter int
	var meta, plain Meta
	files := driver.Sessions()
	input, err := files.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(input)
	input.Close()
	for _, line := range strings.SplitAfter(string(data), "\n") {
		events, _ := files.ParseLine([]byte(line), &plain)
		for _, e := range events {
			encoded, _ := json.Marshal(e)
			raw += len(encoded)
			if e.Type == engine.TypeUser || e.Type == engine.TypeAssistant {
				convoBefore++
				words += len(e.Text)
			}
		}
	}
	source := Source{Engine: engineID, Path: path}
	var offset int64
	for {
		records, next, err := Read(source, offset, 5000, &meta)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range records {
			encoded, _ := json.Marshal(r.Event)
			stored += len(encoded)
			if r.Event.Type == engine.TypeUser || r.Event.Type == engine.TypeAssistant {
				convoAfter++
				chat += len(r.Event.Text)
			}
		}
		if next == offset {
			break
		}
		offset = next
	}
	t.Logf("file %d MB; events as parsed %d KB, as stored %d KB (%.0f%%); conversation %d messages, %d KB of words, %d KB stored",
		info.Size()>>20, raw>>10, stored>>10, 100*float64(stored)/float64(max(raw, 1)), convoBefore, words>>10, chat>>10)
	if convoBefore != convoAfter {
		t.Fatalf("conversation messages: %d parsed, %d stored", convoBefore, convoAfter)
	}
}

// A CLI's own record of a running turn outranks the transcript, where each finished
// step looks like the end of the turn. Once the source stops saying it is running, the
// state goes back to what the file's last line said.
func TestReadSourceStateWins(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeFile(t, path, `{"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>hi</USER_REQUEST>"}
{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"done"}
`)
	meta := Meta{}
	_, next, err := Read(Source{Engine: "agy", Path: path, State: engine.StateRunning}, 0, 100, &meta)
	if err != nil {
		t.Fatal(err)
	}
	if meta.State != engine.StateRunning || meta.StateFromFile != engine.StateDone {
		t.Fatalf("state = %q, file state = %q", meta.State, meta.StateFromFile)
	}
	// The next pass sees an idle source and no new lines.
	if _, _, err = Read(Source{Engine: "agy", Path: path}, next, 100, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.State != engine.StateDone {
		t.Fatalf("state after the turn = %q", meta.State)
	}
}

func TestReadNativeProjectKeepsExecutionCWD(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	writeFile(t, path, `{"type":"session_meta","payload":{"cwd":"/initial/project"}}`+"\n"+
		`{"type":"turn_context","payload":{"cwd":"/worktree/execution"}}`+"\n")
	source := Source{Engine: "codex", NativeID: "thread", Path: path, Projects: &engine.SessionProjects{
		CanInfer:   true,
		Candidates: []engine.SessionProject{{ID: "project", Name: "Project", Path: "/initial", Roots: []string{"/initial"}}},
	}}
	var meta Meta
	if _, _, err := Read(source, 0, 100, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.InitialCWD != "/initial/project" || meta.CWD != "/worktree/execution" || meta.ProjectID != "project" || meta.ProjectName != "Project" || meta.ProjectPath != "/initial" {
		t.Fatalf("metadata = %+v", meta)
	}
}
