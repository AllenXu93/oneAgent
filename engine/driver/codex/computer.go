package codex

import (
	"encoding/json"
	"strings"
)

// BrowserCompletion only consumes a standalone assistant directive. A quoted
// example, a malformed attribute or surrounding prose belongs to the message.
func BrowserCompletion(text string) (string, bool) {
	attr, ok := strings.CutPrefix(strings.TrimSpace(text), "::browser-complete{")
	if !ok {
		return "", false
	}
	attr, ok = strings.CutSuffix(attr, "}")
	if !ok {
		return "", false
	}
	value, ok := strings.CutPrefix(strings.TrimSpace(attr), "title=")
	var title string
	if !ok || json.Unmarshal([]byte(value), &title) != nil || strings.ContainsAny(title, "\r\n") {
		return "", false
	}
	title = strings.TrimSpace(title)
	return title, title != ""
}

// ComputerActivity uses the user-facing title, never the JavaScript source.
func ComputerActivity(namespace, name string, input json.RawMessage) (string, bool) {
	switch {
	case (namespace == "mcp__cua_repl" || namespace == "cua_repl") && (name == "js" || name == "js_reset"):
	case name == "mcp__cua_repl__js" || name == "mcp__cua_repl__js_reset":
	default:
		return "", false
	}
	var args struct{ Title string }
	if json.Unmarshal(input, &args) == nil {
		if title := strings.TrimSpace(args.Title); title != "" {
			return title, true
		}
	}
	return "电脑操作", true
}
