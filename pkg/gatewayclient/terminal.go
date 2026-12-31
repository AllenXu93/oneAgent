package gatewayclient

import (
	"context"
	"net/url"

	"github.com/coder/websocket"

	"github.com/AllenXu93/oneAgent/pkg/terminal"
	"github.com/AllenXu93/oneAgent/store"
)

func (c *Client) Terminal(ctx context.Context, ref store.Ref) (*websocket.Conn, error) {
	return c.terminal(ctx, "/v1/sessions/"+url.PathEscape(ref.String())+"/terminal")
}

func (c *Client) PublishTerminal(ctx context.Context, ref store.Ref, invitation string) (*websocket.Conn, error) {
	return c.terminal(ctx, "/v1/ingest/sessions/"+url.PathEscape(ref.String())+"/terminal/"+url.PathEscape(invitation))
}

func (c *Client) terminal(ctx context.Context, path string) (*websocket.Conn, error) {
	ws, err := c.openSocket(ctx, path, nil, false)
	if err != nil {
		return nil, err
	}
	ws.SetReadLimit(terminal.ReadLimit)
	return ws, nil
}
