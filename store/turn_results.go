package store

import (
	"context"
	"errors"

	"github.com/AllenXu93/oneAgent/turnresult"
)

var ErrTurnResultsUnavailable = errors.New("turn results API unavailable")
var ErrTransientResultGone = errors.New("command result is no longer pending")
var ErrRequestConflict = errors.New("request ID already used for another message")

// TurnImage binds one displayed image to the session that produced it. An
// empty TurnID is valid for native records with no trustworthy turn identity.
type TurnImage struct {
	Ref    Ref              `json:"ref"`
	TurnID string           `json:"turn_id,omitempty"`
	Asset  turnresult.Asset `json:"asset"`
	Data   []byte           `json:"data,omitempty"`
}

type TurnResultSink interface {
	PutTurnImage(context.Context, TurnImage) error
	PutTurnSummary(ctx context.Context, ref Ref, turn string, result turnresult.Reply) error
}

type TurnResultStore interface {
	TurnResultSink
	GetTurnImage(ctx context.Context, ref Ref, id string) (TurnImage, error)
	GetTurnSummary(ctx context.Context, ref Ref, turn string) (turnresult.Reply, error)
	ListTurnSummaries(ctx context.Context, ref Ref, turns []string) ([]turnresult.Update, error)
	PutImageUpload(ctx context.Context, machine, owner, id string, content turnresult.Content) error
	GetImageUpload(ctx context.Context, machine, owner, id string) (turnresult.Content, error)
}

type ImageUploadSource interface {
	GetImageUpload(ctx context.Context, machine, owner, id string) (turnresult.Content, error)
}

type MachineCommandFinisher interface {
	FinishForMachine(ctx context.Context, machine string, id int64, output, failure string) error
}

// TransientResultStore removes a read-only relay after its response has been delivered.
type TransientResultStore interface {
	ForgetTurnResult(ctx context.Context, id int64) error
}
