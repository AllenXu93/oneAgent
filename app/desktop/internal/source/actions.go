package source

import (
	"context"
	"errors"

	"github.com/AllenXu93/oneAgent/daemon"
)

func (s *Sessions) ReplyAgentAction(ctx context.Context, p daemon.FleetActionReply) error {
	client, ok := s.conversations.(interface {
		ReplyAction(context.Context, daemon.FleetActionReply) error
	})
	if !ok {
		return errors.New("daemon 暂不支持回复 agent 请求")
	}
	return client.ReplyAction(ctx, p)
}
