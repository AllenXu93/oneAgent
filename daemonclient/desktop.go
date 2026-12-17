//go:build darwin || linux

package daemonclient

import (
	"context"

	"github.com/AllenXu93/oneAgent/store"
)

func (c *ConversationClient) DesktopState(ctx context.Context) ([]store.DesktopEntry, error) {
	var out []store.DesktopEntry
	err := c.post(ctx, "/fleet/desktop-state", struct{}{}, &out)
	return out, err
}

func (c *ConversationClient) SaveDesktopState(ctx context.Context, update store.DesktopUpdate) error {
	return c.post(ctx, "/fleet/desktop-state/save", update, &struct{}{})
}
