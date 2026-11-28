package engine

import (
	"strings"
	"testing"
)

func eventsOf(t *testing.T, id string, lines ...string) []Event {
	t.Helper()
	d, err := Lookup(id)
	if err != nil {
		t.Fatal(err)
	}
	var meta SessionMeta
	var all []Event
	for _, line := range lines {
		events, _ := d.Sessions().ParseLine([]byte(line), &meta)
		all = append(all, events...)
	}
	return all
}

func describe(events []Event) string {
	parts := make([]string, len(events))
	for i, e := range events {
		parts[i] = e.Type + ":" + e.Text
	}
	return strings.Join(parts, "|")
}

// What Claude Code writes into the user role itself is not what the user wrote.
func TestClaudeUserTextRules(t *testing.T) {
	cases := []struct{ name, text, want string }{
		{"plain", "fix the bug", "user:fix the bug"},
		{"reminder only", "<system-reminder>\nAs you answer...\n</system-reminder>", ""},
		{"two reminders only", "<system-reminder>a</system-reminder>\n<system-reminder>b</system-reminder>", ""},
		{"reminder then prompt", "<system-reminder>a</system-reminder>\nrun the tests", "user:run the tests"},
		{"unclosed reminder", "<system-reminder>never closed", "user:<system-reminder>never closed"},
		{"slash command", "<command-name>/review</command-name>\n<command-message>review</command-message>\n<command-args>main..feature</command-args>", "user:/review main..feature"},
		{"slash command without args", "<command-message>init</command-message>\n<command-name>/init</command-name>", "user:/init"},
		{"command message only", "<command-message>deploy</command-message>", "user:/deploy"},
		{"command with prose", "<command-name>/x</command-name> and then some words", "user:<command-name>/x</command-name> and then some words"},
		{"local command output", "<local-command-stdout>Compacted </local-command-stdout>", ""},
		{"local command caveat", "<local-command-caveat>Caveat: the messages below...</local-command-caveat>", ""},
		{"ide file", "<ide_opened_file>The user opened a.go</ide_opened_file>", ""},
		{"ide selection", "<ide_selection>x</ide_selection>", ""},
		{"ide tag with a question after", "<ide_opened_file>a.go</ide_opened_file> what is this?", "user:<ide_opened_file>a.go</ide_opened_file> what is this?"},
		{"continuation", "This session is being continued from a previous conversation...\nSummary:...", "notice:session continued from a summary"},
		{"interruption", "[Request interrupted by user for tool use]", "notice:[Request interrupted by user for tool use]"},
		{"task notification", "<task-notification>\n<task-id>b1</task-id>\n<summary>Background command \"sleep 5\" completed (exit code 0)</summary>\n</task-notification>", "notice:task notification: Background command \"sleep 5\" completed (exit code 0)"},
	}
	for _, c := range cases {
		content, _ := jsonString(c.text)
		got := describe(eventsOf(t, "claude", `{"type":"user","message":{"content":`+content+`}}`))
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		// The same text as a block of a list.
		got = describe(eventsOf(t, "claude", `{"type":"user","message":{"content":[{"type":"text","text":`+content+`}]}}`))
		if got != c.want {
			t.Errorf("%s as a block: %q, want %q", c.name, got, c.want)
		}
	}
	// Claude's own words are never filtered.
	if got := describe(eventsOf(t, "claude", `{"type":"assistant","message":{"content":[{"type":"text","text":"<system-reminder> is a tag"}]}}`)); got != "assistant:<system-reminder> is a tag" {
		t.Errorf("assistant text = %q", got)
	}
	// Rows that are not conversation make no events at all.
	for _, row := range []string{
		`{"type":"api-request","x":1}`, `{"type":"api-request-blob","x":1}`, `{"type":"attachment","x":1}`,
		`{"type":"file-history-snapshot"}`, `{"type":"queue-operation"}`, `{"type":"last-prompt"}`,
		`{"type":"permission-mode"}`, `{"type":"user","isMeta":true,"message":{"content":"caveat"}}`,
	} {
		if got := eventsOf(t, "claude", row); len(got) != 0 {
			t.Errorf("%s made %v", row, got)
		}
	}
}

func jsonString(s string) (string, error) {
	data, err := marshalNoEscape(s)
	return string(data), err
}

func TestCodexUserTextRules(t *testing.T) {
	cases := []struct{ name, text, want string }{
		{"plain", "run the tests", "user:run the tests"},
		{"leading space kept", "  indented", "user:  indented"},
		{"environment", "<environment_context>\n<cwd>/x</cwd>\n</environment_context>", ""},
		{"agents file", "# AGENTS.md instructions for /repo\n\n<INSTRUCTIONS>\nbe nice\n</INSTRUCTIONS>", ""},
		{"instructions", "<INSTRUCTIONS>x</INSTRUCTIONS>", ""},
		{"envelope then prompt", "<environment_context>x</environment_context>\nfix the bug", "user:fix the bug"},
		{"two envelopes then prompt", "# AGENTS.md\n<INSTRUCTIONS>x</INSTRUCTIONS>\n<environment_context>y</environment_context>\nhello", "user:hello"},
		{"skill", "<skill>\n<name>x</name>\n</skill>", ""},
		{"goal", "<goal_context>keep going</goal_context>", ""},
		{"user instructions", "<user_instructions>x</user_instructions>", ""},
		{"recommended plugins", "<recommended_plugins>\n- Dropbox (dropbox@openai-curated-remote)\n</recommended_plugins>", ""},
		{"plugins then agents file", "<recommended_plugins>\n- Dropbox (dropbox@openai-curated-remote)\n</recommended_plugins>\n# AGENTS.md instructions\n<INSTRUCTIONS>be nice</INSTRUCTIONS>", ""},
		{"plugins then prompt", "<recommended_plugins>\n- Dropbox (dropbox@openai-curated-remote)\n</recommended_plugins>\nhello", "user:hello"},
		{"rollout plugin catalog", "<recommended_plugins>\nHere is a list of plugins that are available but not installed.\n\n- Dropbox (dropbox@openai-curated-remote)\n</recommended_plugins>", ""},
		{"CRLF plugin catalog then prompt", "<recommended_plugins>\r\nHere is a list of plugins that are available but not installed.\r\n\r\n- Dropbox (dropbox@openai-curated-remote)\r\n</recommended_plugins>\r\nhello\r\nworld", "user:hello\r\nworld"},
		{"literal text with a plugin reference", "<recommended_plugins>\nThese are my notes\n- Dropbox (dropbox@openai-curated-remote)\n</recommended_plugins>", "user:<recommended_plugins>\nThese are my notes\n- Dropbox (dropbox@openai-curated-remote)\n</recommended_plugins>"},
		{"literal open tag", "<recommended_plugins> what is this tag for?", "user:<recommended_plugins> what is this tag for?"},
		{"literal closed tag", "<recommended_plugins>keep me</recommended_plugins> and this", "user:<recommended_plugins>keep me</recommended_plugins> and this"},
		{"literal multiline tag", "<recommended_plugins>\nPlease keep this text\n</recommended_plugins>", "user:<recommended_plugins>\nPlease keep this text\n</recommended_plugins>"},
		{"literal list within tags", "<recommended_plugins>\n- my plugin idea\n</recommended_plugins>", "user:<recommended_plugins>\n- my plugin idea\n</recommended_plugins>"},
		{"aborted", "<turn_aborted>The user interrupted</turn_aborted>", "notice:turn interrupted"},
		{"unclosed envelope", "<environment_context>never closed", ""},
		{"codex apps page", `<external_codex_apps_open_page>{"page_id":null}</external_codex_apps_open_page>`, ""},
		{"apps page then prompt", "<external_codex_apps_open_page>{\"page_id\":null}</external_codex_apps_open_page>\nhello", "user:hello"},
		{"in-app browser state", "<external_browser_tabs>\n<in-app-browser-context source=\"ambient-ui-state\">\nThe user has the in-app browser open.\n</in-app-browser-context>\n</external_browser_tabs>", ""},
	}
	for _, c := range cases {
		content, _ := jsonString(c.text)
		line := `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"text":` + content + `}]}}`
		if got := describe(eventsOf(t, "codex", line)); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		wantReplay := strings.HasPrefix(c.want, "user:<recommended_plugins>") ||
			strings.Contains(c.text, "<external_codex_apps_open_page>") ||
			strings.Contains(c.text, "<external_browser_tabs>")
		if got := CodexUserTextNeedsReplay([]byte(line)); got != wantReplay {
			t.Errorf("%s: needs replay = %v, want %v", c.name, got, wantReplay)
		}
	}
	// Encrypted reasoning has no summary, so nothing readable is kept.
	if got := eventsOf(t, "codex", `{"type":"response_item","payload":{"type":"reasoning","summary":[],"encrypted_content":"gAAAAABk"}}`); len(got) != 0 {
		t.Errorf("encrypted reasoning made %v", got)
	}
	if got := describe(eventsOf(t, "codex", `{"type":"response_item","payload":{"type":"reasoning","summary":[{"text":"I will look"}]}}`)); got != "thinking:I will look" {
		t.Errorf("summary = %q", got)
	}
}

// agy wraps the caller's prompt and adds its own context after it; only the prompt is
// the user's.
func TestAgyUserTextRules(t *testing.T) {
	cases := []struct{ name, text, want string }{
		{"plain", "hello", "user:hello"},
		{"request", "<USER_REQUEST>\nhi\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\ntime\n</ADDITIONAL_METADATA>", "user:hi"},
		{"request with settings", "<USER_REQUEST>\nrun it\n</USER_REQUEST>\n<USER_SETTINGS_CHANGE>\nmodel changed\n</USER_SETTINGS_CHANGE>", "user:run it"},
		{"slash command", "<USER_REQUEST>\n/kubectl 看一下\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\n@[ITEM]\n</ADDITIONAL_METADATA>", "user:/kubectl 看一下"},
		{"empty request", "<USER_REQUEST>\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\ntime\n</ADDITIONAL_METADATA>", ""},
		{"unclosed request", "<USER_REQUEST>\nhello", "user:hello"},
		{"closing tag in the prompt", "<USER_REQUEST>\nwhy is </USER_REQUEST> lost?\n</USER_REQUEST>", "user:why is </USER_REQUEST> lost?"},
		{"settings only", "<USER_SETTINGS_CHANGE>\nmodel changed\n</USER_SETTINGS_CHANGE>", ""},
		{"metadata only", "<ADDITIONAL_METADATA>\ntime\n</ADDITIONAL_METADATA>", ""},
	}
	for _, c := range cases {
		content, _ := jsonString(c.text)
		got := describe(eventsOf(t, "agy", `{"source":"USER_EXPLICIT","type":"USER_INPUT","content":`+content+`}`))
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	// A row of agy's own context is not a turn, so it must not reopen a finished one.
	meta := &SessionMeta{State: StateDone}
	(agySessions{}).ParseLine([]byte(`{"source":"USER_EXPLICIT","type":"USER_INPUT","content":"<ADDITIONAL_METADATA>time</ADDITIONAL_METADATA>"}`), meta)
	if meta.State != StateDone {
		t.Errorf("metadata-only row changed state to %s", meta.State)
	}
}

func TestToolFailuresAreMarked(t *testing.T) {
	failed := func(events []Event) bool {
		for _, e := range events {
			if e.Type == "tool_result" {
				return e.IsError
			}
		}
		t.Fatalf("no tool result in %v", events)
		return false
	}
	cases := []struct {
		name string
		got  bool
		want bool
	}{
		{"claude error", failed(eventsOf(t, "claude", `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t","is_error":true,"content":"x"}]}}`)), true},
		{"claude ok", failed(eventsOf(t, "claude", `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t","content":"x"}]}}`)), false},
		{"codex exit code", failed(eventsOf(t, "codex", `{"type":"response_item","payload":{"type":"function_call_output","call_id":"c","output":"Exit code: 2\nWall time: 1s\nOutput:\nboom"}}`)), true},
		{"codex process exited", failed(eventsOf(t, "codex", `{"type":"response_item","payload":{"type":"function_call_output","call_id":"c","output":"Chunk ID: 1\nProcess exited with code 1\nOutput:\nboom"}}`)), true},
		{"codex exit zero", failed(eventsOf(t, "codex", `{"type":"response_item","payload":{"type":"function_call_output","call_id":"c","output":"Exit code: 0\nOutput:\nfine"}}`)), false},
		{"codex metadata", failed(eventsOf(t, "codex", `{"type":"response_item","payload":{"type":"function_call_output","call_id":"c","output":{"output":"x","metadata":{"exit_code":1}}}}`)), true},
		{"codex success false", failed(eventsOf(t, "codex", `{"type":"response_item","payload":{"type":"function_call_output","call_id":"c","output":{"content":"x","success":false}}}`)), true},
		{"pi error", failed(eventsOf(t, "pi", `{"type":"message","message":{"role":"toolResult","toolCallId":"t","isError":true,"content":[{"type":"text","text":"x"}]}}`)), true},
		{"pi ok", failed(eventsOf(t, "pi", `{"type":"message","message":{"role":"toolResult","toolCallId":"t","content":[{"type":"text","text":"x"}]}}`)), false},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s: failed = %v, want %v", c.name, c.got, c.want)
		}
	}
}

func TestPiDropsBookkeepingEntries(t *testing.T) {
	for _, row := range []string{
		`{"type":"message","message":{"role":"system","content":"x"}}`,
		`{"type":"usage","kind":"cache_warm","usage":{}}`,
		`{"type":"custom","customType":"x","data":{}}`,
		`{"type":"label","targetId":"a","label":"l"}`,
		`{"type":"model_change","provider":"p","modelId":"m"}`,
	} {
		if got := eventsOf(t, "pi", row); len(got) != 0 {
			t.Errorf("%s made %v", row, got)
		}
	}
}
