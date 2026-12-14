package engine

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	geminiWorkProjectPrefix = "gemini-project-"
	geminiWorkScanLimit     = 32 << 20
)

var geminiWorkUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var geminiWorkMessageHex = regexp.MustCompile(`^[0-9a-f]{32}$`)
var geminiWorkSlug = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)
var geminiWorkPGID = regexp.MustCompile(`\r?\n(?:\r?\n)*Process Group PGID: [0-9]+$`)

func GeminiWorkProject(cwd string) string {
	cwd, err := filepath.EvalSymlinks(cwd)
	if err != nil || !filepath.IsAbs(cwd) {
		return ""
	}
	hash := sha256.Sum256([]byte(cwd))
	return geminiWorkProjectPrefix + hex.EncodeToString(hash[:])
}

func IsGeminiWorkProject(project string) bool {
	hash, ok := strings.CutPrefix(project, geminiWorkProjectPrefix)
	_, err := hex.DecodeString(hash)
	return ok && len(hash) == sha256.Size*2 && err == nil
}

func IsGeminiWorkSession(id string) bool { return geminiWorkUUID.MatchString(id) }

type GeminiWorkEvidence struct {
	SessionID     string
	UserMessageID string
	CallID        string
	ObservedAt    time.Time
	Prompt        string
}

// FindGeminiWorkReceipt reads only recent transcripts for the admitted project.
// The random receipt must identify exactly one successful native shell call.
func FindGeminiWorkReceipt(ctx context.Context, project, receipt string, created time.Time,
	allowedProject func(string) bool, matchOutput func(string) bool,
) (GeminiWorkEvidence, bool) {
	var match GeminiWorkEvidence
	if !IsGeminiWorkProject(project) || receipt == "" {
		return match, false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return match, false
	}
	remaining := int64(geminiWorkScanLimit)
	for _, root := range []string{filepath.Join(home, ".gemini"), filepath.Join(home, ".cache", ".gemini")} {
		dir := geminiWorkChatDir(root, project, allowedProject)
		if dir == "" {
			continue
		}
		entries, ok := geminiWorkChatFiles(dir)
		if !ok {
			return GeminiWorkEvidence{}, false
		}
		for _, entry := range entries {
			if ctx.Err() != nil {
				return GeminiWorkEvidence{}, false
			}
			name := entry.Name()
			if !strings.HasPrefix(name, "session-") || !strings.HasSuffix(name, ".jsonl") {
				continue
			}
			info, err := entry.Info()
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return GeminiWorkEvidence{}, false
			}
			if !info.Mode().IsRegular() || info.ModTime().Before(created.Add(-2*time.Second)) {
				continue
			}
			if info.Size() > remaining {
				return GeminiWorkEvidence{}, false
			}
			data, ok := readGeminiWorkFile(filepath.Join(dir, name), remaining)
			if !ok {
				return GeminiWorkEvidence{}, false
			}
			remaining -= int64(len(data))
			if !bytes.Contains(data, []byte(receipt)) {
				continue
			}
			evidence, count := geminiWorkTranscript(data, strings.TrimPrefix(project, geminiWorkProjectPrefix),
				receipt, created, matchOutput)
			if count > 1 || count == 1 && match.CallID != "" {
				return GeminiWorkEvidence{}, false
			}
			if count == 1 {
				match = evidence
			}
		}
	}
	return match, match.CallID != ""
}

func geminiWorkChatDir(root, project string, allowedProject func(string) bool) string {
	data, ok := readGeminiWorkFile(filepath.Join(root, "projects.json"), 1<<20)
	var registry struct {
		Projects map[string]string
	}
	if !ok || json.Unmarshal(data, &registry) != nil {
		return ""
	}
	for cwd, slug := range registry.Projects {
		if !filepath.IsAbs(cwd) || !geminiWorkSlug.MatchString(slug) || !filepath.IsLocal(slug) {
			continue
		}
		hash := sha256.Sum256([]byte(cwd))
		if geminiWorkProjectPrefix+hex.EncodeToString(hash[:]) != project || !allowedProject(cwd) {
			continue
		}
		base := filepath.Join(root, "tmp", slug)
		owner, ok := readGeminiWorkFile(filepath.Join(base, ".project_root"), 4096)
		dir := filepath.Join(base, "chats")
		actual, err := filepath.EvalSymlinks(dir)
		realRoot, rootErr := filepath.EvalSymlinks(root)
		if ok && strings.TrimSpace(string(owner)) == cwd && err == nil && rootErr == nil &&
			actual == filepath.Join(realRoot, "tmp", slug, "chats") {
			return actual
		}
	}
	return ""
}

func geminiWorkChatFiles(dir string) ([]os.DirEntry, bool) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	entries, err := f.ReadDir(4097)
	return entries, (err == nil || err == io.EOF) && len(entries) <= 4096
}

func readGeminiWorkFile(path string, limit int64) ([]byte, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, false
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	return data, err == nil && int64(len(data)) <= limit
}

type geminiWorkMessage struct {
	ID        string
	Type      string
	Timestamp time.Time
	Content   json.RawMessage
	ToolCalls json.RawMessage
}

type geminiWorkUpdate struct {
	ID        string
	Content   json.RawMessage
	ToolCalls []struct {
		ID     string
		Result json.RawMessage
	}
}

type geminiWorkFileRecord struct {
	geminiWorkMessage
	SessionID   string
	ProjectHash string
	Kind        string
	Rewind      string `json:"$rewindTo"`
	Set         *struct {
		Messages    []geminiWorkMessage
		SessionID   string
		ProjectHash string
		Kind        string
	} `json:"$set"`
	Patch *struct {
		geminiWorkUpdate
		Updates   []geminiWorkUpdate
		RemoveIDs []string
		OrderIDs  []string
	} `json:"$patch"`
}

func geminiWorkTranscript(data []byte, hash, receipt string, created time.Time, matchOutput func(string) bool) (GeminiWorkEvidence, int) {
	var evidence GeminiWorkEvidence
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	if !scanner.Scan() {
		return evidence, 0
	}
	var header geminiWorkFileRecord
	if json.Unmarshal(scanner.Bytes(), &header) != nil || !IsGeminiWorkSession(header.SessionID) ||
		header.ProjectHash != hash || header.Kind != "main" {
		return evidence, 0
	}
	order := []string{}
	messages := map[string]geminiWorkMessage{}
	put := func(msg geminiWorkMessage) {
		if _, found := messages[msg.ID]; !found {
			order = append(order, msg.ID)
		}
		messages[msg.ID] = msg
	}
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var row geminiWorkFileRecord
		if json.Unmarshal(line, &row) != nil {
			return evidence, 0
		}
		switch {
		case row.Rewind != "":
			pos := max(0, slices.Index(order, row.Rewind))
			for _, id := range order[pos:] {
				delete(messages, id)
			}
			order = order[:pos]
		case row.Patch != nil:
			for _, update := range append(row.Patch.Updates, row.Patch.geminiWorkUpdate) {
				msg, found := messages[update.ID]
				if !found {
					continue
				}
				if update.Content != nil {
					msg.Content = update.Content
				}
				// A patched output is no longer evidence of the original receipt.
				if len(update.ToolCalls) != 0 {
					msg.ToolCalls = nil
				}
				messages[msg.ID] = msg
			}
			for _, id := range row.Patch.RemoveIDs {
				delete(messages, id)
			}
			order = slices.DeleteFunc(order, func(id string) bool {
				_, found := messages[id]
				return !found
			})
			if len(row.Patch.OrderIDs) != 0 {
				reordered := make(map[string]bool, len(row.Patch.OrderIDs))
				suffix := make([]string, 0, len(row.Patch.OrderIDs))
				for _, id := range row.Patch.OrderIDs {
					if _, found := messages[id]; found && !reordered[id] {
						suffix = append(suffix, id)
						reordered[id] = true
					}
				}
				order = append(slices.DeleteFunc(order, func(id string) bool { return reordered[id] }), suffix...)
			}
		case row.Set != nil:
			if (row.Set.SessionID != "" && row.Set.SessionID != header.SessionID) ||
				(row.Set.ProjectHash != "" && row.Set.ProjectHash != hash) ||
				(row.Set.Kind != "" && row.Set.Kind != header.Kind) {
				return evidence, 0
			}
			if row.Set.Messages != nil {
				order = order[:0]
				clear(messages)
				for _, msg := range row.Set.Messages {
					put(msg)
				}
			}
		case row.ID != "":
			put(row.geminiWorkMessage)
		}
	}
	if scanner.Err() != nil {
		return evidence, 0
	}
	var prompt geminiWorkMessage
	var promptText string
	found := 0
	for _, id := range order {
		msg := messages[id]
		if msg.Type == "user" {
			if text, user := geminiWorkPrompt(msg.Content); user {
				prompt, promptText = msg, text
			}
			continue
		}
		if msg.Type != "gemini" || promptText == "" ||
			(!geminiWorkUUID.MatchString(prompt.ID) && !geminiWorkMessageHex.MatchString(prompt.ID)) ||
			prompt.Timestamp.IsZero() || !bytes.Contains(msg.ToolCalls, []byte(receipt)) {
			continue
		}
		var calls []geminiWorkToolCall
		if json.Unmarshal(msg.ToolCalls, &calls) != nil {
			return GeminiWorkEvidence{}, 0
		}
		for _, call := range calls {
			if call.Timestamp.Before(created.Add(-2*time.Second)) || call.Timestamp.Before(prompt.Timestamp) ||
				!call.matches(matchOutput) {
				continue
			}
			found++
			evidence = GeminiWorkEvidence{SessionID: header.SessionID, UserMessageID: prompt.ID,
				CallID: call.ID, ObservedAt: call.Timestamp, Prompt: promptText}
		}
	}
	return evidence, found
}

func geminiWorkPrompt(content json.RawMessage) (string, bool) {
	var text string
	if json.Unmarshal(content, &text) != nil {
		var parts []struct {
			Text             string
			FunctionResponse json.RawMessage
		}
		if json.Unmarshal(content, &parts) != nil {
			return "", true
		}
		var result strings.Builder
		for _, part := range parts {
			if part.FunctionResponse != nil {
				return "", false
			}
			result.WriteString(part.Text)
		}
		text = result.String()
	}
	text = strings.TrimSpace(text)
	// Gemini records session and hook context as synthetic user messages.
	return text, !strings.HasPrefix(text, "<session_context>") && !strings.HasPrefix(text, "<hook_context>")
}

type geminiWorkToolCall struct {
	ID        string
	Name      string
	Status    string
	Timestamp time.Time
	Args      struct {
		Command      string
		IsBackground bool `json:"is_background"`
	}
	Result []struct {
		FunctionResponse struct {
			ID       string
			Name     string
			Response struct {
				Output string
				Error  json.RawMessage
			}
		}
	}
}

func (call geminiWorkToolCall) matches(matchOutput func(string) bool) bool {
	const tool = "run_shell_command"
	if call.Name != tool || call.Status != "success" || call.ID == "" || call.Args.IsBackground ||
		!IsWorkReportCommand(Event{Type: TypeToolUse, Kind: ToolKindShell, Command: call.Args.Command}) || len(call.Result) != 1 {
		return false
	}
	result := call.Result[0].FunctionResponse
	if result.ID != call.ID || result.Name != tool || result.Response.Error != nil {
		return false
	}
	output, ok := strings.CutPrefix(result.Response.Output, "Output: ")
	return ok && matchOutput(geminiWorkPGID.ReplaceAllString(strings.TrimSpace(output), ""))
}
