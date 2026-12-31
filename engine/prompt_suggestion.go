package engine

import (
	"context"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// PromptSuggester is an optional capability of a live CLI. It is used once,
// only after Done. A suggestion never enters the conversation event stream.
type PromptSuggester interface {
	SuggestPrompt(context.Context) string
	Close()
}

const suggestInstruction = "Predict one short message the user would naturally type next, in their language and style. Return just the message, no quotes or explanation. Do not use tools, invent consent, repeat the request, or imitate an automated notification. If the task is finished or the next step is unclear, return NO_PREDICTION."

func (c *codexHeld) SuggestPrompt(ctx context.Context) string {
	c.mu.Lock()
	thread, turn := c.thread, c.mainTurn
	c.mu.Unlock()
	if thread == "" || turn == "" || ctx.Err() != nil {
		return ""
	}
	var sample struct {
		SourceTurnID string `json:"sourceTurnId"`
		Text         string `json:"text"`
	}
	id := c.rpc.nextID.Add(1)
	err := c.rpc.callID(ctx, id, "thread/sample", map[string]any{
		"threadId": thread, "expectedTurnId": turn, "prompt": suggestInstruction,
		"effort": "low", "disableMcp": true,
	}, &sample)
	if ctx.Err() != nil {
		cancelCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		_ = c.rpc.call(cancelCtx, "thread/sample/cancel", map[string]any{"requestId": id}, nil)
		return ""
	}
	if err != nil || sample.SourceTurnID != turn {
		return ""
	}
	return sample.Text
}

func (c *claudeHeld) SuggestPrompt(ctx context.Context) string {
	if c.suggestion == nil {
		return ""
	}
	select {
	case s := <-c.suggestion:
		return s
	case <-ctx.Done():
	case <-c.proc.done:
		// A CLI can exit immediately after its last event.
		select {
		case s := <-c.suggestion:
			return s
		default:
		}
	}
	return ""
}

// FilterPromptSuggestion accepts a short, single-line draft, never a command.
func FilterPromptSuggestion(text, previous string) string {
	text = strings.TrimSpace(text)
	if text == "" || utf8.RuneCountInString(text) > 180 ||
		strings.HasPrefix(text, "/") || strings.HasPrefix(text, "!") ||
		strings.ContainsAny(text, "\r\n") || strings.IndexFunc(text, unicode.IsControl) >= 0 ||
		strings.EqualFold(text, strings.TrimSpace(previous)) ||
		strings.HasPrefix(text, "Delegated task") || strings.HasPrefix(text, "Update on pull request #") {
		return ""
	}
	switch strings.ToLower(strings.TrimRight(text, ".。")) {
	case "no_prediction", "no prediction", "null", "none", "no suggestion":
		return ""
	}
	if strings.IndexFunc(text, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) < 0 {
		return ""
	}
	return text
}
