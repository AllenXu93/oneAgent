package engine

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func lines(n int, line string) string { return strings.Repeat(line+"\n", n) }

// pad is n bytes of text that is not base64: a letter and a dot, over and over.
func pad(letter string, n int) string { return strings.Repeat(letter+".", n/2) }

func TestTrimToolOutput(t *testing.T) {
	small := pad("a", 4096)
	if got := Trim(Event{Type: "tool_result", Output: small}); got.Output != small || got.OutputBytes != 4096 {
		t.Fatalf("an output at the limit is kept: %d bytes, OutputBytes %d", len(got.Output), got.OutputBytes)
	}

	big := pad("x", 10000)
	got := Trim(Event{Type: "tool_result", Output: big})
	// 2 KiB from each end and the marker with the 5,904 bytes left out.
	if want := pad("x", 2048) + "[... 5,904 bytes omitted ...]" + pad("x", 2048); got.Output != want {
		t.Fatalf("success cut = %d bytes: %.60q", len(got.Output), got.Output)
	}
	if got.OutputBytes != 10000 {
		t.Fatalf("OutputBytes = %d, the size before the cut", got.OutputBytes)
	}

	// A failure keeps more, and more of the end, where the error is.
	if kept := Trim(Event{Type: "tool_result", Output: pad("y", 8192), IsError: true}); len(kept.Output) != 8192 {
		t.Fatalf("a failure up to 8 KiB is kept: %d", len(kept.Output))
	}
	failed := Trim(Event{Type: "tool_result", Output: pad("h", 3000) + pad("m", 9000) + pad("e", 7000), IsError: true})
	if !strings.HasPrefix(failed.Output, pad("h", 2048)+"[... ") || !strings.HasSuffix(failed.Output, " bytes omitted ...]"+pad("e", 6144)) {
		t.Fatalf("failure cut: %.30q ... %.30q", failed.Output, failed.Output[len(failed.Output)-30:])
	}
	if failed.OutputBytes != 19000 || !failed.IsError {
		t.Fatalf("failed = %d bytes, error %v", failed.OutputBytes, failed.IsError)
	}
}

func TestTrimCutsOnCharactersAndLines(t *testing.T) {
	// Three-byte characters: the cut at 2048 would fall inside one.
	got := Trim(Event{Type: "tool_result", Output: strings.Repeat("字", 3000)})
	if !utf8.ValidString(got.Output) {
		t.Fatalf("the cut split a character: %q", got.Output)
	}

	// With lines, the cut falls at a line end near it, and the marker has a line to itself.
	text := lines(2000, "0123456789 0123456789 0123456789")
	got = Trim(Event{Type: "tool_result", Output: text})
	head, rest, _ := strings.Cut(got.Output, "[... ")
	_, tail, _ := strings.Cut(rest, " bytes omitted ...]\n")
	if !strings.HasSuffix(head, "\n") || !strings.HasPrefix(tail, "0123456789") || !strings.HasSuffix(tail, "\n") {
		t.Fatalf("cut not on lines: head ends %q, tail starts %.12q", head[len(head)-3:], tail)
	}
	if len(head) > 2048 || len(tail) > 2048 {
		t.Fatalf("kept %d + %d", len(head), len(tail))
	}
}

func TestTrimIsDeterministicAndOnlyCutsOnce(t *testing.T) {
	in := Event{Type: "tool_result", Output: lines(3000, "a line of output")}
	once := Trim(in)
	if again := Trim(in); again.Output != once.Output {
		t.Fatal("two runs differ")
	}
	twice := Trim(once)
	if twice.Output != once.Output || twice.OutputBytes != once.OutputBytes {
		t.Fatal("a trimmed event was cut again")
	}
}

func TestTrimMessages(t *testing.T) {
	ok := pad("w", 65536)
	for _, kind := range []string{TypeUser, TypeAssistant, TypeThinking} {
		if got := Trim(Event{Type: kind, Text: ok}); got.Text != ok {
			t.Fatalf("%s at 64 KiB was cut", kind)
		}
		got := Trim(Event{Type: kind, Text: pad("a", 48*1024) + pad("m", 40000) + pad("z", 16*1024)})
		if !strings.HasPrefix(got.Text, pad("a", 48*1024)+"[... 40,000 bytes omitted ...]") || !strings.HasSuffix(got.Text, pad("z", 16*1024)) {
			t.Fatalf("%s cut = %d bytes", kind, len(got.Text))
		}
	}
	if got := Trim(Event{Type: TypeNotice, Text: "模型: x"}); got.Text != "模型: x" {
		t.Fatal("a short status changed")
	}
}

func TestTrimToolInputKeepsJSONValid(t *testing.T) {
	input := `{"file_path":"/a/b.go","content":"` + pad("c", 5000) + `","n":12345678901234567890,"nested":{"list":["short","` + pad("d", 2000) + `",true,null],"x":1.50},"<tag>":"&"}`
	got := Trim(Event{Type: "tool_use", Tool: "Write", Input: json.RawMessage(input)})
	if !json.Valid(got.Input) {
		t.Fatalf("invalid JSON: %.100s", got.Input)
	}
	var in, out map[string]any
	d := json.NewDecoder(strings.NewReader(input))
	d.UseNumber()
	_ = d.Decode(&in)
	d = json.NewDecoder(strings.NewReader(string(got.Input)))
	d.UseNumber()
	if err := d.Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out["file_path"] != "/a/b.go" || out["n"] != json.Number("12345678901234567890") || out["<tag>"] != "&" {
		t.Fatalf("a short value changed: %v", out)
	}
	content := out["content"].(string)
	if !strings.HasPrefix(content, pad("c", 512)+"[... 3,976 bytes omitted ...]") || !strings.HasSuffix(content, pad("c", 512)) || len(content) > 1100 {
		t.Fatalf("content = %d bytes", len(content))
	}
	list := out["nested"].(map[string]any)["list"].([]any)
	if list[0] != "short" || list[2] != true || list[3] != nil || !strings.Contains(list[1].(string), "omitted") {
		t.Fatalf("list = %.80v", list)
	}
	// The keys come out in the order they went in.
	order := []string{`"file_path"`, `"content"`, `"n"`, `"nested"`, `"<tag>"`}
	last := -1
	for _, key := range order {
		at := strings.Index(string(got.Input), key)
		if at <= last {
			t.Fatalf("key order changed: %.120s", got.Input)
		}
		last = at
	}
	// An input with nothing long is the very same bytes.
	short := json.RawMessage(`{ "a" : "b",  "c":[1, 2] }`)
	if got = Trim(Event{Type: "tool_use", Tool: "X", Input: short}); string(got.Input) != string(short) {
		t.Fatalf("short input rewritten: %s", got.Input)
	}
	longKeysOnly := json.RawMessage(`{` + strings.Repeat(`"k":1,`, 400) + `"z":2}`)
	if got = Trim(Event{Type: "tool_use", Tool: "X", Input: longKeysOnly}); string(got.Input) != string(longKeysOnly) {
		t.Fatal("an input without long strings was rewritten")
	}
}

func TestTrimRewritesEveryJSONShape(t *testing.T) {
	// The identity rewrite must give the same JSON back, whatever the shape.
	for _, doc := range []string{
		`{"a":[],"b":{},"c":[[],{}],"d":[{"e":[1,{"f":null}]}],"g":"x\"y\\z\n","h":-0.5e3,"i":false}`,
		`[1,"two",[3,[4]],{"five":5}]`,
		`"just a string"`, `12`, `null`,
	} {
		dec := json.NewDecoder(strings.NewReader(doc))
		dec.UseNumber()
		var out bytes.Buffer
		changed, err := rewriteJSON(dec, &out, func(s string) string { return s })
		if err != nil || changed {
			t.Fatalf("%s: changed %v, err %v", doc, changed, err)
		}
		var want, got any
		_ = json.Unmarshal([]byte(doc), &want)
		if err = json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatalf("%s -> %s: %v", doc, out.String(), err)
		}
		wantJSON, _ := json.Marshal(want)
		gotJSON, _ := json.Marshal(got)
		if string(wantJSON) != string(gotJSON) {
			t.Fatalf("%s -> %s", doc, out.String())
		}
	}
}

func TestTrimBase64(t *testing.T) {
	blob := strings.Repeat("QUJD", 8192) // 32 KiB of base64
	for _, event := range []Event{
		{Type: "tool_result", Output: "before " + blob + " after"},
		{Type: TypeAssistant, Text: "an image: data:image/png;base64," + blob[:2000] + " done"},
	} {
		got := Trim(event)
		text := got.Output + got.Text
		if strings.Contains(text, "QUJD") || !strings.Contains(text, "[image, ") || !strings.Contains(text, " KB]") {
			t.Fatalf("base64 kept: %.80s", text)
		}
	}
	if got := Trim(Event{Type: "tool_result", Output: "before " + blob}); !strings.HasPrefix(got.Output, "before [image, 32 KB]") {
		t.Fatalf("output = %q", got.Output)
	}
	input := json.RawMessage(`{"data":"` + blob + `","media_type":"image/png"}`)
	got := Trim(Event{Type: "tool_use", Tool: "X", Input: input})
	if !strings.Contains(string(got.Input), `"[image, 32 KB]"`) || !strings.Contains(string(got.Input), "image/png") {
		t.Fatalf("input = %.100s", got.Input)
	}
	// Ordinary long words are not images.
	prose := strings.Repeat("word ", 500)
	if got = Trim(Event{Type: TypeAssistant, Text: prose}); got.Text != prose {
		t.Fatal("prose changed")
	}
}

func TestSummary(t *testing.T) {
	cases := []struct {
		tool, input, want string
	}{
		{"Bash", `{"command":"git log --oneline | head -10\nsecond line","description":"x"}`, "git log --oneline | head -10"},
		{"bash", `{"command":"ls"}`, "ls"},
		{"shell", `{"command":["bash","-lc","go test ./..."]}`, "bash -lc go test ./..."},
		{"exec_command", `{"cmd":"make"}`, "make"},
		{"Read", `{"file_path":"docs/driver-and-sync.md","limit":10}`, "docs/driver-and-sync.md"},
		{"write", `{"path":"/tmp/x","content":"y"}`, "/tmp/x"},
		{"Edit", `{"old_string":"a","file_path":"main.go"}`, "main.go"},
		{"Grep", `{"pattern":"func main","path":"cmd","output_mode":"content"}`, "func main cmd"},
		{"Glob", `{"pattern":"**/*.go"}`, "**/*.go"},
		{"WebFetch", `{"timeout":5,"url":"https://example.com","prompt":"p"}`, "WebFetch https://example.com"},
		{"Mystery", `{"n":1}`, "Mystery"},
		{"Mystery", ``, "Mystery"},
		{"Bash", `{"command":""}`, "Bash"},
		{"Bash", `not json`, "Bash"},
	}
	for _, c := range cases {
		if got := Summary(c.tool, json.RawMessage(c.input)); got != c.want {
			t.Errorf("%s %s -> %q, want %q", c.tool, c.input, got, c.want)
		}
	}
	long := Summary("Bash", json.RawMessage(`{"command":"`+strings.Repeat("字", 300)+`"}`))
	if !utf8.ValidString(long) || len(long) > summaryMax+4 {
		t.Fatalf("long summary = %d bytes", len(long))
	}
	// Trim fills it in from the input as it was, before any cut.
	got := Trim(Event{Type: "tool_use", Tool: "Write", Input: json.RawMessage(`{"file_path":"a.go","content":"` + pad("c", 5000) + `"}`)})
	if got.Summary != "a.go" {
		t.Fatalf("summary = %q", got.Summary)
	}
	if kept := Trim(Event{Type: "tool_use", Tool: "Bash", Summary: "mine", Input: json.RawMessage(`{"command":"ls"}`)}); kept.Summary != "mine" {
		t.Fatal("a summary already there was replaced")
	}
}
