package source

import (
	"context"
	"errors"

	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
)

func (s *Sessions) ReplyAgentAction(ctx context.Context, p daemonapi.FleetActionReply) error {
	client, ok := s.conversations.(interface {
		ReplyAction(context.Context, daemonapi.FleetActionReply) error
	})
	if !ok {
		return errors.New("daemon 暂不支持回复 agent 请求")
	}
	return client.ReplyAction(ctx, p)
}
