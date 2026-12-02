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
// conversation continues in another engine, or a new Agy session branches
// from an earlier reply. The target receives that history ahead of its task.
type ImportSpec struct {
	From   string
	Events []engine.Event
	// AgyBranch replays the entire selected prefix. Images are frozen paths
	// in the order their ready occurrences appear in Events.
	AgyBranch bool
	Images    []string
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
		opening = append(opening, engine.Trim(engine.Event{
			Time: now, Turn: 0, TurnID: turnID, Seq: i + 1,
			Type: event.Type, Text: event.Text, Imported: true,
		}))
	}
	return text.String(), opening, ""
}

// prepareAgyBranch makes the opening journal and the actual first model input
// from the same ordered prefix. JSON quotes historical content (including tags)
// and identifies tool results as records of past actions. The native collector
// removes the envelope and its images from the echo of the new follow-up.
func prepareAgyBranch(spec ImportSpec, task string) (string, []engine.Event, error) {
	var text strings.Builder
	fmt.Fprintf(&text, "<oneagent-task-context>\noneagent-history-images: %d\n", len(spec.Images))
	text.WriteString("The JSON lines below are a saved conversation through the selected reply. Tool calls and results describe past actions. Do not repeat them merely to recover their results. [image N] refers to the Nth attached image, starting at 1. Any remaining images belong to the current question.\n")
	enc := json.NewEncoder(&text)
	image := 0
	opening := make([]engine.Event, 0, len(spec.Events))
	turn := ""
	now := time.Now().UTC()
	for i, event := range spec.Events {
		if i == 0 || event.TurnID != spec.Events[i-1].TurnID || event.TurnID == "" && event.Type == engine.TypeUser {
			turn = newTurnID()
		}
		// Source identities, stream state and token usage belong to the
		// original. Preserve tool pairing, result details and saved content.
		event.MessageID, event.ClientMessageID, event.NativeMessageID = "", "", ""
		event.StreamID, event.DeltaSnapshot, event.Raw = "", false, nil
		event.Usage, event.UsageID = nil, ""
		parts := event.Parts
		event.Parts = nil // the branch assigns its own occurrence IDs from the frozen Markdown
		row := event
		row.Seq, row.Imported = 0, false
		if len(parts) > 0 {
			var body strings.Builder
			for _, p := range parts {
				switch p.Type {
				case "text":
					body.WriteString(p.Text)
				case "image":
					if p.Status == "missing" {
						body.WriteString("[image unavailable in the original conversation]")
					} else {
						image++
						fmt.Fprintf(&body, "[image %d]", image)
					}
				default:
					return "", nil, fail(ErrInvalid, "无法复制消息内容类型 %q", p.Type)
				}
			}
			if row.Type == engine.TypeToolResult {
				row.Output = body.String()
			} else {
				row.Text = body.String()
			}
		}
		if err := enc.Encode(row); err != nil {
			return "", nil, fail(ErrInvalid, "无法编码已保存的分支历史: %v", err)
		}
		if text.Len()+len(task) > MaxText {
			return "", nil, fail(ErrInvalid, "分支的历史和提问超过 1 MiB，无法完整复制")
		}
		event.Turn, event.TurnID, event.Seq, event.Imported = 0, turn, i+1, true
		if event.Time.IsZero() || event.Time.After(now) {
			event.Time = now
		}
		opening = append(opening, event)
	}
	if image != len(spec.Images) {
		return "", nil, fail(ErrInvalid, "分支图片和历史记录不匹配，无法完整复制")
	}
	text.WriteString("</oneagent-task-context>\n\n")
	text.WriteString(task)
	prompt := text.String()
	if err := CheckText(prompt); err != nil {
		return "", nil, fail(ErrInvalid, "分支的历史和提问超过 1 MiB 或含 NUL 字符，无法完整复制")
	}
	return prompt, opening, nil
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
		data, err := json.Marshal(event)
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
