package gatewayclient

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/AllenXu93/oneAgent/pkg/gatewayhttp"
	"github.com/AllenXu93/oneAgent/pkg/streamproto"
)

// streamReadLimit bounds one frame, including the session metadata snapshot.
const streamReadLimit = 16 << 20

// Stream is one open push connection to the gateway. It carries the same
// commands any other stream client sends: a list subscription and a watch per
// open conversation. The connection lives until Close or a read error.
type Stream struct {
	ws *websocket.Conn
	// One connection is either a publisher or a viewer. Publishers can write
	// several sessions concurrently. Serialize the write with its checkpoint.
	mu     sync.Mutex
	drafts map[string]streamproto.DraftState
}

// Stream connects to the gateway's /v1/stream. ctx bounds the handshake, not
// the connection. The caller reconnects and re-subscribes after a read error.
func (c *Client) Stream(ctx context.Context) (*Stream, error) {
	return c.openStream(ctx, "/v1/stream", nil)
}

func (c *Client) MachineStream(ctx context.Context, machine string) (*Stream, error) {
	return c.openStream(ctx, "/v1/ingest/stream", url.Values{"machine": {machine}})
}

// MachineTerminalStream also subscribes the command receiver to queue wakeups.
func (c *Client) MachineTerminalStream(ctx context.Context, machine string) (*Stream, error) {
	return c.openStream(ctx, "/v1/ingest/stream", url.Values{"machine": {machine}, "terminal": {"1"}, "commands": {"1"}})
}

func (c *Client) openStream(ctx context.Context, path string, query url.Values) (*Stream, error) {
	ws, err := c.openSocket(ctx, path, query, true)
	if err != nil {
		return nil, err
	}
	ws.SetReadLimit(streamReadLimit)
	return &Stream{ws: ws, drafts: map[string]streamproto.DraftState{}}, nil
}

func (c *Client) openSocket(ctx context.Context, path string, query url.Values, compress bool) (*websocket.Conn, error) {
	u, err := url.Parse(c.client.BaseURL())
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("gateway: stream address from %q: %w", c.client.BaseURL(), err)
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	default:
		return nil, fmt.Errorf("gateway: stream needs an http or https address, got %q", c.client.BaseURL())
	}
	rawPath := strings.TrimRight(u.EscapedPath(), "/") + path
	u.Path, err = url.PathUnescape(rawPath)
	if err != nil {
		return nil, err
	}
	u.RawPath = rawPath
	u.RawQuery = query.Encode()

	opts := &websocket.DialOptions{
		HTTPClient: c.stream,
		HTTPHeader: http.Header{"Authorization": {c.client.Authorization()}},
	}
	if compress {
		opts.Subprotocols = []string{gatewayhttp.DeltaProtocol}
	}
	if compress && c.client.CompressionEnabled() {
		opts.Subprotocols = []string{gatewayhttp.SessionProtocol, gatewayhttp.DeltaProtocol}
		opts.CompressionMode = websocket.CompressionNoContextTakeover
	}
	ws, response, err := websocket.Dial(ctx, u.String(), opts)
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
	if req.Op == streamproto.OpWatch || req.Op == streamproto.OpUnwatch {
		s.forgetDraft(req.Session)
	}
	return req, err
}

func (s *Stream) PublishDrafts(ctx context.Context, ref string, drafts streamproto.DraftSnapshot) error {
	msg := streamproto.Message{Type: streamproto.TypeDrafts, Session: ref, Events: drafts.Events}
	if !gatewayhttp.DraftPatches(s.ws) {
		return wsjson.Write(ctx, s.ws, msg)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	frame, next := s.drafts[ref].Encode(msg)
	if err := gatewayhttp.WriteMessage(ctx, s.ws, frame); err != nil {
		return err
	}
	if len(next.Events) == 0 {
		delete(s.drafts, ref)
	} else {
		s.drafts[ref] = next
	}
	return nil
}

func (s *Stream) forgetDraft(ref string) {
	s.mu.Lock()
	delete(s.drafts, ref)
	s.mu.Unlock()
}

// Send writes one command.
func (s *Stream) Send(ctx context.Context, req streamproto.Request) error {
	if gatewayhttp.DraftPatches(s.ws) && (req.Op == streamproto.OpWatch || req.Op == streamproto.OpUnwatch) {
		s.mu.Lock()
		if req.Op == streamproto.OpUnwatch || !req.Deltas {
			delete(s.drafts, req.Session)
		} else if _, exists := s.drafts[req.Session]; !exists {
			s.drafts[req.Session] = streamproto.DraftState{}
		}
		s.mu.Unlock()
	}
	if err := wsjson.Write(ctx, s.ws, req); err != nil {
		return fmt.Errorf("gateway: stream send %s: %w", req.Op, err)
	}
	return nil
}

// Receive reads the next message. It blocks until one arrives, the context
// ends, or the connection does.
func (s *Stream) Receive(ctx context.Context) (streamproto.Message, error) {
	for {
		var msg streamproto.Message
		if err := gatewayhttp.ReadMessage(ctx, s.ws, &msg, streamReadLimit); err != nil {
			return streamproto.Message{}, err
		}
		if !gatewayhttp.DraftPatches(s.ws) {
			return msg, nil
		}
		switch {
		case msg.Type == streamproto.TypeTranscript && msg.Reset:
			s.mu.Lock()
			if _, active := s.drafts[msg.Session]; active {
				s.drafts[msg.Session] = streamproto.DraftState{}
			}
			s.mu.Unlock()
		case msg.Type == streamproto.TypeError && (msg.StatusCode == http.StatusForbidden || msg.StatusCode == http.StatusNotFound):
			s.forgetDraft(msg.Session)
		case msg.Type == streamproto.TypeDrafts:
			s.mu.Lock()
			previous, active := s.drafts[msg.Session]
			if !active {
				// Unwatch may cross the last outgoing patch on the same connection.
				s.mu.Unlock()
				continue
			}
			state, err := previous.Apply(msg)
			if err == nil {
				s.drafts[msg.Session] = state
			}
			s.mu.Unlock()
			if err != nil {
				return streamproto.Message{}, err
			}
			msg.Events = slices.Clone(state.Events)
			msg.DraftSeq, msg.DraftBase, msg.Appends = 0, 0, nil
		}
		return msg, nil
	}
}

// Close closes the connection. It is safe to call twice.
func (s *Stream) Close() error {
	return s.ws.Close(websocket.StatusNormalClosure, "")
}
