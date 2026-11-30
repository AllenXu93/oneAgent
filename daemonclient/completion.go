//go:build darwin || linux

package daemonclient

import (
	"context"

	"github.com/AllenXu93/oneAgent/store"
)

type completionRequest struct {
	After int64 `json:"after"`
	Limit int   `json:"limit"`
}

// TurnCompletions reads finished turns after a cursor.
func (c *ConversationClient) TurnCompletions(ctx context.Context, after int64, limit int) (store.TurnCompletionPage, error) {
	var page store.TurnCompletionPage
	err := c.post(ctx, "/fleet/turn-completions", completionRequest{after, limit}, &page)
	return page, err
}
