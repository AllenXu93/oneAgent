package engine

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/internal/testwait"
)

// ACP providers can offer drafts on the existing session. Never send a
// second session/prompt or start a different provider on their behalf.
type acpSuggestions struct {
	updates  chan string
	closeRPC func()
	exited   <-chan struct{}
}

func newACPSuggestions(req Request) *acpSuggestions {
	if !req.PromptSuggestions || req.Adopt != nil || req.NoTools || req.Fork {
		return nil
	}
	return &acpSuggestions{updates: make(chan string, 1)}
}

func (s *acpSuggestions) capabilities() map[string]any {
	if s == nil {
		return map[string]any{}
	}
	return map[string]any{"session": map[string]any{"promptSuggestions": struct{}{}}}
}

func (s *acpSuggestions) attach(turn *Turn, rpc *rpcConn) {
	if s != nil {
		s.closeRPC = closeHeld(rpc.stdin, rpc.proc)
		s.exited = rpc.proc.done
		turn.Suggestion = s
	}
}

func (s *acpSuggestions) Close() { s.closeRPC() }

// Each update replaces the previous list. An empty list withdraws the draft.
func (s *acpSuggestions) update(raw json.RawMessage) {
	if s == nil {
		return
	}
	var list []struct {
		Prompt []struct{ Type, Text string } `json:"prompt"`
	}
	if json.Unmarshal(raw, &list) != nil {
		return
	}
	var draft string
	for _, item := range list {
		var text strings.Builder
		for _, block := range item.Prompt {
			if block.Type != "text" {
				text.Reset()
				break
			}
			text.WriteString(block.Text)
		}
		if draft = strings.TrimSpace(text.String()); draft != "" {
			break
		}
	}
	select {
	case <-s.updates:
	default:
	}
	s.updates <- draft
}

func (s *acpSuggestions) SuggestPrompt(ctx context.Context) string {
	// Many ACP versions don't emit suggestions. Wait briefly for a pending
	// native update after the prompt result has already reached the user.
	timer := time.NewTimer(testwait.Period(4 * time.Second))
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	case text := <-s.updates:
		return text
	case <-s.exited:
		select {
		case text := <-s.updates:
			return text
		default:
		}
	}
	return ""
}
