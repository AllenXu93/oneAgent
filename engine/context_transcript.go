package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/klauspost/compress/zstd"
)

// ContextText is the estimated text retained at the last usage event.
// Inline images and encrypted reasoning are intentionally excluded.
type ContextText struct {
	User, Assistant, Developer, Arguments, Output int64
}

type codexContextItem struct {
	Type, Role string
	Tools      []struct {
		Name  string
		Tools []struct{ Name string }
	}
	Input, Arguments, Content, Output json.RawMessage
}

func (t *ContextText) add(item codexContextItem) {
	count := func(raw json.RawMessage) int64 {
		if len(raw) == 0 {
			return 0
		}
		if raw[0] == '"' {
			var text string
			if json.Unmarshal(raw, &text) == nil {
				return TextTokens(text)
			}
		}
		var parts []struct{ Text string }
		if json.Unmarshal(raw, &parts) != nil {
			return 0
		}
		var n int64
		for _, p := range parts {
			n += TextTokens(p.Text)
		}
		return n
	}
	switch item.Type {
	case "message":
		switch item.Role {
		case "user":
			t.User += count(item.Content)
		case "assistant":
			t.Assistant += count(item.Content)
		case "developer", "system":
			t.Developer += count(item.Content)
		}
	case "function_call", "custom_tool_call":
		t.Arguments += count(item.Input) + count(item.Arguments)
	case "function_call_output", "custom_tool_call_output":
		t.Output += count(item.Output)
	}
}

type ContextPart struct {
	Name   string
	Tokens int64
}

type AgyContextParts struct {
	SystemPrompt, Tools, Rules, MCP, Skills, Agents []ContextPart
}

// ContextInventory contains only names and counters. Prompt text, full file
// paths, server configuration and tool schemas never leave the reader.
type ContextInventory struct {
	MCPTools, MCPCalls                                                           []string
	Text                                                                         ContextText
	CompactedAt                                                                  time.Time
	Sample                                                                       ContextSnapshot
	At                                                                           time.Time
	WindowHint                                                                   bool
	Skills, MCP, SystemTools, Agents                                             []string
	SkillTokens, MCPText, SystemPrompt, Instructions, ToolDefinitions, AgentText int64
	SkillMeasured                                                                bool
	AgyParts                                                                     AgyContextParts
}

// TranscriptContext follows one local native log independently of the billing
// ledger. Refresh is called serially, off the GUI thread. A fresh reader is
// created on session changes.
type TranscriptContext struct {
	text               ContextText
	path               string
	worktree           string
	file               os.FileInfo
	wal                os.FileInfo
	pos                int64
	data               ContextInventory
	skills             map[string]map[string]string
	usage              map[string]int64
	tools, servers     map[string]int64
	calls, definitions map[string]bool
	hint               int64
}

func (r *TranscriptContext) Refresh(ctx context.Context, id, native string) ContextInventory {
	if (id != "codex" && id != "claude" && id != "agy") || native == "" || strings.ContainsAny(native, "/\\*?[]") {
		return ContextInventory{}
	}
	driver, err := Lookup(id)
	if err != nil {
		return ContextInventory{}
	}
	if id == "agy" {
		return r.refreshAgy(ctx, driver.Sessions().DefaultRoot(), native)
	}
	root, err := os.OpenRoot(driver.Sessions().DefaultRoot())
	if err != nil {
		return r.data
	}
	defer root.Close()
	if r.path == "" {
		patterns := []string{"projects/*/" + native + ".jsonl"}
		if id == "codex" {
			patterns = []string{"sessions/*/*/*/*" + native + ".jsonl", "archived_sessions/*" + native + ".jsonl", "sessions/*/*/*/*" + native + ".jsonl.zst", "archived_sessions/*" + native + ".jsonl.zst"}
		}
		for _, pattern := range patterns {
			paths, _ := fs.Glob(root.FS(), pattern)
			if len(paths) == 1 {
				r.path = paths[0]
				break
			}
		}
		if r.path == "" {
			return r.data
		}
	}
	f, err := root.OpenFile(r.path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		r.path = ""
		return r.data
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || !stat.Mode().IsRegular() {
		return r.data
	}
	same := r.file != nil && os.SameFile(stat, r.file)
	if same && stat.Size() == r.file.Size() && stat.ModTime() == r.file.ModTime() {
		return r.data
	}
	compressed := strings.HasSuffix(r.path, ".zst")
	if !same || compressed || stat.Size() <= r.file.Size() {
		*r = TranscriptContext{path: r.path}
	}
	var input io.Reader = f
	if compressed {
		dec, err := zstd.NewReader(f, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(128<<20))
		if err != nil {
			return r.data
		}
		defer dec.Close()
		input = dec
	} else if _, err := f.Seek(r.pos, io.SeekStart); err != nil {
		return r.data
	}
	reader := bufio.NewReaderSize(input, 128<<10)
	var line []byte
	var size int64
	for ctx.Err() == nil {
		fragment, err := reader.ReadSlice('\n')
		size += int64(len(fragment))
		if size <= 8<<20 {
			line = append(line, fragment...)
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			if err == io.EOF {
				r.file = stat
			}
			break
		}
		if size <= 8<<20 {
			if id == "codex" {
				r.codex(line)
			} else {
				r.claude(line)
			}
		}
		r.pos += size
		size = 0
		line = line[:0]
	}
	return r.inventory()
}

func (r *TranscriptContext) inventory() ContextInventory {
	r.data.MCPCalls = slices.Sorted(maps.Keys(r.calls))
	r.data.MCPTools = slices.Sorted(maps.Keys(r.definitions))
	if r.skills != nil {
		names := map[string]bool{}
		var count int64
		for key, entries := range r.skills {
			count += r.usage[key]
			for _, name := range entries {
				names[name] = true
			}
		}
		r.data.Skills = slices.Sorted(maps.Keys(names))
		r.data.SkillTokens = count
		r.data.SkillMeasured = count > 0
	}
	if r.tools != nil || r.servers != nil {
		mcp := map[string]int64{}
		ordinary := map[string]bool{}
		r.data.ToolDefinitions = 0
		for name, n := range r.tools {
			if strings.HasPrefix(name, "mcp__") {
				mcp[name] = n
			} else {
				ordinary[name] = true
				r.data.ToolDefinitions += n
			}
		}
		r.data.MCPText = 0
		for _, n := range mcp {
			r.data.MCPText += n
		}
		for name, n := range r.servers {
			r.data.MCPText += n
			mcp[name] = n
		}
		r.data.MCP = slices.Sorted(maps.Keys(mcp))
		r.data.SystemTools = slices.Sorted(maps.Keys(ordinary))
	}
	return r.data
}

// TextTokens estimates text only, with four ASCII characters or one
// non-ASCII character per token.
func TextTokens(text string) int64 {
	var units int64
	for _, r := range text {
		if r < 128 {
			units++
		} else {
			units += 4
		}
	}
	return (units + 3) / 4
}

// AttachedWorktree returns the last successful local Codex attachment.
// Callers must verify membership in the session repository before using it.
func (r *TranscriptContext) AttachedWorktree() string { return r.worktree }

func (r *TranscriptContext) codexTools(item codexContextItem) {
	if item.Type != "additional_tools" {
		return
	}
	if r.definitions == nil {
		r.definitions = map[string]bool{}
	}
	for _, ns := range item.Tools {
		if !strings.HasPrefix(ns.Name, "mcp__") {
			continue
		}
		for _, tool := range ns.Tools {
			if tool.Name != "" {
				r.definitions[ns.Name+"__"+tool.Name] = true
			}
		}
	}
}

func (r *TranscriptContext) codex(line []byte) {
	prefix := line[:min(220, len(line))]
	if bytes.Contains(prefix, []byte(`"response_item"`)) {
		var row struct {
			Type    string
			Payload codexContextItem
		}
		if json.Unmarshal(line, &row) == nil && row.Type == "response_item" {
			r.text.add(row.Payload)
			r.codexTools(row.Payload)
		}
		return
	}
	if !bytes.Contains(prefix, []byte(`"event_msg"`)) && !bytes.Contains(prefix, []byte(`"world_state"`)) && !bytes.Contains(prefix, []byte(`"compacted"`)) {
		return
	}
	var row struct {
		Type      string
		Timestamp time.Time
		Payload   struct {
			Type    string
			History []codexContextItem `json:"replacement_history"`
			Item    struct {
				Type, Server, EnvironmentID, Tool, Status string
				Arguments                                 struct{ Path string }
				Result                                    *struct{ IsError bool }
			}
			Info *struct {
				Window int64               `json:"model_context_window"`
				Last   *codexUsageSnapshot `json:"last_token_usage"`
			}
			Full  bool
			State map[string]json.RawMessage
		}
	}
	if json.Unmarshal(line, &row) != nil {
		return
	}
	p := row.Payload
	switch row.Type {
	case "compacted":
		r.text, r.data.Text = ContextText{}, ContextText{}
		for _, item := range p.History {
			r.text.add(item)
			r.codexTools(item)
		}
		r.data.CompactedAt = row.Timestamp
		r.data.Sample.Tokens = 0
		r.data.At = row.Timestamp
	case "event_msg":
		if i := p.Item; p.Type == "item_completed" && i.Type == "McpToolCall" && i.Server != "" && i.Tool != "" {
			if r.calls == nil {
				r.calls = map[string]bool{}
			}
			name := i.Tool
			if !strings.HasPrefix(name, "mcp__") {
				name = "mcp__" + i.Server + "__" + name
			}
			r.calls[name] = true
		}
		if i := p.Item; p.Type == "item_completed" && i.Type == "McpToolCall" &&
			i.Server == "codex_app" && i.EnvironmentID == "local" && i.Tool == "attach_worktree" &&
			i.Status == "completed" && i.Result != nil && !i.Result.IsError && filepath.IsAbs(i.Arguments.Path) {
			r.worktree = filepath.Clean(i.Arguments.Path)
		}
		if p.Type != "token_count" || p.Info == nil || p.Info.Last == nil {
			return
		}
		n := p.Info.Last.usage("").ContextTokens()
		if n > 0 {
			r.data.Text = r.text
			r.data.Sample = ContextSnapshot{Tokens: n, Window: max(0, p.Info.Window)}
			r.data.At = row.Timestamp
		}
	case "world_state":
		if p.Full || r.skills == nil {
			r.skills = map[string]map[string]string{}
			r.usage = map[string]int64{}
			r.tools = map[string]int64{}
		}
		for _, kind := range []string{"host_skills", "cloud_skills", "skills"} {
			raw, ok := p.State[kind]
			if !ok {
				continue
			}
			var inventory struct {
				Usage   *struct{ Tokens int64 }
				Entries map[string]*struct{ Shown *bool }
			}
			if json.Unmarshal(raw, &inventory) != nil {
				continue
			}
			if inventory.Usage != nil {
				r.usage[kind] = max(0, inventory.Usage.Tokens)
			}
			if r.skills[kind] == nil {
				r.skills[kind] = map[string]string{}
			}
			for id, item := range inventory.Entries {
				if item == nil || item.Shown != nil && !*item.Shown {
					delete(r.skills[kind], id)
					continue
				}
				var parts []string
				name := id
				if json.Unmarshal([]byte(id), &parts) == nil && len(parts) > 0 {
					name = parts[len(parts)-1]
				}
				if strings.EqualFold(filepath.Base(name), "SKILL.md") {
					name = filepath.Dir(name)
				}
				r.skills[kind][id] = filepath.Base(name)
			}
		}
		var tools map[string]*string
		if json.Unmarshal(p.State["tools"], &tools) == nil {
			for name, desc := range tools {
				if desc == nil {
					delete(r.tools, name)
				} else {
					r.tools[name] = TextTokens(name + " " + *desc)
				}
			}
		}
	}
}

func (r *TranscriptContext) claude(line []byte) {
	if !bytes.Contains(line, []byte(`"attachment"`)) && !bytes.Contains(line, []byte(`"usage"`)) && !bytes.Contains(line, []byte(`"compact_boundary"`)) {
		return
	}
	var row struct {
		Type, Subtype string
		IsSidechain   bool
		Timestamp     time.Time
		Message       struct {
			Model string
			Usage struct {
				Input  int64 `json:"input_tokens"`
				Read   int64 `json:"cache_read_input_tokens"`
				Write  int64 `json:"cache_creation_input_tokens"`
				Output int64 `json:"output_tokens"`
			}
		}
		Attachment struct {
			Type                                                                                             string
			Identity                                                                                         struct{ ModelID string }
			Content                                                                                          json.RawMessage
			Names, AddedNames, RemovedNames, AddedLines, AddedBlocks, AddedTypes, RemovedTypes, SystemPrompt []string
			Files                                                                                            []struct{ Content string }
			Tools, Entries                                                                                   []json.RawMessage
			IsInitial                                                                                        bool
		}
	}
	if json.Unmarshal(line, &row) != nil || row.IsSidechain {
		return
	}
	if row.Type == "system" && row.Subtype == "compact_boundary" {
		r.data.CompactedAt = row.Timestamp
		r.data.Sample.Tokens = 0
		r.data.At = row.Timestamp
		return
	}
	if row.Type == "assistant" {
		u := row.Message.Usage
		tokens := TokenUsage{Input: u.Input, Output: u.Output, CacheRead: u.Read, CacheWrite: u.Write}.ContextTokens()
		if tokens > 0 {
			r.data.Sample = ContextSnapshot{Model: row.Message.Model, Tokens: tokens, Window: r.hint}
			r.data.WindowHint = r.hint > 0
			r.data.At = row.Timestamp
		}
		return
	}
	if row.Type != "attachment" {
		return
	}
	a := row.Attachment
	switch a.Type {
	case "model":
		r.hint = 0
		if strings.HasSuffix(strings.ToLower(a.Identity.ModelID), "[1m]") {
			r.hint = 1_000_000
		}
	case "skill_listing":
		var content string
		if json.Unmarshal(a.Content, &content) != nil {
			return
		}
		if a.IsInitial {
			r.data.Skills = nil
			r.data.SkillTokens = 0
		}
		r.data.Skills = append(slices.Clone(r.data.Skills), a.Names...)
		r.data.SkillTokens += TextTokens(content)
	case "instructions":
		r.data.Instructions = 0
		for _, f := range a.Files {
			r.data.Instructions += TextTokens(f.Content)
		}
	case "agent_listing_delta":
		if a.IsInitial {
			r.data.Agents = nil
			r.data.AgentText = 0
		}
		names := slices.Clone(r.data.Agents)
		for _, name := range a.RemovedTypes {
			names = slices.DeleteFunc(names, func(n string) bool { return n == name })
		}
		r.data.Agents = append(names, a.AddedTypes...)
		r.data.AgentText += TextTokens(strings.Join(a.AddedLines, "\n"))
	case "mcp_instructions_delta":
		if r.servers == nil {
			r.servers = map[string]int64{}
		}
		for _, name := range a.RemovedNames {
			delete(r.servers, name)
		}
		for i, name := range a.AddedNames {
			if i < len(a.AddedBlocks) {
				r.servers[name] = TextTokens(a.AddedBlocks[i])
			}
		}
	case "deferred_tools_delta":
		if r.tools == nil {
			r.tools = map[string]int64{}
		}
		for _, name := range a.RemovedNames {
			delete(r.tools, name)
		}
		for i, name := range a.AddedNames {
			if i < len(a.AddedLines) {
				r.tools[name] = TextTokens(a.AddedLines[i])
			}
		}
	case "prompt_snapshot", "deferred_tools_record":
		if a.SystemPrompt != nil {
			r.data.SystemPrompt = TextTokens(strings.Join(a.SystemPrompt, "\n"))
		}
		if r.tools == nil {
			r.tools = map[string]int64{}
		}
		for _, raw := range append(a.Tools, a.Entries...) {
			var tool struct{ Name string }
			if json.Unmarshal(raw, &tool) == nil && tool.Name != "" {
				r.tools[tool.Name] = TextTokens(string(raw))
			}
		}
	}
}
