package gatewayhttp

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// Both subprotocols support draft patches. Only the first supports binary
// dictionary frames. Unnegotiated peers continue using JSON snapshots.
const (
	SessionProtocol = "oneagent.session.zstd.v1"
	DeltaProtocol   = "oneagent.session.delta.v1"
)

func AcceptStream(w http.ResponseWriter, r *http.Request) (*websocket.Conn, error) {
	opts := &websocket.AcceptOptions{Subprotocols: []string{SessionProtocol, DeltaProtocol}}
	// Do not deflate binary frames a second time. Older clients can still
	// negotiate permessage-deflate for ordinary JSON.
	if !strings.Contains(strings.ToLower(r.Header.Get("Sec-WebSocket-Protocol")), SessionProtocol) {
		opts.CompressionMode = websocket.CompressionNoContextTakeover
	}
	return websocket.Accept(w, r, opts)
}

func DraftPatches(ws *websocket.Conn) bool {
	return ws.Subprotocol() == SessionProtocol || ws.Subprotocol() == DeltaProtocol
}

func WriteMessage(ctx context.Context, ws *websocket.Conn, msg any) error {
	if ws.Subprotocol() != SessionProtocol {
		return wsjson.Write(ctx, ws, msg)
	}
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if frame, ok := EncodeSession(data); ok {
		return ws.Write(ctx, websocket.MessageBinary, frame)
	}
	return ws.Write(ctx, websocket.MessageText, data)
}

// ReadMessage also bounds the expanded binary payload. SetReadLimit on
// the connection only sees the compressed bytes of a dictionary frame.
func ReadMessage(ctx context.Context, ws *websocket.Conn, msg any, limit int64) error {
	if ws.Subprotocol() != SessionProtocol {
		return wsjson.Read(ctx, ws, msg)
	}
	typ, data, err := ws.Read(ctx)
	if err != nil {
		return err
	}
	if typ == websocket.MessageBinary {
		data, err = DecodeSession(data, limit)
		if err != nil {
			return err
		}
	}
	return json.Unmarshal(data, msg)
}
