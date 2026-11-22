package source

import (
	"context"
	"errors"

	"github.com/AllenXu93/oneAgent/turnresult"
)

// Turn results use the local daemon for both local and remote sessions.
type daemonResults interface {
	TurnResult(context.Context, turnresult.Request) (turnresult.Reply, error)
	TurnAttachment(context.Context, string, string, bool) (turnresult.Content, error)
	PublishTurnArtifact(context.Context, turnresult.PublishRequest) (turnresult.Asset, error)
	RevokeTurnArtifact(context.Context, string, string, string) error
}

var errResultsUnsupported = errors.New("当前 daemon 不支持本轮结果")

func (s *Sessions) TurnResult(ctx context.Context, req turnresult.Request) (turnresult.Reply, error) {
	api, ok := s.conversations.(daemonResults)
	if !ok {
		return turnresult.Reply{}, errResultsUnsupported
	}
	return api.TurnResult(ctx, req)
}

func (s *Sessions) TurnAttachment(ctx context.Context, key, id string, thumbnail bool) (turnresult.Content, error) {
	api, ok := s.conversations.(daemonResults)
	if !ok {
		return turnresult.Content{}, errResultsUnsupported
	}
	return api.TurnAttachment(ctx, key, id, thumbnail)
}

func (s *Sessions) PublishTurnArtifact(ctx context.Context, req turnresult.PublishRequest) (turnresult.Asset, error) {
	api, ok := s.conversations.(daemonResults)
	if !ok {
		return turnresult.Asset{}, errResultsUnsupported
	}
	return api.PublishTurnArtifact(ctx, req)
}

func (s *Sessions) RevokeTurnArtifact(ctx context.Context, key, turn, id string) error {
	api, ok := s.conversations.(daemonResults)
	if !ok {
		return errResultsUnsupported
	}
	return api.RevokeTurnArtifact(ctx, key, turn, id)
}
