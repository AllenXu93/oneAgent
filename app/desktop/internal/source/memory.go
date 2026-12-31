package source

import (
	"context"
	"errors"

	"github.com/AllenXu93/oneAgent/pkg/memory"
)

type MemorySource interface {
	ProjectMemory(context.Context, memory.Action) (memory.Snapshot, error)
}

func (s *Sessions) ProjectMemory(ctx context.Context, action memory.Action) (memory.Snapshot, error) {
	client, ok := s.conversations.(MemorySource)
	if !ok {
		return memory.Snapshot{}, errors.New("本机服务不支持记忆管理")
	}
	return client.ProjectMemory(ctx, action)
}
