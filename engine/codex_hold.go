package engine

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"
)

// codexHeld follows a held Codex turn and its compaction. Acceptance of the request
// proves nothing beyond itself: completion comes from the native item and turn events.
type codexHeld struct {
	rpc     *rpcConn
	closeFn func()

	mu        sync.Mutex
	thread    string
	mainTurn  string
	usage     ContextUsage
	seenTurns map[string]bool
	openItems map[string]bool
	unsafe    bool
	observed  time.Time
	steered   bool
	armed     bool
	candidate string
	item      string
	itemDone  bool
	turnDone  bool
	failure   string
	outcome   CompactOutcome
	changed   chan struct{}
}

func newCodexHeld() *codexHeld {
	return &codexHeld{seenTurns: map[string]bool{}, openItems: map[string]bool{}, changed: make(chan struct{}, 1)}
}

func (c *codexHeld) setMainTurn(thread, turn string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.thread, c.mainTurn = thread, turn
	c.seenTurns[turn] = true
}

func (c *codexHeld) markSteered() {
	c.mu.Lock()
	c.steered = true
	c.mu.Unlock()
}

type codexContextUsage struct {
	Last struct {
		InputTokens  int `json:"inputTokens"`
		OutputTokens int `json:"outputTokens"`
		TotalTokens  int `json:"totalTokens"`
	} `json:"last"`
	ModelContextWindow int `json:"modelContextWindow"`
}

func (usage codexContextUsage) valid() bool {
	u := usage.Last
	return u.InputTokens > 0 && u.OutputTokens >= 0 && u.TotalTokens == u.InputTokens+u.OutputTokens && usage.ModelContextWindow > 0
}

func (c *codexHeld) observe(method string, raw json.RawMessage) {
	var p struct {
		ThreadID string `json:"threadId"`
		TurnID   string `json:"turnId"`
		Turn     struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"turn"`
		Item struct {
			ID        string `json:"id"`
			Type      string `json:"type"`
			Status    string `json:"status"`
			ProcessID string `json:"processId"`
		} `json:"item"`
		TokenUsage codexContextUsage `json:"tokenUsage"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return
	}
	turn := p.TurnID
	if method == "turn/started" || method == "turn/completed" {
		turn = p.Turn.ID
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if p.ThreadID != c.thread {
		return
	}
	if !c.armed {
		if method == "turn/started" && turn != "" {
			c.seenTurns[turn] = true
		}
		if turn != c.mainTurn {
			return
		}
		switch method {
		case "thread/tokenUsage/updated":
			u := p.TokenUsage.Last
			// total is cumulative consumption and is deliberately not decoded. Zero
			// input or estimated post-compaction totals do not establish occupancy.
			if p.TokenUsage.valid() {
				c.usage = ContextUsage{Tokens: u.TotalTokens, Window: p.TokenUsage.ModelContextWindow, Source: "codex.last-model-call", WindowSource: "codex.thread/tokenUsage.modelContextWindow", At: time.Now().UTC()}
			} else {
				c.usage = ContextUsage{}
			}
		case "turn/completed":
			if p.Turn.Status != "completed" {
				c.unsafe = true
			}
		case "item/started":
			if p.Item.ID != "" {
				c.openItems[p.Item.ID] = true
			}
		case "item/completed":
			if p.Item.Type == "contextCompaction" && c.openItems[p.Item.ID] {
				c.observed = time.Now().UTC()
			}
			delete(c.openItems, p.Item.ID)
			if p.Item.Status == "inProgress" || (p.Item.ProcessID != "" && p.Item.Status != "completed" && p.Item.Status != "failed") || strings.HasPrefix(p.Item.Type, "collab") {
				c.unsafe = true
			}
		}
		return
	}
	if turn == c.mainTurn && method == "item/started" {
		c.failure = "late-user-turn-activity"
	}
	if method == "turn/started" && turn != "" && !c.seenTurns[turn] {
		if c.candidate == "" {
			c.candidate = turn
			c.outcome.TurnStartedAt = time.Now().UTC()
		} else if c.candidate != turn {
			c.failure = "ambiguous-compaction-turn"
		}
	}
	defer func() {
		select {
		case c.changed <- struct{}{}:
		default:
		}
	}()
	if turn == "" || turn != c.candidate || c.seenTurns[turn] {
		return
	}
	switch method {
	case "item/started":
		if p.Item.Type == "contextCompaction" && p.Item.ID != "" {
			if c.item != "" && c.item != p.Item.ID {
				c.failure = "ambiguous-compaction-item"
			} else {
				c.item = p.Item.ID
				if c.outcome.ItemStartedAt.IsZero() {
					c.outcome.ItemStartedAt = time.Now().UTC()
				}
			}
		}
	case "item/completed":
		if p.Item.Type == "contextCompaction" && p.Item.ID != "" && p.Item.ID == c.item {
			c.itemDone = true
			if c.outcome.ItemCompletedAt.IsZero() {
				c.outcome.ItemCompletedAt = time.Now().UTC()
			}
		}
	case "turn/completed":
		if p.Turn.Status == "completed" {
			c.turnDone = true
			if c.outcome.TurnCompletedAt.IsZero() {
				c.outcome.TurnCompletedAt = time.Now().UTC()
				c.outcome.TurnStatus = p.Turn.Status
			}
		} else {
			c.failure = "compaction-turn-not-completed"
		}
	}
}

func (c *codexHeld) Boundary(context.Context) (Boundary, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return Boundary{
		Session: c.thread, Turn: c.mainTurn, Usage: c.usage, Steered: c.steered, CompactedAt: c.observed,
		Busy: c.unsafe || len(c.openItems) > 0,
	}, nil
}

func (c *codexHeld) Compact(ctx context.Context, accepted func() error) CompactOutcome {
	c.mu.Lock()
	c.armed = true
	thread := c.thread
	c.mu.Unlock()
	reason := ""
	var ack json.RawMessage
	if err := c.rpc.call(ctx, "thread/compact/start", map[string]any{"threadId": thread}, &ack); err != nil {
		reason = "rpc-error-or-unconfirmed-response"
	} else if accepted() != nil {
		reason = "accepted-journal-failed"
	}
	for reason == "" {
		c.mu.Lock()
		complete, failed := c.itemDone && c.turnDone, c.failure
		c.mu.Unlock()
		if failed != "" {
			reason = failed
			break
		}
		if complete {
			break
		}
		select {
		case <-ctx.Done():
			reason = "timeout-or-cancelled"
		case <-c.rpc.proc.done:
			reason = "app-server-disconnected"
		case <-c.changed:
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.failure != "" {
		reason = c.failure
	}
	outcome := c.outcome
	outcome.Failure, outcome.TurnID, outcome.ItemID = reason, c.candidate, c.item
	return outcome
}

func (c *codexHeld) Close() { c.closeFn() }
