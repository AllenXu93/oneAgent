//go:build darwin || linux

package daemonclient

import (
	"context"

	"github.com/AllenXu93/oneAgent/pkg/turnresult"
)

// TurnResult reads a turn's artifacts.
func (c *ConversationClient) TurnResult(ctx context.Context, req turnresult.Request) (turnresult.Reply, error) {
	var out turnresult.Reply
	err := c.read(ctx, "/fleet/turn-result", req, &out)
	return out, err
}

// TurnAttachment reads one artifact, optionally as a thumbnail.
func (c *ConversationClient) TurnAttachment(ctx context.Context, key, id string, thumbnail bool) (turnresult.Content, error) {
	reply, err := c.TurnResult(ctx, turnresult.Request{Key: key, AssetID: id, Thumbnail: thumbnail})
	if err != nil {
		return turnresult.Content{}, err
	}
	if reply.Content == nil {
		return turnresult.Content{}, turnresult.ErrNotFound
	}
	return *reply.Content, nil
}

// PublishTurnArtifact uploads an artifact for a turn.
func (c *ConversationClient) PublishTurnArtifact(ctx context.Context, req turnresult.PublishRequest) (turnresult.Asset, error) {
	var out turnresult.Asset
	err := c.post(ctx, "/fleet/result-publish", req, &out)
	return out, err
}

// RevokeTurnArtifact removes an artifact from a turn.
func (c *ConversationClient) RevokeTurnArtifact(ctx context.Context, key, turnID, assetID string) error {
	var out struct{}
	return c.post(ctx, "/fleet/result-revoke", turnresult.Request{Key: key, TurnID: turnID, AssetID: assetID}, &out)
}
