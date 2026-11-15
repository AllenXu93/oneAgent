package engine

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestClaudeParser(t *testing.T) {
	var p claudeParser
	if err := p.Finish(nil).Err; err == nil {
		t.Fatal("no result must be a failure")
	}
	_, native := p.Feed([]byte(`{"type":"system","subtype":"init","session_id":"s1"}`))
	if native != "s1" {
		t.Fatalf("native = %q", native)
	}
	events, _ := p.Feed([]byte(`{"type":"assistant","uuid":"m1","message":{"content":[{"type":"text","text":"hi"},{"type":"tool_use","id":"c1","name":"Bash","input":{"command":"ls"}}]}}`))
	if len(events) != 2 || events[0].Text != "hi" || events[1].Tool != "Bash" {
		t.Fatalf("assistant events = %+v", events)
	}
	// The message's ID names the whole message, so it rides on its first event.
	if events[0].NativeMessageID != "m1" || events[1].NativeMessageID != "" {
		t.Fatalf("message IDs = %+v", events)
	}
	events, _ = p.Feed([]byte(`{"type":"user","uuid":"m2","message":{"content":[{"type":"tool_result","tool_use_id":"c1","content":[{"type":"text","text":"a.txt"}]}]}}`))
	if len(events) != 1 || events[0].Output != "a.txt" || events[0].NativeMessageID != "m2" {
		t.Fatalf("tool result events = %+v", events)
	}
	p.Feed([]byte(`not json`))
	p.Feed([]byte(`{"type":"result","subtype":"success","session_id":"s2","result":"hi"}`))
	if err := p.Finish(nil).Err; err != nil {
		t.Fatal(err)
	}
	events, _ = p.Feed([]byte(`{"type":"result","is_error":true,"result":"boom"}`))
	if err := p.Finish(nil).Err; err == nil || err.Error() != "boom" || len(events) != 1 {
		t.Fatalf("outcome = %v, events = %+v", err, events)
	}
}

func TestAgyParserJoinsDeltas(t *testing.T) {
	p := agyParser{started: map[int]bool{}}
	lines := []string{
		`{"event":"init","init":{"conversation_id":"c1"}}`,
		`{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"he"}}`,
		`{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"llo"}}`,
		`{"event":"step_update","step_update":{"step_index":2,"step_type":"tool","tool_name":"run","state":"RUNNING"}}`,
		`{"event":"step_update","step_update":{"step_index":2,"step_type":"tool","tool_name":"run","state":"DONE"}}`,
		`{"event":"result","result":{"conversation_id":"c1","response":"hello","status":"SUCCESS"}}`,
	}
	var all []Event
	native := ""
	for _, line := range lines {
		events, id := p.Feed([]byte(line))
		all = append(all, events...)
		if id != "" {
			native = id
		}
	}
	if native != "c1" {
		t.Fatalf("native = %q", native)
	}
	if len(all) != 3 || all[0].Text != "hello" || all[1].Type != "tool_use" || all[2].Type != "tool_result" {
		t.Fatalf("events = %+v", all)
	}
	if err := p.Finish(nil).Err; err != nil {
		t.Fatal(err)
	}
	p.Feed([]byte(`{"event":"result","result":{"status":"ERROR","error":"bad"}}`))
	if err := p.Finish(nil).Err; err == nil || err.Error() != "bad" {
		t.Fatalf("outcome = %v", err)
	}
}

func TestAgyArgsProtectLeadingDash(t *testing.T) {
	args := agyArgs(Request{Prompt: "--help", Resume: "c1"})
	if args[1] != " --help" {
		t.Fatalf("prompt arg = %q", args[1])
	}
}

func TestCodexTurnFiltersOtherTurns(t *testing.T) {
	var got []Event
	turn := &codexTurn{
		sink:     Sink{Event: func(e Event) { got = append(got, e) }},
		threadID: "t1",
		started:  make(chan struct{}),
		done:     make(chan struct{}),
	}
	note := func(method, params string) codexNotification {
		return codexNotification{method: method, params: json.RawMessage(params)}
	}
	// This arrives before turn/start returns and must not be lost.
	turn.notify(note("item/completed", `{"threadId":"t1","turnId":"u1","item":{"type":"agentMessage","text":"early"}}`))
	turn.setTurn("u1")
	turn.notify(note("item/completed", `{"threadId":"child","turnId":"u9","item":{"type":"agentMessage","text":"child"}}`))
	turn.notify(note("turn/completed", `{"threadId":"t1","turn":{"id":"u1","status":"failed","error":{"message":"nope"}}}`))
	if len(got) != 1 || got[0].Text != "early" {
		t.Fatalf("events = %+v", got)
	}
	select {
	case <-turn.done:
	default:
		t.Fatal("turn should be done")
	}
	if err := turn.outcome(nil); err == nil || err.Error() != "nope" {
		t.Fatalf("outcome = %v", err)
	}
}

func TestCodexAdoptFindsTurnFromReplay(t *testing.T) {
	var got []Event
	turn := &codexTurn{
		sink:     Sink{Event: func(e Event) { got = append(got, e) }},
		adopting: true,
		threadID: "t1",
		started:  make(chan struct{}),
		done:     make(chan struct{}),
	}
	note := func(method, params string) codexNotification {
		return codexNotification{method: method, params: json.RawMessage(params)}
	}
	turn.notify(note("turn/started", `{"threadId":"child","turn":{"id":"u9"}}`))
	turn.notify(note("turn/started", `{"threadId":"t1","turn":{"id":"u1"}}`))
	turn.notify(note("item/completed", `{"threadId":"t1","turnId":"u1","item":{"type":"agentMessage","text":"hi"}}`))
	turn.notify(note("turn/completed", `{"threadId":"t1","turn":{"id":"u1","status":"completed"}}`))
	if len(got) != 1 || got[0].Text != "hi" {
		t.Fatalf("events = %+v", got)
	}
	if err := turn.outcome(nil); err != nil {
		t.Fatal(err)
	}
}

func TestTailLinesWaitsForWholeLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out")
	if err := os.WriteFile(path, []byte("a\nb\npart"), 0600); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	close(exited)
	var lines []string
	if err := tailLines(path, exited, func(line []byte) { lines = append(lines, string(line)) }); err != nil {
		t.Fatal(err)
	}
	if len(lines) != 3 || lines[0] != "a\n" || lines[2] != "part" {
		t.Fatalf("lines = %q", lines)
	}
}

// A name given at creation reaches Claude Code, which shows it in its own picker.
// Continuing an existing session keeps the name that session already has.
func TestClaudeSessionName(t *testing.T) {
	name := func(args []string) bool {
		i := slices.Index(args, "--name")
		return i >= 0 && i+1 < len(args) && args[i+1] == "fix login"
	}
	if !name(claudeArgs(Request{Name: "fix login"})) {
		t.Fatalf("new session without its name: %q", claudeArgs(Request{Name: "fix login"}))
	}
	if name(claudeArgs(Request{Name: "fix login", Resume: "s"})) {
		t.Fatal("a resumed session was renamed")
	}
	// A fork is a new native session, so it may take the name.
	if !name(claudeArgs(Request{Name: "fix login", Resume: "s", Fork: true})) {
		t.Fatal("a fork without its name")
	}
	if name(claudeArgs(Request{})) {
		t.Fatal("an unnamed session got --name")
	}
}

// A fork point reaches Claude as its hidden --resume-session-at, next to --fork-session.
func TestClaudeForkAt(t *testing.T) {
	args := claudeArgs(Request{Resume: "s", Fork: true, ForkAt: "m1"})
	resume, fork, at := slices.Index(args, "--resume"), slices.Index(args, "--fork-session"), slices.Index(args, "--resume-session-at")
	if resume < 0 || fork < 0 || at < 0 || at+1 >= len(args) || args[at+1] != "m1" {
		t.Fatalf("args = %q", args)
	}
	if without := claudeArgs(Request{Resume: "s", Fork: true}); slices.Contains(without, "--resume-session-at") {
		t.Fatalf("a whole-session fork named a message: %q", without)
	}
	// A point without its fork is refused before a CLI starts.
	if err := Check(claudeDriver{}, Request{Resume: "s", ForkAt: "m1"}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("fork point without Fork: %v", err)
	}
}

func TestEffortReachesEachEngine(t *testing.T) {
	req := Request{Effort: "max"}
	for name, args := range map[string][]string{"claude": claudeArgs(req), "agy": agyArgs(req)} {
		if args[len(args)-2] != "--effort" || args[len(args)-1] != "max" {
			t.Fatalf("%s args = %q", name, args)
		}
	}
	codex, err := Lookup("codex")
	if err != nil {
		t.Fatal(err)
	}
	for effort, want := range map[string]string{"max": "xhigh", "low": "low", "": ""} {
		if got, err := MapEffort(codex, effort); err != nil || got != want {
			t.Fatalf("codex %q -> %q, %v; want %q", effort, got, err, want)
		}
	}
	if !ValidEffort("") || !ValidEffort("xhigh") || ValidEffort("extreme") {
		t.Fatal("ValidEffort")
	}
}
