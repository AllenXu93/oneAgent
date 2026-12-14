package engine

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestWorkWrittenPathsCodeMode(t *testing.T) {
	const patch = "*** Begin Patch\n*** Add File: release.md\n+# Launch rehearsal\n+\n+- Check the room.\n*** End Patch"
	const content = "# Launch rehearsal\n\n- Check the room. \n"
	const cwd = "/workspace/rehearsal"
	const command = "(set -o noclobber; cat > release.md <<'DOC'\n" + content + "DOC\n) && cat release.md"
	const success = "Script completed\nWall time 0.1 seconds\nOutput:\n"
	js := func(value string) string {
		wrapped, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(wrapped)
	}
	patchCall := func(input string) string {
		return "text(await tools.apply_patch(" + js(input) + "));"
	}
	shellCall := func(cmd, dir string) string {
		return "text(await tools.exec_command({cmd:" + js(cmd) + ",\"workdir\":" + js(dir) + "}))"
	}
	shellOutput := func(stdout string, exitCode string) string {
		return success + "{\"chunk_id\":\"a48c92\",\"wall_time_seconds\":0.01,\"exit_code\":" + exitCode +
			",\"original_token_count\":11,\"output\":" + js(stdout) + "}"
	}

	for _, tc := range []struct {
		name string
		code string
		out  string
		want []string
	}{
		{"patch add", patchCall(patch), success + "{}", []string{"release.md"}},
		{"shell create and read", shellCall(command, cwd), shellOutput(content, "0"), []string{cwd + "/release.md"}},
		{"patch wrong outcome", patchCall(patch), success + "{\"error\":\"failed\"}", nil},
		{"patch second invocation", patchCall(patch) + patchCall(patch), success + "{}", nil},
		{"patch extra file", patchCall(strings.Replace(patch, "*** End Patch", "*** Add File: another.md\n+second\n*** End Patch", 1)), success + "{}", nil},
		{"patch read outside", patchCall(strings.Replace(patch, "release.md", "../release.md", 1)), success + "{}", nil},
		{"patch dynamic input", "text(await tools.apply_patch(patch));", success + "{}", nil},
		{"patch outer failure", patchCall(patch), strings.Replace(success, "Script completed", "Script failed", 1) + "{}", nil},
		{"shell outer failure", shellCall(command, cwd), strings.Replace(shellOutput(content, "0"), "Script completed", "Script failed", 1), nil},
		{"shell failed", shellCall(command, cwd), shellOutput(content, "1"), nil},
		{"shell exit status absent", shellCall(command, cwd), success + "{\"output\":" + js(content) + "}", nil},
		{"shell output mismatch", shellCall(command, cwd), shellOutput(strings.TrimSpace(content), "0"), nil},
		{"shell cwd missing", "text(await tools.exec_command({cmd:" + js(command) + "}))", shellOutput(content, "0"), nil},
		{"shell cwd relative", shellCall(command, "../unspecified"), shellOutput(content, "0"), nil},
		{"shell different read", shellCall(strings.Replace(command, "&& cat release.md", "&& cat different.md", 1), cwd), shellOutput(content, "0"), nil},
		{"shell unguarded", shellCall("set -o noclobber\ncat > release.md <<'DOC'\n"+content+"DOC\ncat release.md", cwd), shellOutput(content, "0"), nil},
		{"shell unquoted delimiter", shellCall(strings.Replace(command, "'DOC'", "DOC", 1), cwd), shellOutput(content, "0"), nil},
		{"shell command substitution", shellCall(strings.ReplaceAll(command, "release.md", "$(pwd)/release.md"), cwd), shellOutput(content, "0"), nil},
		{"shell arbitrary chaining", shellCall(command+" && touch extra.md", cwd), shellOutput(content, "0"), nil},
		{"shell traversal", shellCall(strings.ReplaceAll(command, "release.md", "../release.md"), cwd), shellOutput(content, "0"), nil},
		{"shell cat option", shellCall(strings.ReplaceAll(command, "release.md", "-n"), cwd), shellOutput(content, "0"), nil},
		{"shell dynamic input", "text(await tools.exec_command({cmd: command, workdir: cwd}))", shellOutput(content, "0"), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := WorkWrittenPaths(Event{Type: TypeToolUse, Tool: "exec", Input: json.RawMessage(js(tc.code))},
				Event{Type: TypeToolResult, Output: tc.out})
			if !slices.Equal(got, tc.want) {
				t.Errorf("written paths = %q, want %q", got, tc.want)
			}
		})
	}
	if got := WorkWrittenPaths(Event{Type: TypeToolUse, Tool: "exec", Input: json.RawMessage(js(patchCall(patch)))},
		Event{Type: TypeToolResult, IsError: true, Output: success + "{}"}); len(got) != 0 {
		t.Errorf("error result yielded %q", got)
	}
}

func TestWorkReportCodeModeOutputTokenLimit(t *testing.T) {
	const command = `cmd:"oneagent work report --stdin"`
	const workdir = `workdir:"/allowed workspace"`
	invoke := func(args string) string {
		return "text((await tools.exec_command({" + args + "})).output);"
	}
	for _, tc := range []struct {
		name string
		code string
		want bool
	}{
		{name: "direct without limit", code: invoke(command), want: true},
		{name: "limit only", code: invoke(command + ",max_output_tokens:50"), want: true},
		{name: "limit first", code: invoke("max_output_tokens:1," + command + "," + workdir), want: true},
		{name: "limit second", code: invoke(command + ",max_output_tokens:900," + workdir), want: true},
		{name: "quoted limit last", code: invoke(workdir + "," + command + `,"max_output_tokens":902`), want: true},
		{name: "extra JavaScript call", code: invoke(command+",max_output_tokens:50") + " text(1);"},
		{name: "second exec call", code: invoke(command+",max_output_tokens:50") + invoke(command)},
		{name: "wrong output selector", code: strings.Replace(invoke(command+",max_output_tokens:50"), ".output", ".exit_code", 1)},
		{name: "unknown key", code: invoke(command + ",max_output_tokens:50,yield_time_ms:1")},
		{name: "duplicate limit with quoted key", code: invoke(command + `,max_output_tokens:50,"max_output_tokens":100`)},
		{name: "duplicate command", code: invoke(command + `,max_output_tokens:50,"cmd":"echo unrelated"`)},
		{name: "duplicate directory", code: invoke(command + ",max_output_tokens:50," + workdir + "," + workdir)},
		{name: "missing report command", code: invoke(workdir + ",max_output_tokens:50")},
		{name: "unrelated shell command", code: invoke(`cmd:"echo oneagent work report --stdin",max_output_tokens:50`)},
		{name: "call in limit", code: invoke(command + ",max_output_tokens:getLimit()")},
		{name: "expression in limit", code: invoke(command + ",max_output_tokens:40+10")},
		{name: "array in limit", code: invoke(command + ",max_output_tokens:[50]")},
		{name: "quoted number", code: invoke(command + `,max_output_tokens:"50"`)},
		{name: "nonpositive number", code: invoke(command + ",max_output_tokens:0")},
		{name: "negative number", code: invoke(command + ",max_output_tokens:-50")},
		{name: "exponent", code: invoke(command + ",max_output_tokens:1e2")},
		{name: "fraction", code: invoke(command + ",max_output_tokens:50.5")},
		{name: "legacy octal", code: invoke(command + ",max_output_tokens:050")},
		{name: "imprecise integer", code: invoke(command + ",max_output_tokens:9007199254740993")},
		{name: "spread", code: invoke(command + ",max_output_tokens:50,...other")},
		{name: "computed key", code: invoke(command + `,["max_output_tokens"]:50`)},
		{name: "trailing comma", code: invoke(command + ",max_output_tokens:50,")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, err := json.Marshal(tc.code)
			if err != nil {
				t.Fatal(err)
			}
			event := Event{Type: TypeToolUse, Tool: "exec", Input: input}
			if got := IsWorkReportCommand(event); got != tc.want {
				t.Fatalf("accepted report command = %t, want %t", got, tc.want)
			}
		})
	}
}
