package store

import (
	"context"
	"errors"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/turnresult"
)

var ErrShareNotFound = errors.New("share not found or expired")
var ErrShareTooLarge = errors.New("selected messages or files exceed the snapshot limit")

type ShareMessage struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

type Share struct {
	ID        string         `json:"id"`
	Title     string         `json:"title"`
	Messages  []ShareMessage `json:"messages,omitempty"`
	Files     []ShareFile    `json:"files,omitempty"`
	ExpiresAt time.Time      `json:"expires_at"`
}

type ShareFile struct {
	ID   string             `json:"id"`
	Name string             `json:"name"`
	Data turnresult.Content `json:"-"`
}

type ShareStore interface {
	ShareMessages(ctx context.Context, ref Ref, turn string, includeUser bool) ([]ShareMessage, error)
	CreateShare(ctx context.Context, owner, machine, session, digest string, share Share) error
	ListShares(ctx context.Context, owner, session string, now time.Time) ([]Share, error)
	RevokeShare(ctx context.Context, owner, session, id string) error
	OpenShare(ctx context.Context, digest string, allowed []string, now time.Time) (Share, error)
	OpenShareFile(ctx context.Context, digest, id string, allowed []string, now time.Time) (turnresult.Content, error)
}
