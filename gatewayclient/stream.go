package gatewayclient

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/AllenXu93/oneAgent/streamproto"
)

// streamReadLimit bounds one frame. A list page of a thousand rows is the
// largest thing the gateway sends; anything past this is not ours.
const streamReadLimit = 16 << 20

// Stream is one open push connection to the gateway. It carries the same
// commands any other stream client sends: a list subscription and a watch per
// open conversation. The connection lives until Close or a read error.
type Stream struct {
	ws *websocket.Conn
}

// Stream connects to the gateway's /v1/stream. ctx bounds the handshake, not
// the connection. The caller reconnects and re-subscribes after a read error.
func (c *Client) Stream(ctx context.Context) (*Stream, error) {
	return c.openStream(ctx, "/v1/stream", nil)
}

func (c *Client) MachineStream(ctx context.Context, machine string) (*Stream, error) {
	return c.openStream(ctx, "/v1/ingest/stream", url.Values{"machine": {machine}})
}

func (c *Client) MachineTerminalStream(ctx context.Context, machine string) (*Stream, error) {
	return c.openStream(ctx, "/v1/ingest/stream", url.Values{"machine": {machine}, "terminal": {"1"}})
}

func (c *Client) openStream(ctx context.Context, path string, query url.Values) (*Stream, error) {
	ws, err := c.openSocket(ctx, path, query)
	if err != nil {
		return nil, err
	}
	ws.SetReadLimit(streamReadLimit)
	return &Stream{ws: ws}, nil
}

func (c *Client) openSocket(ctx context.Context, path string, query url.Values) (*websocket.Conn, error) {
	u, err := url.Parse(c.base)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("gateway: stream address from %q: %w", c.base, err)
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	default:
		return nil, fmt.Errorf("gateway: stream needs an http or https address, got %q", c.base)
	}
	rawPath := strings.TrimRight(u.EscapedPath(), "/") + path
	u.Path, err = url.PathUnescape(rawPath)
	if err != nil {
		return nil, err
	}
	u.RawPath = rawPath
	u.RawQuery = query.Encode()

	ws, response, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{
		HTTPClient: c.stream,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + c.token}},
	})
	if err != nil {
		if response != nil && response.StatusCode >= 400 {
			return nil, &responseError{status: response.StatusCode, message: err.Error()}
		}
		return nil, fmt.Errorf("gateway: stream: %w", err)
	}
	return ws, nil
}

func (s *Stream) ReceiveWatch(ctx context.Context) (streamproto.Request, error) {
	var req streamproto.Request
	err := wsjson.Read(ctx, s.ws, &req)
	return req, err
}

func (s *Stream) PublishDrafts(ctx context.Context, ref string, drafts streamproto.DraftSnapshot) error {
	return wsjson.Write(ctx, s.ws, streamproto.Message{Type: streamproto.TypeDrafts, Session: ref, Events: drafts.Events})
}

// Send writes one command.
func (s *Stream) Send(ctx context.Context, req streamproto.Request) error {
	if err := wsjson.Write(ctx, s.ws, req); err != nil {
		return fmt.Errorf("gateway: stream send %s: %w", req.Op, err)
	}
	return nil
}

// Receive reads the next message. It blocks until one arrives, the context
// ends, or the connection does.
func (s *Stream) Receive(ctx context.Context) (streamproto.Message, error) {
	var msg streamproto.Message
	if err := wsjson.Read(ctx, s.ws, &msg); err != nil {
		return streamproto.Message{}, err
	}
	return msg, nil
}

// Close closes the connection. It is safe to call twice.
func (s *Stream) Close() error {
	return s.ws.Close(websocket.StatusNormalClosure, "")
}
