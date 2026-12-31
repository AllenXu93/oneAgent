//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
)

func (f *Fleet) Assistant(ctx context.Context, p gatewayapi.AssistantRequest) (out gatewayapi.AssistantSnapshot, err error) {
	h := f.assistant
	if h != nil && p.HostID == h.id {
		return h.call(ctx, p)
	}
	if p.Op == "models" {
		return out, errors.New("请在本机检查模型")
	}
	if p.Op == "hosts" && h != nil {
		out = emptyAssistant()
		out.Hosts = []gatewayapi.AssistantHost{h.info()}
		if f.remoteClient() != nil {
			short, stop := context.WithTimeout(ctx, 2*time.Second)
			defer stop()
			remote, e := f.remoteAssistant(short, p)
			out.Legacy = remote.Legacy || e != nil
			for _, host := range remote.Hosts {
				if host.ID != "" && host.ID != h.id {
					host.Local = false
					out.Hosts = append(out.Hosts, host)
				}
			}
		}
		return out, nil
	}
	return f.remoteAssistant(ctx, p)
}
func (f *Fleet) remoteAssistant(ctx context.Context, p gatewayapi.AssistantRequest) (out gatewayapi.AssistantSnapshot, err error) {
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
