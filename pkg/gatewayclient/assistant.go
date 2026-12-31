package gatewayclient

import (
	"context"

	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
)

func (c *Client) Assistant(ctx context.Context, p gatewayapi.AssistantRequest) (out gatewayapi.AssistantSnapshot, err error) {
	path := "/v1/assistant"
	if p.HostID != "" || p.Op == "hosts" {
		path += "/hosts"
	}
	err = c.do(ctx, "POST", path, p, &out)
	return
}
