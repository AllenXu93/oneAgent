//go:build darwin || linux

package daemonclient

import (
	"context"

	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
)

// Review asks the daemon for a review scope, a published checkpoint, or a
// review child's feed, depending on the action.
func (c *ConversationClient) Review(ctx context.Context, p daemonapi.ReviewAction) (daemonapi.ReviewResult, error) {
	var out daemonapi.ReviewResult
	call := c.post
	switch p.Action {
	case "loop-status", "scan", "watch":
		call = c.read
	}
	e := call(ctx, "/fleet/review", p, &out)
	return out, e
}
