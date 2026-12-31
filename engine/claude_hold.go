package engine

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	claudeUsageSource  = "claude.last-assistant-usage"
	claudeWindowSource = "claude.result.modelUsage.contextWindow"
)

type claudeModelUsage struct {
	Window    int    `json:"contextWindow"`
	Canonical string `json:"canonicalModel"`
}

// claudeContextWindow finds the model's window. The usage key can carry a provider
// prefix or a variant suffix the request did not, and a gateway can rewrite the model
// between the request and the assistant message, so the request's ID is tried first.
func claudeContextWindow(usage map[string]claudeModelUsage, models ...string) int {
	for _, model := range models {
		if model == "" {
			continue
		}
		if u, ok := usage[model]; ok && u.Window > 0 {
			return u.Window
		}
		for _, u := range usage {
			if u.Canonical == model && u.Window > 0 {
				return u.Window
			}
		}
	}
	// Last resort: compare only the short name, without a provider prefix or a
	// [variant] suffix on either side.
	for _, model := range models {
		base := claudeModelBase(model)
		if base == "" {
			continue
		}
		for _, key := range slices.Sorted(maps.Keys(usage)) {
			u := usage[key]
			if (claudeModelBase(key) == base || claudeModelBase(u.Canonical) == base) && u.Window > 0 {
				return u.Window
			}
		}
	}
	// modelUsage lists every model the turn used; a single entry is the turn's model.
	if len(usage) == 1 {
		for _, u := range usage {
			if u.Window > 0 {
				return u.Window
			}
		}
	}
	return 0
}

// claudeModelBase strips a provider prefix and a variant suffix from a model ID.
func claudeModelBase(model string) string {
	if i := strings.LastIndexByte(model, '/'); i >= 0 {
		model = model[i+1:]
	}
	if i := strings.IndexByte(model, '['); i >= 0 {
		model = model[:i]
	}
	return model
}

// claudeHeld follows a held Claude turn and its compaction. A successful write to stdin
// is not acceptance: the native start, the manual boundary and the matching
// local-command result are required together.
type claudeHeld struct {
	suggestion chan string
	input      *claudeInput
	proc       *proc
	closeFn    func()

	mu                                                                               sync.Mutex
	thread                                                                           string
	usage                                                                            ContextUsage
	model, requestModel, mainResult                                                  string
	index                                                                            int
	initialized, unsafe, steered, armed, started, statusDone, boundaryDone, terminal bool
	openTools, seen                                                                  map[string]bool
	observed                                                                         time.Time
	boundaryID, failure                                                              string
	outcome                                                                          CompactOutcome
	changed                                                                          chan struct{}
}

func newClaudeHeld(thread string) *claudeHeld {
	return &claudeHeld{
		thread: thread, openTools: map[string]bool{}, seen: map[string]bool{}, changed: make(chan struct{}, 1),
		usage: ContextUsage{Source: claudeUsageSource, WindowSource: claudeWindowSource},
	}
}

func (c *claudeHeld) wake() {
	select {
	case c.changed <- struct{}{}:
	default:
	}
}

func (c *claudeHeld) markSteered() {
	c.mu.Lock()
	c.steered = true
	c.mu.Unlock()
}

func (c *claudeHeld) observe(raw []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var e struct {
		Type           string  `json:"type"`
		Suggestion     string  `json:"suggestion"`
		Subtype        string  `json:"subtype"`
		Model          string  `json:"model"`
		Session        string  `json:"session_id"`
		Parent         *string `json:"parent_tool_use_id"`
		UUID           string  `json:"uuid"`
		Status         *string `json:"status"`
		CompactResult  string  `json:"compact_result"`
		IsError        bool    `json:"is_error"`
		TerminalReason string  `json:"terminal_reason"`
		Stop           string  `json:"stop_reason"`
		LocalCommand   string  `json:"local_command"`
		Index          *int    `json:"result_index"`
		Queued         *int    `json:"queued_turn_count"`
		Compact        struct {
			Trigger string `json:"trigger"`
			Pre     int    `json:"pre_tokens"`
		} `json:"compact_metadata"`
		Subagents struct {
			Started int `json:"started_in_background"`
		} `json:"subagent_stats"`
		ModelUsage map[string]claudeModelUsage `json:"modelUsage"`
		Message    struct {
			Model string `json:"model"`
			Usage struct {
				Input  int `json:"input_tokens"`
				Output int `json:"output_tokens"`
				Read   int `json:"cache_read_input_tokens"`
				Write  int `json:"cache_creation_input_tokens"`
			} `json:"usage"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return
	}
	if e.Parent != nil && *e.Parent != "" {
		// A foreground subagent is covered by its parent's open tool call.
		if c.armed {
			c.failure = "child-activity-during-maintenance"
			c.wake()
		}
		return
	}
	if c.thread == "" && e.Type == "system" {
		c.thread = e.Session
	}
	if e.Session != c.thread {
		if e.Type == "system" || e.Type == "result" || e.Type == "assistant" {
			c.unsafe = true
			if c.armed {
				c.failure = "wrong-native-session"
				c.wake()
			}
		}
		return
	}
	if e.Type == "prompt_suggestion" && c.suggestion != nil {
		select {
		case c.suggestion <- e.Suggestion:
		default:
		}
		return
	}
	duplicate := e.UUID != "" && c.seen[e.UUID]
	if e.UUID != "" {
		c.seen[e.UUID] = true
	}
	if c.armed {
		defer c.wake()
		if duplicate {
			c.failure = "old-or-duplicate-native-event"
			return
		}
		switch {
		case e.Type == "system" && e.Subtype == "status" && e.Status != nil && *e.Status == "compacting":
			if c.started {
				c.failure = "duplicate-compact-start"
			}
			c.started = true
			c.outcome.ItemStartedAt = time.Now().UTC()
		case e.Type == "system" && e.Subtype == "status" && e.CompactResult != "":
			if !c.started || e.CompactResult != "success" {
				c.failure = "compact-status-not-success"
			}
			c.statusDone = e.CompactResult == "success"
		case e.Type == "system" && e.Subtype == "compact_boundary":
			if !c.started || c.boundaryDone || e.Compact.Trigger != "manual" || e.Compact.Pre <= 0 {
				c.failure = "unmatched-compact-boundary"
				return
			}
			c.boundaryDone = true
			c.boundaryID = e.UUID
			c.outcome.ItemCompletedAt = time.Now().UTC()
		case e.Type == "result":
			if !c.started || !c.statusDone || !c.boundaryDone || e.LocalCommand != "compact" || e.Subtype != "success" || e.IsError || (e.TerminalReason != "" && e.TerminalReason != "completed") || e.Index == nil || *e.Index != c.index+1 || e.Queued == nil || *e.Queued != 0 || e.Subagents.Started > 0 {
				c.failure = "compact-terminal-unconfirmed"
				return
			}
			c.terminal = true
			c.outcome.TurnCompletedAt = time.Now().UTC()
			c.outcome.TurnStatus = "completed"
		case e.Type == "assistant", e.Subtype == "task_started", e.Subtype == "task_progress":
			c.failure = "activity-during-maintenance"
		}
		return
	}
	if duplicate {
		return
	}
	switch e.Type {
	case "system":
		if e.Subtype == "init" {
			c.initialized = true
			// The request's model ID, before a gateway rewrites it for the API.
			if e.Model != "" {
				c.requestModel = e.Model
			}
		}
		if e.Subtype == "compact_boundary" {
			c.observed = time.Now().UTC()
			c.usage.Tokens = 0
		}
	case "assistant":
		c.model = e.Message.Model
		u := e.Message.Usage
		c.usage.Tokens = 0
		if u.Input > 0 && u.Output >= 0 && u.Read >= 0 && u.Write >= 0 {
			c.usage.Tokens = u.Input + u.Output + u.Read + u.Write
			c.usage.At = time.Now().UTC()
		}
		var blocks []struct {
			Type  string `json:"type"`
			ID    string `json:"id"`
			Input struct {
				Background bool `json:"run_in_background"`
			} `json:"input"`
		}
		_ = json.Unmarshal(e.Message.Content, &blocks)
		for _, b := range blocks {
			if b.Type == "tool_use" {
				c.openTools[b.ID] = true
				if b.ID == "" || b.Input.Background {
					c.unsafe = true
				}
			}
		}
	case "user":
		var blocks []struct {
			Type   string `json:"type"`
			ToolID string `json:"tool_use_id"`
		}
		_ = json.Unmarshal(e.Message.Content, &blocks) // a person's message is a string
		for _, b := range blocks {
			if b.Type == "tool_result" {
				delete(c.openTools, b.ToolID)
			}
		}
		if strings.Contains(string(raw), "running in background") {
			c.unsafe = true
		}
	case "result":
		c.mainResult = e.UUID
		c.usage.Window = claudeContextWindow(e.ModelUsage, c.requestModel, c.model)
		if e.Index != nil {
			c.index = *e.Index
		} else {
			c.unsafe = true
		}
		if e.Subtype != "success" || e.IsError || e.TerminalReason != "completed" || e.Stop != "end_turn" || e.Queued == nil || *e.Queued != 0 || e.Subagents.Started > 0 {
			c.unsafe = true
		}
	}
}

func (c *claudeHeld) Boundary(context.Context) (Boundary, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return Boundary{
		Session: c.thread, Turn: c.mainResult, Usage: c.usage, Steered: c.steered, CompactedAt: c.observed,
		Busy: c.unsafe || !c.initialized || len(c.openTools) > 0,
	}, nil
}

func (c *claudeHeld) Compact(ctx context.Context, accepted func() error) CompactOutcome {
	c.mu.Lock()
	c.armed = true
	c.mu.Unlock()
	reason := ""
	if ctx.Err() != nil || c.input.write(ctx, "/compact") != nil {
		reason = "send-error-or-cancelled"
	}
	for reason == "" {
		c.mu.Lock()
		failed, terminal := c.failure, c.terminal
		c.mu.Unlock()
		if failed != "" {
			reason = failed
			break
		}
		if terminal {
			break
		}
		select {
		case <-ctx.Done():
			reason = "timeout-or-cancelled"
		case <-c.proc.done:
			reason = "claude-disconnected"
		case <-c.changed:
		}
	}
	c.mu.Lock()
	if c.failure != "" {
		reason = c.failure
	}
	if ctx.Err() != nil {
		reason = "timeout-or-cancelled"
	}
	outcome := c.outcome
	outcome.ItemID = c.boundaryID
	c.mu.Unlock()
	if reason == "" && accepted() != nil {
		reason = "accepted-journal-failed"
	}
	outcome.Failure = reason
	return outcome
}

func (c *claudeHeld) Close() { c.closeFn() }
