package gatewayclient

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
	"github.com/coder/websocket/wsjson"
)

// ServeAssistant opens an outbound, authenticated, short-lived RPC channel.
// The app never binds a network port. A missed heartbeat forces reconnection.
func (c *Client) ServeAssistant(parent context.Context, hello gatewayapi.AssistantHello, handle func(context.Context, gatewayapi.AssistantRequest) (gatewayapi.AssistantSnapshot, error), ready func()) error {
	ctx, cancel := context.WithCancel(parent)
	var tasks sync.WaitGroup
	defer tasks.Wait()
	defer cancel()
	dial, stop := context.WithTimeout(ctx, 10*time.Second)
	ws, err := c.openSocket(dial, "/v1/assistant/connect", nil, false)
	stop()
	if err != nil {
		return err
	}
	defer ws.CloseNow()
	ws.SetReadLimit(128 << 10)
	if err = wsjson.Write(ctx, ws, hello); err != nil {
		return err
	}
	var ack string
	ackCtx, end := context.WithTimeout(ctx, 5*time.Second)
	err = wsjson.Read(ackCtx, ws, &ack)
	end()
	if err != nil || ack != gatewayapi.AssistantHostID(hello.Nonce) {
		return errors.New("assistant registration failed")
	}
	ready()
	tasks.Go(func() {
		tick := time.NewTicker(15 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				ping, end := context.WithTimeout(ctx, 5*time.Second)
				err := ws.Ping(ping)
				end()
				if err != nil {
					cancel()
					return
				}
			}
		}
	})
	slots := make(chan struct{}, 12)
	for {
		var call gatewayapi.AssistantCall
		if err = wsjson.Read(ctx, ws, &call); err != nil {
			return err
		}
		if call.Request.HostID != gatewayapi.AssistantHostID(hello.Nonce) || !call.Request.RemoteAllowed() {
			return errors.New("invalid assistant relay request")
		}
		select {
		case slots <- struct{}{}:
		default:
			return errors.New("assistant relay busy")
		}
		tasks.Go(func() {
			defer func() { <-slots }()
			deadline, end := context.WithTimeout(ctx, 8*time.Second)
			defer end()
			out, err := handle(deadline, call.Request)
			res := gatewayapi.AssistantResult{ID: call.ID, Snapshot: out}
			if err != nil {
				res.Error = err.Error()
			}
			if wsjson.Write(deadline, ws, res) != nil {
				cancel()
			}
		})
	}
}
