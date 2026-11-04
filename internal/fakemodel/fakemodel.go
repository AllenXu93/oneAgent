// Package fakemodel is a local OpenAI-compatible chat completions server for running a
// real agent CLI without a real model. It reads the newest user message:
//
//	"reply with exactly the word X" or "reply X"  -> answers X
//	"Run the shell command: CMD. Then reply Y"    -> calls the bash tool with CMD, then answers Y
//	"fail"                                        -> HTTP 500
//	anything else                                 -> answers "ok"
package fakemodel

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
)

// ModelID is the one model the server lists.
const ModelID = "fake-model"

var (
	replyWord = regexp.MustCompile(`(?i)reply (?:with exactly the word )?([A-Za-z][\w-]*)`)
	command   = regexp.MustCompile(`(?s)Run the shell command: (.+?)\.\s+Then`)
)

// Server records the request bodies it has served.
type Server struct {
	mu       sync.Mutex
	requests []json.RawMessage
}

// Requests returns the chat completion requests received so far.
func (s *Server) Requests() []json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]json.RawMessage(nil), s.requests...)
}

// Handler serves /v1/chat/completions and /v1/models.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"object":"list","data":[{"id":%q,"object":"model"}]}`, ModelID)
	})
	mux.HandleFunc("/v1/chat/completions", s.complete)
	return mux
}

type message struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

func text(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &parts)
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

func (s *Server) complete(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Messages []message `json:"messages"`
	}
	var raw json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil || json.Unmarshal(raw, &body) != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.requests = append(s.requests, raw)
	s.mu.Unlock()
	prompt, afterTool := "", false
	for i, m := range body.Messages {
		if m.Role == "user" {
			prompt, afterTool = text(m.Content), false
		}
		if m.Role == "tool" && i > 0 {
			afterTool = true
		}
	}
	if strings.Contains(prompt, "fail") && !strings.Contains(prompt, "reply") {
		http.Error(w, `{"error":{"message":"boom"}}`, http.StatusInternalServerError)
		return
	}
	word := "ok"
	if m := replyWord.FindStringSubmatch(prompt); m != nil {
		word = m[1]
	}
	w.Header().Set("Content-Type", "text/event-stream")
	chunk := func(delta, finish string) {
		payload := map[string]any{"id": "c1", "object": "chat.completion.chunk", "model": ModelID,
			"choices": []map[string]any{{"index": 0, "delta": json.RawMessage(delta), "finish_reason": nilIfEmpty(finish)}}}
		data, _ := json.Marshal(payload)
		fmt.Fprintf(w, "data: %s\n\n", data)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
	if m := command.FindStringSubmatch(prompt); m != nil && !afterTool {
		args, _ := json.Marshal(map[string]string{"command": m[1]})
		call, _ := json.Marshal(map[string]any{"role": "assistant", "tool_calls": []map[string]any{{
			"index": 0, "id": "call_1", "type": "function", "function": map[string]string{"name": "bash", "arguments": string(args)}}}})
		chunk(string(call), "")
		chunk(`{}`, "tool_calls")
	} else {
		delta, _ := json.Marshal(map[string]string{"role": "assistant", "content": word})
		chunk(string(delta), "")
		chunk(`{}`, "stop")
	}
	usage, _ := json.Marshal(map[string]any{"id": "c1", "object": "chat.completion.chunk", "model": ModelID, "choices": []any{},
		"usage": map[string]int{"prompt_tokens": 10, "completion_tokens": 2, "total_tokens": 12}})
	fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", usage)
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
