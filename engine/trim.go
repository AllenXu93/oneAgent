package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"
)

// The sizes Trim keeps, in bytes. A tool's output is mostly noise, so it gets the least,
// and a failure the most at the end, where the error is. What people wrote and what the
// model answered is the conversation, and is cut only when huge.
const (
	outputLimit     = 4 << 10
	outputHead      = 2 << 10
	outputTail      = 2 << 10
	failureLimit    = 8 << 10
	failureHead     = 2 << 10
	failureTail     = 6 << 10
	inputStringMax  = 1 << 10
	inputStringHead = 512
	inputStringTail = 512
	messageLimit    = 64 << 10
	messageHead     = 48 << 10
	messageTail     = 16 << 10
	summaryMax      = 200
)

// Trim shortens an event's bulky content by fixed rules, the same for every CLI. It is
// deterministic, so a worker that replays a turn trims to the same result. Whoever
// stores an event calls it first; the live callback of a Sink is not trimmed.
//
//   - tool output: past 4 KiB, 2 KiB from each end; a failure past 8 KiB, 2 KiB and 6 KiB
//   - tool input: a string value past 1 KiB keeps 512 bytes from each end, and the JSON
//     stays valid with its keys and structure as they were
//   - images and other base64 become [image, N KB]
//   - what was said, answered or thought: past 64 KiB, 48 KiB and 16 KiB
//
// The cut falls on a UTF-8 boundary and, where it can, on a line break. OutputBytes is
// the size before the cut, and a tool call gets its one-line Summary. Text that already
// carries the marker is not cut again.
func Trim(e Event) Event {
	switch e.Type {
	case "tool_result":
		if e.OutputBytes == 0 {
			e.OutputBytes = len(e.Output)
		}
		head, tail, limit := outputHead, outputTail, outputLimit
		if e.IsError {
			head, tail, limit = failureHead, failureTail, failureLimit
		}
		e.Output = cut(dropBase64(e.Output), limit, head, tail)
	case "tool_use":
		if e.Kind == "" {
			e.Kind = ToolKind(e.Tool)
		}
		if e.Summary == "" {
			e.Summary = Summary(e.Tool, e.Input)
		}
		fillToolFields(&e)
		e.Input = trimInput(e.Input)
	default:
		e.Text = cut(dropBase64(e.Text), messageLimit, messageHead, messageTail)
	}
	return e
}

var (
	base64URI  = regexp.MustCompile(`data:[A-Za-z0-9.+/-]+;base64,[A-Za-z0-9+/=_-]+`)
	base64Run  = regexp.MustCompile(`[A-Za-z0-9+/]{1000,}={0,2}`)
	omittedTag = regexp.MustCompile(`\[\.\.\. (?:省略 [\d,]+ 字节|[\d,]+ bytes omitted) \.\.\.\]`)
)

// dropBase64 replaces data URIs and long base64 runs, which are images or blobs.
func dropBase64(text string) string {
	if len(text) < 1000 && !strings.Contains(text, "base64,") {
		return text
	}
	mark := func(match string) string {
		return fmt.Sprintf("[image, %d KB]", max(1, len(match)/1024))
	}
	return base64Run.ReplaceAllStringFunc(base64URI.ReplaceAllStringFunc(text, mark), mark)
}

// cut keeps head bytes from the start and tail from the end of text longer than limit.
func cut(text string, limit, head, tail int) string {
	if len(text) <= limit || omittedTag.MatchString(text) {
		return text
	}
	headEnd := head
	// Prefer the end of a line, if one is near.
	if i := strings.LastIndexByte(text[:headEnd], '\n'); i >= headEnd-headEnd/4 {
		headEnd = i + 1
	}
	for headEnd > 0 && !utf8.RuneStart(text[headEnd]) {
		headEnd--
	}
	tailStart := len(text) - tail
	atLine := false
	if i := strings.IndexByte(text[tailStart:], '\n'); i >= 0 && i < tail/4 {
		tailStart += i + 1
		atLine = true
	}
	for tailStart < len(text) && !utf8.RuneStart(text[tailStart]) {
		tailStart++
	}
	marker := "[... " + thousands(tailStart-headEnd) + " bytes omitted ...]"
	if atLine {
		marker += "\n"
	}
	return text[:headEnd] + marker + text[tailStart:]
}

// thousands writes n with commas, such as 7,343.
func thousands(n int) string {
	digits := fmt.Sprint(n)
	var out []byte
	for i := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, digits[i])
	}
	return string(out)
}

// trimInput shortens the long string values of a tool call's JSON input, in place: the
// bytes between them are rewritten from the tokens, so the key order stays.
func trimInput(input json.RawMessage) json.RawMessage {
	if len(input) <= inputStringMax {
		return input
	}
	var out bytes.Buffer
	dec := json.NewDecoder(bytes.NewReader(input))
	dec.UseNumber()
	changed, err := rewriteJSON(dec, &out, func(s string) string {
		return cut(dropBase64(s), inputStringMax, inputStringHead, inputStringTail)
	})
	if err != nil || !changed {
		return input
	}
	return json.RawMessage(out.Bytes())
}

// rewriteJSON copies one JSON value, passing each string value (not keys) through f. It
// reports whether anything changed.
func rewriteJSON(dec *json.Decoder, out *bytes.Buffer, f func(string) string) (bool, error) {
	changed := false
	// stack holds, for each open container, whether it is an object and how many
	// elements it has written.
	type frame struct {
		object bool
		count  int
	}
	var stack []frame
	write := func(value any) error {
		data, err := marshalNoEscape(value)
		out.Write(data)
		return err
	}
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return changed, nil
		}
		if err != nil {
			return false, err
		}
		// Separators: a comma between elements, a colon after an object key.
		isKey := false
		if n := len(stack); n > 0 {
			top := &stack[n-1]
			if delim, ok := tok.(json.Delim); !(ok && (delim == '}' || delim == ']')) {
				if top.object && top.count%2 == 0 {
					isKey = true
				}
				switch {
				case top.object && top.count%2 == 1:
					out.WriteByte(':')
				case top.count > 0 && (!top.object || top.count%2 == 0):
					out.WriteByte(',')
				}
				top.count++
			}
		}
		switch v := tok.(type) {
		case json.Delim:
			switch v {
			case '{', '[':
				out.WriteRune(rune(v))
				stack = append(stack, frame{object: v == '{'})
			default:
				out.WriteRune(rune(v))
				stack = stack[:len(stack)-1]
			}
		case string:
			if !isKey {
				if short := f(v); short != v {
					v, changed = short, true
				}
			}
			if err = write(v); err != nil {
				return false, err
			}
		default:
			if err = write(v); err != nil {
				return false, err
			}
		}
	}
}

func marshalNoEscape(value any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	err := enc.Encode(value)
	return bytes.TrimRight(buf.Bytes(), "\n"), err
}

// Summary is a tool call's one line: the command of a shell, the path of a file tool,
// the pattern and path of a search, and for any other tool its name and first string
// argument.
func Summary(tool string, input json.RawMessage) string {
	fields := topLevelFields(input)
	find := func(keys ...string) string {
		for _, key := range keys {
			for _, f := range fields {
				if f.key == key {
					return f.text()
				}
			}
		}
		return ""
	}
	var line string
	switch strings.ToLower(tool) {
	case "bash", "shell", "exec_command", "local_shell":
		line = find("command", "cmd")
	case "read", "write", "edit", "multiedit", "notebookedit":
		line = find("file_path", "path", "filePath", "notebook_path")
	case "grep", "glob":
		line = strings.TrimSpace(find("pattern") + " " + find("path"))
	}
	if line == "" {
		for _, f := range fields {
			if s, ok := f.value.(string); ok && s != "" {
				line = strings.TrimSpace(tool + " " + s)
				break
			}
		}
	}
	if line == "" {
		line = tool
	}
	return oneLine(line)
}

type field struct {
	key   string
	value any
}

// text reads a string, or a list of strings as a command line.
func (f field) text() string {
	switch v := f.value.(type) {
	case string:
		return v
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				parts = append(parts, s)
			}
		}
		return strings.Join(parts, " ")
	}
	return ""
}

// topLevelFields lists an object's fields in the order they were written.
func topLevelFields(input json.RawMessage) []field {
	dec := json.NewDecoder(bytes.NewReader(input))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil
	}
	var fields []field
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok {
			return fields
		}
		var value any
		if dec.Decode(&value) != nil {
			return fields
		}
		fields = append(fields, field{name, value})
	}
	return fields
}

// oneLine is the first line of text, cut to a length that fits a listing.
func oneLine(text string) string {
	text = strings.TrimSpace(text)
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		text = strings.TrimSpace(text[:i])
	}
	if len(text) > summaryMax {
		end := summaryMax
		for end > 0 && !utf8.RuneStart(text[end]) {
			end--
		}
		text = text[:end] + "…"
	}
	return text
}
