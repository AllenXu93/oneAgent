package httpsink

import (
	"context"
	"errors"
	"net/http"

	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/store"
)

func (s *Sink) PutTurnImage(ctx context.Context, item store.TurnImage) error {
	return s.resultPost(ctx, "/v1/ingest/turn-images", item, nil)
}

func (s *Sink) PutTurnSummary(ctx context.Context, ref store.Ref, turn string, result turnresult.Reply) error {
	return s.PutTurnSummaryAt(ctx, ref, turn, result, 0)
}

func (s *Sink) PutTurnSummaryAt(ctx context.Context, ref store.Ref, turn string, result turnresult.Reply, sourceGeneration int64) error {
	return s.resultPost(ctx, "/v1/ingest/turn-results", struct {
		Ref              store.Ref        `json:"ref"`
		Turn             string           `json:"turn_id"`
		Result           turnresult.Reply `json:"result"`
		SourceGeneration int64            `json:"source_generation,omitempty"`
	}{ref, turn, result, sourceGeneration}, nil)
}

func (s *Sink) GetImageUpload(ctx context.Context, machine, owner, id string) (turnresult.Content, error) {
	var out turnresult.Content
	err := s.resultPost(ctx, "/v1/ingest/attachment", map[string]string{"machine": machine, "owner": owner, "id": id}, &out)
	return out, err
}

func (s *Sink) resultPost(ctx context.Context, path string, in, out any) error {
	err := s.post(ctx, path, in, out)
	var failure *requestError
	if errors.As(err, &failure) {
		switch failure.Status {
		case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
			return store.ErrTurnResultsUnavailable
		}
	}
	return err
}
