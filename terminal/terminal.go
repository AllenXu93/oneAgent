// Package terminal defines the transient frames used by interactive attach.
package terminal

import (
	"context"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const (
	MaxData     = 16 << 10
	ReadLimit   = 32 << 10
	WriteWait   = 10 * time.Second
	MaxDuration = 4 * time.Hour
)

type Frame struct {
	Type  string `json:"type"`
	Data  []byte `json:"data,omitempty"`
	Cols  uint16 `json:"cols,omitempty"`
	Rows  uint16 `json:"rows,omitempty"`
	Error string `json:"error,omitempty"`
}

func (f Frame) ValidInput() bool {
	switch f.Type {
	case "input":
		return len(f.Data) > 0 && len(f.Data) <= MaxData
	case "resize":
		return f.Cols > 0 && f.Cols <= 500 && f.Rows > 0 && f.Rows <= 500
	default:
		return false
	}
}

func (f Frame) ValidOutput() bool {
	switch f.Type {
	case "output":
		return len(f.Data) > 0 && len(f.Data) <= MaxData
	case "ready", "exit":
		return true
	case "error":
		return f.Error != "" && len(f.Error) <= 2048
	default:
		return false
	}
}

func Write(ctx context.Context, ws *websocket.Conn, f Frame) error {
	ctx, cancel := context.WithTimeout(ctx, WriteWait)
	defer cancel()
	return wsjson.Write(ctx, ws, f)
}

// Relay keeps the two connections coupled to the shorter lifetime. It forwards
// only keyboard/resize frames toward the PTY and output/status in the other direction.
func Relay(ctx context.Context, client, machine *websocket.Conn) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	pingsDone := make(chan struct{})
	go func() {
		defer close(pingsDone)
		defer cancel()
		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				for _, conn := range []*websocket.Conn{client, machine} {
					ping, stop := context.WithTimeout(ctx, WriteWait)
					err := conn.Ping(ping)
					stop()
					if err != nil {
						return
					}
				}
			}
		}
	}()
	go func() {
		defer close(done)
		defer cancel()
		forward(ctx, client, machine, Frame.ValidInput)
	}()
	forward(ctx, machine, client, Frame.ValidOutput)
	cancel()
	<-done
	<-pingsDone
}

func forward(ctx context.Context, src, dst *websocket.Conn, valid func(Frame) bool) {
	for {
		var f Frame
		if wsjson.Read(ctx, src, &f) != nil || !valid(f) || Write(ctx, dst, f) != nil {
			return
		}
		if f.Type == "exit" || f.Type == "error" {
			return
		}
	}
}
