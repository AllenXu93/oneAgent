package engine

import (
	"encoding/json"
	"strings"

	"github.com/AllenXu93/oneAgent/engine/driver/codex"
)

// The normalized tool categories a host can display without knowing which CLI ran the
// tool. A tool a driver does not recognize is ToolKindOther.
const (
	ToolKindShell    = "shell"
	ToolKindRead     = "read"
	ToolKindWrite    = "write"
	ToolKindEdit     = "edit"
	ToolKindSearch   = "search"
	ToolKindWeb      = "web"
	ToolKindTask     = "task"
	ToolKindComputer = "computer"
	ToolKindOther    = "other"
)

// ToolKinder is optional: a driver maps its own CLI's tool names. The same name can
// mean different things in different CLIs and in MCP tools, so a driver that knows its
// CLI's names maps them itself; this is the fallback for a driver that does not.
type ToolKinder interface {
	ToolKind(tool string) string
}

// ToolKind maps the tool names that mean the same thing everywhere. It deliberately
// leaves out generic names such as "run", "create", "find", "command", "fetch" and
// "patch", whose meaning depends on the CLI; a driver maps those itself through
// ToolKinder. A name this table does not know is ToolKindOther rather than a guess.
func ToolKind(tool string) string {
	switch strings.ToLower(tool) {
	case "bash", "shell", "exec_command", "local_shell", "terminal", "commandexecution":
		return ToolKindShell
	case "read", "read_file", "notebookread", "readfile":
		return ToolKindRead
	case "write", "write_file", "writefile":
		return ToolKindWrite
	case "edit", "multiedit", "notebookedit", "apply_patch", "filechange":
		return ToolKindEdit
	case "grep", "glob", "ripgrep":
		return ToolKindSearch
	case "webfetch", "websearch", "web_fetch", "web_search", "browse":
		return ToolKindWeb
	case "task", "agent", "spawn_agent", "subagent":
		return ToolKindTask
	}
	return ToolKindOther
}

// toolKind asks the driver first and falls back to the common table.
func toolKind(d Driver, tool string) string {
	if kinder, ok := d.(ToolKinder); ok {
		return kinder.ToolKind(tool)
	}
	return ToolKind(tool)
}

// CommandActivity classifies driver-specific command wrappers and polls
// for display without changing the tool kind stored in the transcript.
func CommandActivity(driver, name string) (command, poll bool) {
	if driver == "codex" {
		return codex.CommandActivity(name)
	}
	return false, false
}

// ToolUse builds a live tool_use event with the same one-line Summary the transcript
// gets from Trim, and the common Kind. Drivers use toolUseFor to apply their own
// mapping.
func ToolUse(tool, callID string, input json.RawMessage) Event {
	return toolUseFor(nil, tool, callID, input)
}

// toolUseFor is ToolUse with a driver's own tool-name mapping, when it has one.
func toolUseFor(d Driver, tool, callID string, input json.RawMessage) Event {
	return Event{
		Type: TypeToolUse, Tool: tool, CallID: callID, Input: input,
		Kind: toolKind(d, tool), Summary: Summary(tool, input),
	}
}

// Claude Code's tool names. Its MCP tools are named mcp__<server>__<tool>, which stay
// ToolKindOther, since their meaning is the server's.
func (claudeDriver) ToolKind(tool string) string {
	switch strings.ToLower(tool) {
	case "bash":
		return ToolKindShell
	case "read", "notebookread":
		return ToolKindRead
	case "write":
		return ToolKindWrite
	case "edit", "multiedit", "notebookedit":
		return ToolKindEdit
	case "grep", "glob":
		return ToolKindSearch
	case "webfetch", "websearch":
		return ToolKindWeb
	case "task", "agent":
		return ToolKindTask
	}
	return ToolKindOther
}

// Codex's item types.
func (codexDriver) ToolKind(tool string) string {
	switch tool {
	case "commandExecution", "shell":
		return ToolKindShell
	case "fileChange":
		return ToolKindEdit
	case "webSearch":
		return ToolKindWeb
	}
	return ToolKindOther
}

// Agy's tool names. "run" means a shell command here, while "create" is left alone
// because its meaning depends on what it creates.
func (agyDriver) ToolKind(tool string) string {
	switch strings.ToLower(tool) {
	case "run", "run_command":
		return ToolKindShell
	case "read_file":
		return ToolKindRead
	case "write_file":
		return ToolKindWrite
	case "edit":
		return ToolKindEdit
	}
	return ToolKindOther
}

// Pi's tool names. "find" and "ls" mean different things elsewhere, so they are mapped
// here rather than in the common table; find searches, ls only lists.
func (piDriver) ToolKind(tool string) string {
	switch strings.ToLower(tool) {
	case "bash":
		return ToolKindShell
	case "read":
		return ToolKindRead
	case "write":
		return ToolKindWrite
	case "edit":
		return ToolKindEdit
	case "grep", "find":
		return ToolKindSearch
	case "webfetch", "websearch":
		return ToolKindWeb
	case "task", "agent":
		return ToolKindTask
	}
	return ToolKindOther
}
