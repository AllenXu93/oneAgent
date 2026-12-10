package handoff

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

const defaultSourceSummaryRunes = 1600

// TaskContextInput holds everything needed to build the dynamic task-group
// context block for a session turn, shared by both gateway push and local
// daemon fallback.
type TaskContextInput struct {
	Tasks         []Task
	Sessions      []store.Session
	Self          store.Ref
	ManagedID     string
	CWD           string
	SourceSummary func(source store.Ref) string
	ReadCommand   func(source store.Ref) string
}

// BuildTaskContext formats a compact, deterministic context block listing all
// peer sessions in the same task group along with a bounded excerpt of the
// source session's latest exchange when available.
func BuildTaskContext(in TaskContextInput) string {
	if len(in.Tasks) == 0 {
		return ""
	}
	byNative := map[store.Ref]store.Session{}
	byManaged := map[[3]string]store.Session{}
	for _, s := range in.Sessions {
		if s.NativeID != "" {
			byNative[s.Ref] = s
		}
		if s.ManagedID != "" {
			byManaged[[3]string{s.Machine, s.Engine, s.ManagedID}] = s
		}
	}

	parents := map[store.Ref]store.Ref{}
	childRefOf := func(task Task) store.Ref {
		if task.Child == nil {
			return store.Ref{}
		}
		if task.Child.NativeID != "" {
			return store.Ref{Machine: task.Machine, Engine: task.Engine, NativeID: task.Child.NativeID}
		}
		if s, ok := byManaged[[3]string{task.Machine, task.Engine, task.Child.ID}]; ok && s.NativeID != "" {
			return s.Ref
		}
		if task.Child.ID != "" {
			return store.Ref{Machine: task.Machine, Engine: task.Engine, NativeID: task.Child.ID}
		}
		return store.Ref{}
	}
	for _, task := range in.Tasks {
		child := childRefOf(task)
		if child.NativeID != "" && child != task.Source {
			parents[child] = task.Source
		}
	}
	rootOf := func(ref store.Ref) store.Ref {
		cur := ref
		for hops := 0; hops < len(parents); hops++ {
			p, ok := parents[cur]
			if !ok {
				break
			}
			cur = p
		}
		return cur
	}

	selfNative := in.Self
	selfManaged := store.Ref{Machine: in.Self.Machine, Engine: in.Self.Engine, NativeID: in.ManagedID}
	var targetRoot store.Ref
	var source store.Ref
	for _, task := range in.Tasks {
		root := rootOf(task.Source)
		child := childRefOf(task)
		if (in.Self.NativeID != "" && child == selfNative) ||
			(in.ManagedID != "" && task.Child != nil && task.Machine == in.Self.Machine && task.Engine == in.Self.Engine && task.Child.ID == in.ManagedID) ||
			(in.ManagedID != "" && child == selfManaged) {
			targetRoot = root
			if task.UseWorkspace && !task.OmitRequirement && task.Source != child {
				source = task.Source
			}
			break
		}
		if in.Self.NativeID != "" && task.Source == selfNative {
			targetRoot = root
		}
	}
	if targetRoot.NativeID == "" {
		return ""
	}

	type peer struct {
		id     string
		cli    string
		model  string
		status string
		title  string
	}
	seen := map[string]bool{}
	var peers []peer
	addRef := func(ref store.Ref, fallbackTitle string) {
		if ref.NativeID == "" {
			return
		}
		if (in.Self.NativeID != "" && ref == selfNative) || (in.ManagedID != "" && ref == selfManaged) {
			return
		}
		id := ref.String()
		if seen[id] {
			return
		}
		seen[id] = true
		p := peer{id: id, cli: ref.Engine, title: fallbackTitle}
		if s, ok := byNative[ref]; ok {
			p.model, p.status = s.Model, s.Status
			if strings.TrimSpace(s.Title) != "" {
				p.title = strings.TrimSpace(s.Title)
			}
		} else if s, ok := byManaged[[3]string{ref.Machine, ref.Engine, ref.NativeID}]; ok {
			if s.NativeID != "" {
				p.id = s.Ref.String()
			}
			p.model, p.status = s.Model, s.Status
			if strings.TrimSpace(s.Title) != "" {
				p.title = strings.TrimSpace(s.Title)
			}
		}
		peers = append(peers, p)
	}

	addRef(targetRoot, "")
	for _, task := range in.Tasks {
		if rootOf(task.Source) != targetRoot {
			continue
		}
		addRef(task.Source, "")
		if child := childRefOf(task); child.NativeID != "" {
			firstLine, _, _ := strings.Cut(strings.TrimSpace(task.Instruction), "\n")
			addRef(child, firstLine)
		}
	}
	if len(peers) == 0 {
		return ""
	}

	var b strings.Builder
	b.WriteString("[oneAgent Task Group]\n")
	b.WriteString("task_root: " + targetRoot.String() + "\n")
	if in.CWD != "" {
		b.WriteString("cwd: " + in.CWD + "\n")
	}
	b.WriteString("peers:\n")
	for _, p := range peers {
		var parts []string
		parts = append(parts, "id="+p.id, "cli="+p.cli)
		if p.model != "" {
			parts = append(parts, "model="+p.model)
		}
		if p.status != "" {
			parts = append(parts, "status="+p.status)
		}
		if p.title != "" {
			title := []rune(p.title)
			if len(title) > 48 {
				p.title = string(title[:48]) + "…"
			}
			parts = append(parts, fmt.Sprintf("title=%q", p.title))
		}
		b.WriteString("- " + strings.Join(parts, " ") + "\n")
	}
	if source.NativeID != "" && in.SourceSummary != nil {
		if summary := strings.TrimSpace(in.SourceSummary(source)); summary != "" {
			b.WriteString("source_summary (" + source.String() + "):\n")
			b.WriteString(summary + "\n")
		}
	}
	readSource := ""
	if source.NativeID != "" && in.ReadCommand != nil {
		readSource = in.ReadCommand(source)
	}
	if readSource != "" {
		fmt.Fprintf(&b, "请先读取来源会话（运行 `%s`），从最近与当前任务相关的对话中找出最新的文档链接、PR/MR 链接和结论，再处理这条消息。", readSource)
	} else {
		b.WriteString("hint: 当用户提到同任务组其他 Agent 的分析、结论或建议时，可用 `oneagent session read --chat <id>` 按需读取对应会话原文。")
	}
	return b.String()
}

// SummarizeTranscript extracts a bounded excerpt of the latest user request
// and final assistant reply from a session's recent events, so linked peers
// immediately receive key context even inside restricted sandboxes.
func SummarizeTranscript(events []engine.Event, maxRunes int) string {
	if len(events) == 0 {
		return ""
	}
	if maxRunes <= 0 {
		maxRunes = defaultSourceSummaryRunes
	}
	var lastUser, lastAssistant string
	lastUserIdx := -1
	for i := len(events) - 1; i >= 0; i-- {
		kind := engine.NormalizeType(events[i].Type)
		if kind == engine.TypeUser {
			text := strings.TrimSpace(engine.StripTaskContext(events[i].Text))
			if text != "" {
				lastUser = text
				lastUserIdx = i
				break
			}
		}
	}
	for i := len(events) - 1; i > lastUserIdx; i-- {
		if engine.NormalizeType(events[i].Type) == engine.TypeAssistant {
			if text := strings.TrimSpace(events[i].Text); text != "" {
				lastAssistant = text
				break
			}
		}
	}
	if lastAssistant == "" {
		for i := len(events) - 1; i >= 0; i-- {
			if engine.NormalizeType(events[i].Type) == engine.TypeAssistant {
				if text := strings.TrimSpace(events[i].Text); text != "" {
					lastAssistant = text
					break
				}
			}
		}
	}
	if lastUser == "" && lastAssistant == "" {
		return ""
	}
	userBudget := maxRunes / 3
	replyBudget := maxRunes - userBudget
	if lastUser == "" {
		replyBudget = maxRunes
	} else if lastAssistant == "" {
		userBudget = maxRunes
	}
	var lines []string
	if lastUser != "" {
		lines = append(lines, "最新提问: "+clipRunes(lastUser, userBudget))
	}
	if lastAssistant != "" {
		lines = append(lines, "最新回复: "+clipRunes(lastAssistant, replyBudget))
	}
	return strings.Join(lines, "\n")
}

// SourceReadCommand returns the local daemon socket command a peer CLI can run
// to read the full recent chat transcript of source on targetMachine.
func SourceReadCommand(source store.Ref, targetMachine string) string {
	const (
		tail        = 120
		stateDirEnv = "ONEAGENT_STATE_DIR"
	)
	var body []byte
	route := "/conversation/read"
	if source.Machine == targetMachine {
		body, _ = json.Marshal(struct {
			ID   string `json:"id"`
			View string `json:"view"`
			Tail int    `json:"tail"`
		}{ID: source.Engine + ":" + source.NativeID, View: "chat", Tail: tail})
	} else {
		route = "/fleet/read"
		body, _ = json.Marshal(map[string]any{
			"key":  "r:" + source.Machine + ":" + source.Engine + ":" + source.NativeID,
			"tail": tail,
		})
	}
	return fmt.Sprintf(`curl -fsS --max-time 20 --unix-socket "$(cat "$%s/socket-root")/daemon.sock" -H 'Content-Type: application/json' --data '%s' http://localhost%s`,
		stateDirEnv, strings.ReplaceAll(string(body), "'", `'\''`), route)
}

func clipRunes(s string, limit int) string {
	s = strings.TrimSpace(s)
	if limit <= 0 || utf8.RuneCountInString(s) <= limit {
		return s
	}
	runes := []rune(s)
	return strings.TrimSpace(string(runes[:limit])) + "…"
}
