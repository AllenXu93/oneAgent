package codex

import (
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

// The last field is literal Markdown. It can contain unescaped '<' and '&',
// so consume the known frame without parsing or rewriting the Markdown.
func heartbeat(text, field, body string) (id, value, content string, ok bool) {
	s, ok := strings.CutPrefix(strings.TrimSpace(text), "<heartbeat>")
	if !ok {
		return
	}
	s, ok = strings.CutSuffix(s, "</heartbeat>")
	if !ok {
		return
	}
	take := func(tag string) (string, bool) {
		rest, found := strings.CutPrefix(strings.TrimSpace(s), "<"+tag+">")
		if !found {
			return "", false
		}
		v, tail, closed := strings.Cut(rest, "</"+tag+">")
		s = tail
		return strings.TrimSpace(v), closed && strings.TrimSpace(v) != ""
	}
	if id, ok = take("automation_id"); !ok || strings.ContainsAny(id, "<>\r\n") {
		return "", "", "", false
	}
	if value, ok = take(field); !ok {
		return
	}
	content, ok = take(body)
	ok = ok && strings.TrimSpace(s) == ""
	return
}

func ScheduledPrompt(text string) (id, prompt string, ok bool) {
	id, _, prompt, ok = heartbeat(text, "current_time_iso", "instructions")
	return
}

func ScheduledReply(text string) (id, message string, quiet, ok bool) {
	id, decision, message, ok := heartbeat(text, "decision", "message")
	// Codex can append a notification on its own line after a full report.
	// Prefer that report over its summary, without splitting literal Markdown
	// inside an otherwise complete standalone notification.
	if !ok {
		if i := strings.LastIndex(text, "\n<heartbeat>"); i >= 0 {
			id, decision, _, ok = heartbeat(text[i+1:], "decision", "message")
			message = strings.TrimRight(text[:i], " \t\r\n")
		}
	}
	return id, message, decision == "DONT_NOTIFY", ok && (decision == "DONT_NOTIFY" || decision == "NOTIFY")
}

// AutomationName reads only the display name for the recorded thread. A task
// can be renamed or removed, so its original instructions always come from the run.
func AutomationName(home, thread, id string) string {
	if home == "" || thread == "" || !filepath.IsLocal(id) || filepath.Base(id) != id || id == "." {
		return id
	}
	root, err := os.OpenRoot(filepath.Join(home, "automations"))
	if err != nil {
		return id
	}
	defer root.Close()
	f, err := root.Open(filepath.Join(id, "automation.toml"))
	if err != nil {
		return id
	}
	defer f.Close()
	var task struct {
		ID     string `toml:"id"`
		Name   string `toml:"name"`
		Thread string `toml:"target_thread_id"`
	}
	if _, err := toml.NewDecoder(io.LimitReader(f, 1<<20)).Decode(&task); err != nil ||
		task.ID != id || task.Thread != thread || strings.TrimSpace(task.Name) == "" {
		return id
	}
	return strings.TrimSpace(task.Name)
}
