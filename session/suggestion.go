//go:build darwin || linux

package session

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

// PromptSuggestion subscribes to an already submitted turn. Never launch a
// worker or resume a conversation just to produce a suggestion.
func (m *Manager) PromptSuggestion(ctx context.Context, id, turnID string) string {
	if turnID == "" || !validID.MatchString(id) {
		return ""
	}
	// The send receipt can precede the worker's socket.
	for attempt := 0; attempt < 20 && ctx.Err() == nil; attempt++ {
		conn, err := connect(m.root, id)
		if err != nil {
			if !sleepFollow(ctx, 100*time.Millisecond) {
				break
			}
			continue
		}
		defer conn.Close()
		stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
		defer stop()
		if json.NewEncoder(conn).Encode(message{Type: "suggestion", TurnID: turnID}) != nil {
			return ""
		}
		var text string
		if json.NewDecoder(conn).Decode(&text) == nil {
			return text
		}
		break
	}
	return ""
}

type suggestionReader struct {
	ctx    context.Context
	cancel context.CancelFunc
	result chan string
}

func (w *worker) followSuggestion(conn net.Conn, turnID string) {
	if turnID == "" {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader := &suggestionReader{ctx, cancel, make(chan string, 1)}
	w.mu.Lock()
	if w.suggestions == nil {
		w.suggestions = make(map[string]*suggestionReader)
	}
	if w.suggestions[turnID] != nil || w.closing {
		w.mu.Unlock()
		return
	}
	w.suggestions[turnID] = reader
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		delete(w.suggestions, turnID)
		w.mu.Unlock()
	}()
	_ = conn.SetDeadline(time.Time{})
	go func() {
		_, _ = io.Copy(io.Discard, conn)
		cancel()
	}()
	select {
	case <-ctx.Done():
		return
	case <-w.done:
		// The worker can exit immediately after publishing the result.
		select {
		case text := <-reader.result:
			_ = json.NewEncoder(conn).Encode(text)
		default:
		}
	case text := <-reader.result:
		_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
		_ = json.NewEncoder(conn).Encode(text)
	}
}

func (r *suggestionReader) offer(parent context.Context, cli engine.Held, prompt string) {
	s, ok := cli.(engine.PromptSuggester)
	if !ok || r.ctx.Err() != nil || parent.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.ctx, 15*time.Second)
	defer cancel()
	stop := context.AfterFunc(parent, cancel)
	defer stop()
	text := s.SuggestPrompt(ctx)
	if ctx.Err() == nil {
		r.result <- engine.FilterPromptSuggestion(text, prompt)
	}
}
