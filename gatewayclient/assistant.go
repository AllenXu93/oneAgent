package gatewayclient

import (
	"context"

	"github.com/AllenXu93/oneAgent/gatewayapi"
)

func (c *Client) Assistant(ctx context.Context, p gatewayapi.AssistantRequest) (out gatewayapi.AssistantSnapshot, err error) {
	err = c.do(ctx, "POST", "/v1/assistant", p, &out)
	return
}
