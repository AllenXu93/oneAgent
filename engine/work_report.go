package engine

import (
	"encoding/json"
	"io"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var workCommand = regexp.MustCompile(`^(?:"/[^"\n]+"|'/[^'\n]*(?:'"'"'[^'\n]*)*'|/[^[:space:];|&]+|oneagent)[ \t]+work[ \t]+report[ \t]+--stdin(?:[ \t\n<]|$)`)

const workCodeJSONString = `"(?:[^"\\]|\\.)*"`
const workCodeString = `(` + workCodeJSONString + `)`
const workCodeDir = `(?:workdir|"workdir")\s*:\s*` + workCodeString
const workCodeArgs = `\{\s*(?:` + workCodeDir + `\s*,\s*)?(?:cmd|"cmd")\s*:\s*` + workCodeString +
	`(?:\s*,\s*` + workCodeDir + `)?\s*\}`

const workCodeReportKey = `(?:cmd|workdir|max_output_tokens|"cmd"|"workdir"|"max_output_tokens")`
const workCodeReportValue = `(?:` + workCodeJSONString + `|[1-9][0-9]*)`
const workCodeReportProperty = workCodeReportKey + `\s*:\s*` + workCodeReportValue
const workCodeReportObject = `\{\s*(` + workCodeReportProperty + `(?:\s*,\s*` + workCodeReportProperty + `){0,2})\s*\}`

var workCodeModeCommand = regexp.MustCompile(`^text\s*\(\s*\(\s*await\s+tools\.exec_command\s*\(\s*` + workCodeReportObject +
	`\s*\)\s*\)\s*\.output\s*\)\s*;?$`)
var workCodeModeWholeResultCommand = regexp.MustCompile(`^text\s*\(\s*await\s+tools\.exec_command\s*\(\s*` + workCodeReportObject +
	`\s*\)\s*\)\s*;?$`)
var workCodeReportPropertyParts = regexp.MustCompile(`(` + workCodeReportKey + `)\s*:\s*(` + workCodeReportValue + `)`)
var workCodexResult = regexp.MustCompile(`(?s)^(?:Chunk ID: [^\n]+\n)?(?:Wall time: [^\n]+\n)?Process exited with code 0\n(?:Original token count: [0-9]+\n)?(?:Final )?Output:\s*(.+)$`)
var workCodexLegacyResult = regexp.MustCompile(`(?s)^Exit code: 0\nWall time: [^\n]+\nOutput:\s*(.+)$`)
var workCodeModeResult = regexp.MustCompile(`(?s)^Script completed\nWall time [0-9.]+ seconds\nOutput:\s*(.+)$`)

const workCodeShellToken = `('[A-Za-z0-9_./-]+'|[A-Za-z0-9_./-]+)`

var workCodeModeWritePatch = regexp.MustCompile(`^text\s*\(\s*await\s+tools\.apply_patch\s*\(\s*` + workCodeString + `\s*\)\s*\)\s*;?$`)
var workCodeModeWriteShell = regexp.MustCompile(`^text\s*\(\s*await\s+tools\.exec_command\s*\(\s*` + workCodeArgs + `\s*\)\s*\)\s*;?$`)
var workCodeShellCreate = regexp.MustCompile(`^\(set -o noclobber; cat > ` + workCodeShellToken + ` <<'([A-Za-z_][A-Za-z0-9_]*)'$`)
var workCodeShellRead = regexp.MustCompile(`^\) && cat ` + workCodeShellToken + `\n?$`)

type workReportInvocation struct {
	command         string
	wholeResult     bool
	maxOutputTokens uint64
}

// IsWorkReportCommand recognizes direct shell calls and the constrained Codex Code Mode wrappers.
func IsWorkReportCommand(event Event) bool {
	return workReportCommand(event).command != ""
}

func workReportCommand(event Event) workReportInvocation {
	event = Canonicalize([]Event{event})[0]
	if event.Kind == ToolKindShell {
		cmd := strings.TrimSpace(event.Command)
		if workCommand.MatchString(cmd) {
			return workReportInvocation{command: cmd}
		}
		return workReportInvocation{}
	}
	if event.Tool != "exec" {
		return workReportInvocation{}
	}
	var code string
	if json.Unmarshal(event.Input, &code) != nil {
		return workReportInvocation{}
	}
	code = strings.TrimSpace(code)
	var invocation workReportInvocation
	wrapper := workCodeModeCommand.FindStringSubmatch(code)
	if wrapper == nil {
		wrapper = workCodeModeWholeResultCommand.FindStringSubmatch(code)
		if wrapper == nil {
			return workReportInvocation{}
		}
		invocation.wholeResult = true
	}

	seen := make(map[string]bool, 3)
	for _, property := range workCodeReportPropertyParts.FindAllStringSubmatch(wrapper[1], -1) {
		key, value := strings.Trim(property[1], `"`), property[2]
		if seen[key] {
			return workReportInvocation{}
		}
		seen[key] = true
		switch key {
		case "cmd":
			if json.Unmarshal([]byte(value), &invocation.command) != nil {
				return workReportInvocation{}
			}
		case "workdir":
			var path string
			if json.Unmarshal([]byte(value), &path) != nil {
				return workReportInvocation{}
			}
		case "max_output_tokens":
			// Limit the decimal literal to JavaScript's exact integer range.
			count, err := strconv.ParseUint(value, 10, 53)
			if err != nil {
				return workReportInvocation{}
			}
			invocation.maxOutputTokens = count
		}
	}
	invocation.command = strings.TrimSpace(invocation.command)
	if !workCommand.MatchString(invocation.command) {
		return workReportInvocation{}
	}
	return invocation
}

var workShellDoubleQuote = strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "$", "\\$", "`", "\\`")

// WorkReportWorkerCommandMatches compares two observations of the same shell command.
func WorkReportWorkerCommandMatches(native, worker Event) bool {
	cmd := workReportCommand(native).command
	if cmd == "" || worker.Kind != ToolKindShell {
		return false
	}
	actual := strings.TrimSpace(worker.Command)
	if actual == cmd {
		return true
	}
	// Codex's shell journal may show argv joined as a login shell invocation.
	quoted := `"` + workShellDoubleQuote.Replace(cmd) + `"`
	return actual == "/bin/zsh -lc "+quoted || actual == "/bin/bash -lc "+quoted
}

// WorkReportOutput unwraps stdout from the supported native shell tool results.
func WorkReportOutput(output string) string {
	output = strings.TrimSpace(output)
	if matched := workCodexResult.FindStringSubmatch(output); matched != nil {
		return matched[1]
	}
	if matched := workCodexLegacyResult.FindStringSubmatch(output); matched != nil {
		return matched[1]
	}
	if matched := workCodeModeResult.FindStringSubmatch(output); matched != nil {
		return matched[1]
	}
	return output
}

// WorkReportResultOutput reads stdout using the result format requested by the
// original invocation. The ordinary stdout path cannot unwrap a tool object.
func WorkReportResultOutput(call Event, output string) string {
	invocation := workReportCommand(call)
	if invocation.command == "" {
		return ""
	}
	if !invocation.wholeResult {
		return WorkReportOutput(output)
	}
	wrapped := workCodeModeResult.FindStringSubmatch(strings.TrimSpace(output))
	if wrapped == nil {
		return ""
	}
	return workCodeModeReportResult(wrapped[1], invocation.maxOutputTokens)
}

func workCodeModeReportResult(result string, maxOutputTokens uint64) string {
	decoder := json.NewDecoder(strings.NewReader(result))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return ""
	}
	var chunkID, output *string
	var wallTime *float64
	var exitCode *int
	var originalTokens *uint64
	seen := make(map[string]bool, 5)
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || seen[key] {
			return ""
		}
		seen[key] = true
		var field any
		switch key {
		case "chunk_id":
			field = &chunkID
		case "wall_time_seconds":
			field = &wallTime
		case "exit_code":
			field = &exitCode
		case "original_token_count":
			field = &originalTokens
		case "output":
			field = &output
		default:
			// Session handles, running/truncation flags and unfamiliar result
			// variants do not prove a completed command and intact stdout.
			return ""
		}
		if err := decoder.Decode(field); err != nil {
			return ""
		}
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') || decoder.Decode(new(any)) != io.EOF {
		return ""
	}
	if exitCode == nil || *exitCode != 0 || output == nil ||
		seen["chunk_id"] && (chunkID == nil || *chunkID == "") ||
		seen["wall_time_seconds"] && (wallTime == nil || *wallTime < 0) ||
		seen["original_token_count"] && (originalTokens == nil || *originalTokens == 0) ||
		maxOutputTokens != 0 && (originalTokens == nil || *originalTokens > maxOutputTokens) {
		return ""
	}
	return *output
}

// WorkWrittenPaths returns the files named by a supported write result.
func WorkWrittenPaths(call, result Event) []string {
	if result.IsError {
		return nil
	}
	canonical := Canonicalize([]Event{call})[0]
	switch canonical.Tool {
	case "Write", "Edit":
		if canonical.Path != "" {
			return []string{canonical.Path}
		}
	case "apply_patch":
		files, ok := strings.CutPrefix(strings.TrimSpace(WorkReportOutput(result.Output)), "Success. Updated the following files:\n")
		if !ok {
			return nil
		}
		lines := strings.Split(files, "\n")
		paths := make([]string, 0, len(lines))
		for _, line := range lines {
			if len(line) < 3 || line[1] != ' ' || !strings.ContainsRune("AM", rune(line[0])) {
				return nil
			}
			paths = append(paths, line[2:])
		}
		return paths
	case "exec":
		if path := workCodeModeWrittenPath(canonical.Input, result.Output); path != "" {
			return []string{path}
		}
	}
	return nil
}

func workCodeModeWrittenPath(input json.RawMessage, output string) string {
	wrapped := workCodeModeResult.FindStringSubmatch(strings.TrimSpace(output))
	var code string
	if wrapped == nil || json.Unmarshal(input, &code) != nil {
		return ""
	}
	code = strings.TrimSpace(code)
	if patch := workCodeModeWritePatch.FindStringSubmatch(code); patch != nil && wrapped[1] == "{}" {
		var body string
		if json.Unmarshal([]byte(patch[1]), &body) == nil {
			return workCodeAddedPath(body)
		}
		return ""
	}
	shell := workCodeModeWriteShell.FindStringSubmatch(code)
	if shell == nil || (shell[1] == "") == (shell[3] == "") {
		return ""
	}
	var command, dir string
	if json.Unmarshal([]byte(shell[2]), &command) != nil || json.Unmarshal([]byte(shell[1]+shell[3]), &dir) != nil ||
		!filepath.IsAbs(dir) || !workCodeWritePath(dir) {
		return ""
	}
	return workCodeShellWrittenPath(command, dir, wrapped[1])
}

func workCodeAddedPath(patch string) string {
	lines := strings.Split(strings.TrimSuffix(patch, "\n"), "\n")
	if len(lines) < 3 || lines[0] != "*** Begin Patch" || lines[len(lines)-1] != "*** End Patch" {
		return ""
	}
	path, ok := strings.CutPrefix(lines[1], "*** Add File: ")
	if !ok || !workCodeWritePath(path) {
		return ""
	}
	for _, line := range lines[2 : len(lines)-1] {
		if !strings.HasPrefix(line, "+") {
			return ""
		}
	}
	return path
}

func workCodeShellWrittenPath(command, dir, output string) string {
	header, script, ok := strings.Cut(command, "\n")
	create := workCodeShellCreate.FindStringSubmatch(header)
	if !ok || create == nil {
		return ""
	}
	// The first delimiter ends the literal here-document. The remaining
	// command must read the same path only if the no-clobber write succeeded.
	content, tail, ok := strings.Cut("\n"+script, "\n"+create[2]+"\n")
	read := workCodeShellRead.FindStringSubmatch(tail)
	path := strings.Trim(create[1], "'")
	if !ok || read == nil || strings.Trim(read[1], "'") != path || strings.HasPrefix(path, "-") || !workCodeWritePath(path) {
		return ""
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	rel, err := filepath.Rel(dir, path)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return ""
	}
	if content != "" {
		content = strings.TrimPrefix(content, "\n") + "\n"
	}
	var result struct {
		ExitCode  *int    `json:"exit_code"`
		SessionID *int    `json:"session_id"`
		Output    *string `json:"output"`
	}
	if json.Unmarshal([]byte(output), &result) != nil || result.ExitCode == nil || *result.ExitCode != 0 ||
		result.SessionID != nil || result.Output == nil || *result.Output != content {
		return ""
	}
	return path
}

func workCodeWritePath(path string) bool {
	return path != "" && path != "." && path != string(filepath.Separator) && filepath.Clean(path) == path &&
		(filepath.IsAbs(path) || filepath.IsLocal(path)) && strings.TrimSpace(path) == path &&
		!strings.ContainsFunc(path, unicode.IsControl)
}
