package source

import (
	"context"
	"errors"
	"os"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/localassistant"
	"github.com/AllenXu93/oneAgent/config"

	"github.com/AllenXu93/oneAgent/gatewayapi"
)

func (s *Sessions) Assistant(ctx context.Context, p gatewayapi.AssistantRequest) (out gatewayapi.AssistantSnapshot, err error) {
	if localassistant.Bundled() {
		cfg, err := config.Load("")
		if err != nil || !cfg.RemoteEnabled() || cfg.Remote.Token == "" {
			return out, errors.New("请先在远程设置中连接 Gateway")
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return out, err
		}
		return localassistant.Call(ctx, localassistant.Paths(home, cfg.Remote.GatewayRoute).Socket, p)
	}
	client, ok := s.conversations.(interface {
		Assistant(context.Context, gatewayapi.AssistantRequest) (gatewayapi.AssistantSnapshot, error)
	})
	if !ok {
		return out, errors.New("当前 daemon 不支持助理")
	}
	return client.Assistant(ctx, p)
}
