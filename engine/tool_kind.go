package engine

import (
	"encoding/json"
	"strings"
)

// The normalized tool categories a host can display without knowing which CLI ran the
// tool. A tool a driver does not recognize is ToolKindOther.
const (
	ToolKindShell  = "shell"
	ToolKindRead   = "read"
	ToolKindWrite  = "write"
	ToolKindEdit   = "edit"
	ToolKindSearch = "search"
	ToolKindWeb    = "web"
	ToolKindTask   = "task"
	ToolKindOther  = "other"
)

// ToolKind maps the tool names of the supported CLIs to one category. A driver with a
// name this table does not know still reports "other" rather than guessing.
func ToolKind(tool string) string {
	switch strings.ToLower(tool) {
	case "bash", "shell", "exec_command", "local_shell", "run", "terminal", "command",
		"commandexecution":
		return ToolKindShell
	case "read", "read_file", "notebookread", "readfile":
		return ToolKindRead
	case "write", "write_file", "create", "writefile":
		return ToolKindWrite
	case "edit", "multiedit", "notebookedit", "apply_patch", "patch", "filechange":
		return ToolKindEdit
	case "grep", "glob", "search", "find", "ripgrep":
		return ToolKindSearch
	case "webfetch", "websearch", "web_fetch", "web_search", "fetch", "browse":
		return ToolKindWeb
	case "task", "agent", "spawn_agent", "subagent":
		return ToolKindTask
	}
	return ToolKindOther
}

// ToolUse builds a live tool_use event with the same one-line Summary the transcript
// gets from Trim, and the normalized Kind. Drivers use it so a host does not compute
// either from a CLI's own field names.
func ToolUse(tool, callID string, input json.RawMessage) Event {
	return Event{
		Type: TypeToolUse, Tool: tool, CallID: callID, Input: input,
		Kind: ToolKind(tool), Summary: Summary(tool, input),
	}
}
