package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
)

// piRPCState is the part of pi's get_state a held turn checks.
type piRPCState struct {
	SessionID    string `json:"sessionId"`
	SessionFile  string `json:"sessionFile"`
	IsStreaming  *bool  `json:"isStreaming"`
	IsCompacting *bool  `json:"isCompacting"`
	Pending      *int   `json:"pendingMessageCount"`
	Model        struct {
		ID            string `json:"id"`
		Provider      string `json:"provider"`
		ContextWindow int    `json:"contextWindow"`
	} `json:"model"`
}

func (s piRPCState) idle(id, model string) bool {
	return s.SessionID == id && s.Model.ID == model && s.IsStreaming != nil && !*s.IsStreaming && s.IsCompacting != nil && !*s.IsCompacting && s.Pending != nil && *s.Pending == 0
}

// piHeld follows a held pi turn and its compaction. A compaction counts once the events,
// the response and a newly appended session entry all agree.
type piHeld struct {
	rpc     *rpcConn
	closeFn func()

	mu                             sync.Mutex
	thread, model                  string
	usage                          ContextUsage
	openTools                      map[string]bool
	steered, armed, started, ended bool
	nativeOpen                     bool
	observed                       time.Time
	result                         json.RawMessage
	failure                        string
	outcome                        CompactOutcome
	before                         piRPCState // the connection when Boundary was read
	leaf                           string
}

func newPiHeld() *piHeld {
	return &piHeld{openTools: map[string]bool{}, usage: ContextUsage{Source: "pi.last-assistant-usage", WindowSource: "pi.get_state.model.contextWindow"}}
}

func (c *piHeld) setSession(thread, model string, window int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.thread, c.model, c.usage.Window = thread, model, window
}

func (c *piHeld) markSteered() {
	c.mu.Lock()
	c.steered = true
	c.mu.Unlock()
}

func (c *piHeld) observe(raw []byte) {
	var e struct {
		Type      string          `json:"type"`
		Reason    string          `json:"reason"`
		ToolID    string          `json:"toolCallId"`
		Aborted   bool            `json:"aborted"`
		WillRetry bool            `json:"willRetry"`
		Error     string          `json:"errorMessage"`
		Result    json.RawMessage `json:"result"`
		Message   struct {
			Role       string `json:"role"`
			Model      string `json:"model"`
			StopReason string `json:"stopReason"`
			Usage      struct {
				Input      int `json:"input"`
				Output     int `json:"output"`
				CacheRead  int `json:"cacheRead"`
				CacheWrite int `json:"cacheWrite"`
				Total      int `json:"totalTokens"`
			} `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.armed {
		switch e.Type {
		case "compaction_start":
			if e.Reason != "manual" || c.started {
				c.failure = "ambiguous-compaction-start"
				return
			}
			c.started = true
			c.outcome.ItemStartedAt = time.Now().UTC()
		case "compaction_end":
			if !c.started || c.ended || e.Reason != "manual" || e.Aborted || e.WillRetry || e.Error != "" || !validPiCompactResult(e.Result) {
				c.failure = "unconfirmed-compaction-end"
				return
			}
			c.ended = true
			c.result = append(json.RawMessage(nil), e.Result...)
			c.outcome.ItemCompletedAt = time.Now().UTC()
		case "agent_start", "turn_start", "tool_execution_start", "message_end":
			c.failure = "activity-during-maintenance"
		}
		return
	}
	switch e.Type {
	case "tool_execution_start":
		c.openTools[e.ToolID] = true
	case "tool_execution_end":
		delete(c.openTools, e.ToolID)
	case "message_end":
		if e.Message.Role != "assistant" {
			return
		}
		// A newer unusable sample invalidates the older one. Never use session totals
		// or get_session_stats' trailing-message estimates for a definite trigger.
		c.usage.Tokens = 0
		u := e.Message.Usage
		if e.Message.Model == c.model && e.Message.StopReason == "stop" && u.Input > 0 && u.Output >= 0 && u.CacheRead >= 0 && u.CacheWrite >= 0 && u.Total == u.Input+u.Output+u.CacheRead+u.CacheWrite {
			c.usage.Tokens = u.Total
			c.usage.At = time.Now().UTC()
		}
	case "compaction_start":
		c.nativeOpen = true
	case "compaction_end":
		if !e.Aborted && e.Error == "" && validPiCompactResult(e.Result) {
			c.nativeOpen = false
			c.observed = time.Now().UTC()
			c.usage.Tokens = 0
		}
	}
}

func validPiCompactResult(raw json.RawMessage) bool {
	var r struct {
		Summary   string `json:"summary"`
		FirstKept string `json:"firstKeptEntryId"`
		Tokens    int    `json:"tokensBefore"`
	}
	return json.Unmarshal(raw, &r) == nil && strings.TrimSpace(r.Summary) != "" && r.FirstKept != "" && r.Tokens > 0
}

type piEntry struct {
	ID        string `json:"id"`
	Parent    string `json:"parentId"`
	Type      string `json:"type"`
	Summary   string `json:"summary"`
	FirstKept string `json:"firstKeptEntryId"`
	Tokens    int    `json:"tokensBefore"`
}

func (c *piHeld) entries(ctx context.Context, since string) ([]piEntry, string, error) {
	params := map[string]any{}
	if since != "" {
		params["since"] = since
	}
	var data struct {
		Entries []piEntry `json:"entries"`
		Leaf    string    `json:"leafId"`
	}
	if err := c.rpc.call(ctx, "get_entries", params, &data); err != nil {
		return nil, "", err
	}
	if data.Leaf == "" {
		return nil, "", errors.New("missing entry cursor")
	}
	return data.Entries, data.Leaf, nil
}

// Boundary snapshots the connection. Read-only failures leave the user's result alone:
// the host skips maintenance.
func (c *piHeld) Boundary(ctx context.Context) (Boundary, error) {
	var state piRPCState
	err := c.rpc.call(ctx, "get_state", nil, &state)
	var leaf string
	if err == nil {
		_, leaf, err = c.entries(ctx, "")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.before, c.leaf = state, leaf
	safe := err == nil && state.idle(c.thread, c.model) && state.Model.ContextWindow == c.usage.Window
	return Boundary{
		Session: c.thread, Usage: c.usage, Steered: c.steered, CompactedAt: c.observed,
		Busy: c.nativeOpen || len(c.openTools) > 0 || !safe,
	}, err
}

func (c *piHeld) Compact(ctx context.Context, accepted func() error) CompactOutcome {
	c.mu.Lock()
	c.armed = true
	before, leaf := c.before, c.leaf
	c.mu.Unlock()
	var response json.RawMessage
	err := c.rpc.call(ctx, "compact", nil, &response)
	reason := ""
	if err != nil || !validPiCompactResult(response) {
		reason = "rpc-error-or-unconfirmed-response"
	} else if accepted() != nil {
		reason = "accepted-journal-failed"
	}
	c.mu.Lock()
	if reason == "" && (!c.started || !c.ended || c.failure != "" || !samePiCompactResult(response, c.result)) {
		reason = "native-lifecycle-unconfirmed"
	}
	thread, model := c.thread, c.model
	c.mu.Unlock()
	itemID := ""
	if reason == "" {
		// The response follows the append. Require a newly appended leaf too: the
		// acknowledgement and the events alone cannot certify persistence.
		entries, newLeaf, entryErr := c.entries(ctx, leaf)
		var after piRPCState
		stateErr := c.rpc.call(ctx, "get_state", nil, &after)
		var expected piEntry
		_ = json.Unmarshal(response, &expected)
		if entryErr != nil || stateErr != nil || !after.idle(thread, model) || after.SessionFile != before.SessionFile || len(entries) != 1 || entries[0].ID == leaf || entries[0].ID != newLeaf || entries[0].Parent != leaf || entries[0].Type != "compaction" || entries[0].Summary != expected.Summary || entries[0].FirstKept != expected.FirstKept || entries[0].Tokens != expected.Tokens {
			reason = "native-entry-unconfirmed"
		} else {
			itemID = newLeaf
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if ctx.Err() != nil {
		reason = "timeout-or-cancelled"
	}
	if c.failure != "" {
		reason = c.failure
	}
	outcome := c.outcome
	outcome.Failure, outcome.ItemID = reason, itemID
	return outcome
}

func samePiCompactResult(a, b json.RawMessage) bool {
	var x, y piEntry
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && x.Summary == y.Summary && x.FirstKept == y.FirstKept && x.Tokens == y.Tokens
}

func (c *piHeld) Close() { c.closeFn() }
