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

func (s *Sessions) SetApproval(ctx context.Context, p daemonapi.FleetApproval) (string, error) {
	client, ok := s.conversations.(interface {
		SetApproval(context.Context, daemonapi.FleetApproval) (string, error)
	})
	if !ok {
		return "", errors.New("请更新 daemon 后修改权限")
	}
	return client.SetApproval(ctx, p)
}
