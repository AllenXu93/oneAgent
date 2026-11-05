//go:build darwin || linux

package session

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/engine"
)

// Import limits follow UHP's input_history: a server may cap what it imports, and
// over the cap it imports none of it rather than refusing the task.
const (
	MaxImportMessages = 200
	MaxImportChars    = 32 << 10
)

// ImportSpec is an earlier conversation a new session opens with. It is how a
// conversation continues in another engine: only the conversation (user and
// assistant messages) is copied, and the target CLI receives it as context ahead
// of the task.
type ImportSpec struct {
	From   string
	Events []engine.Event
}

// prepareImport renders the conversation into the prompt and returns the opening
// events. Over the limit it imports nothing and says so in a notice.
func prepareImport(spec ImportSpec, task string) (prompt string, opening []engine.Event, notice string) {
	messages := make([]engine.Event, 0, len(spec.Events))
	chars := 0
	for _, event := range spec.Events {
		if event.Type != engine.TypeUser && event.Type != engine.TypeAssistant || strings.TrimSpace(event.Text) == "" {
			continue
		}
		messages = append(messages, event)
		chars += utf8.RuneCountInString(event.Text)
	}
	if len(messages) == 0 {
		return task, nil, ""
	}
	if len(messages) > MaxImportMessages || chars > MaxImportChars {
		return task, nil, fmt.Sprintf(
			"history from %s was not imported: it exceeds %d messages or %d characters",
			spec.From, MaxImportMessages, MaxImportChars)
	}
	var text strings.Builder
	fmt.Fprintf(&text, "Earlier conversation copied from %s. It ran in another agent CLI; use it as context.\n\n", spec.From)
	for _, event := range messages {
		fmt.Fprintf(&text, "%s: %s\n\n", event.Type, event.Text)
	}
	fmt.Fprintf(&text, "Current task:\n%s", task)

	turnID := newTurnID()
	now := time.Now().UTC()
	opening = make([]engine.Event, 0, len(messages))
	for i, event := range messages {
		opening = append(opening, engine.Event{
			Time: now, Turn: 0, TurnID: turnID, Seq: i + 1,
			Type: event.Type, Text: event.Text, Imported: true,
		})
	}
	return text.String(), opening, ""
}

// writeImported writes the opening events before the worker starts, so they are
// the first thing every reader sees.
func writeImported(root, id string, events []engine.Event) error {
	if len(events) == 0 {
		return nil
	}
	dir, err := sessionDir(root, id)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, "events.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	for _, event := range events {
		data, err := json.Marshal(engine.Trim(event))
		if err != nil {
			f.Close()
			return err
		}
		if _, err = f.Write(append(data, '\n')); err != nil {
			f.Close()
			return err
		}
	}
	return f.Close()
}
