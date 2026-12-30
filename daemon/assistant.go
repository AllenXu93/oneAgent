//go:build darwin || linux

package daemon

import (
	"context"
	"errors"

	"github.com/AllenXu93/oneAgent/gatewayapi"
)

func (f *Fleet) Assistant(ctx context.Context, p gatewayapi.AssistantRequest) (out gatewayapi.AssistantSnapshot, err error) {
	f.remoteCfgMu.RLock()
	backend, ok := f.remote.(interface {
		Assistant(context.Context, gatewayapi.AssistantRequest) (gatewayapi.AssistantSnapshot, error)
	})
	enabled, gen := f.remoteOn && !f.remoteRejected, f.remoteGen
	f.remoteCfgMu.RUnlock()
	if !ok || !enabled {
		return out, errors.New("请先在设置中连接已授权的 Gateway")
	}
	out, err = backend.Assistant(ctx, p)
	if f.remoteGeneration() != gen {
		return gatewayapi.AssistantSnapshot{}, errors.New("Gateway 已切换，请重新打开助理")
	}
	return
}
