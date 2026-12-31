//go:build darwin || linux

package daemonclient

import (
	"context"

	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
)

func (c *ConversationClient) Assistant(ctx context.Context, p gatewayapi.AssistantRequest) (out gatewayapi.AssistantSnapshot, err error) {
	err = c.post(ctx, "/fleet/assistant", p, &out)
	return
}
