package memstore

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/turnresult"
)

type resultImageKey struct {
	ref store.Ref
	id  string
}
type resultUploadKey struct{ machine, owner, id string }
type resultUpload struct {
	content turnresult.Content
	expires time.Time
}

func (s *Store) PutTurnImage(_ context.Context, item store.TurnImage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := resultImageKey{item.Ref, item.Asset.ID}
	if old, ok := s.resultImages[key]; ok {
		if len(old.Data) > 0 {
			item.Data, item.Asset = old.Data, old.Asset
		}
		if item.TurnID == "" {
			item.TurnID = old.TurnID
		}
	}
	s.resultImages[key] = item
	return nil
}

func (s *Store) GetTurnImage(_ context.Context, ref store.Ref, id string) (store.TurnImage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.resultImages[resultImageKey{ref, id}]
	if !ok {
		return item, turnresult.ErrNotFound
	}
	return item, nil
}

func (s *Store) PutTurnSummary(_ context.Context, ref store.Ref, turn string, reply turnresult.Reply) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resultSummaries[resultImageKey{ref, turn}] = reply
	return nil
}

func (s *Store) GetTurnSummary(_ context.Context, ref store.Ref, turn string) (turnresult.Reply, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, ok := s.resultSummaries[resultImageKey{ref, turn}]
	if !ok {
		return res, turnresult.ErrNotFound
	}
	return res, nil
}

func (s *Store) ListTurnSummaries(_ context.Context, ref store.Ref, turns []string) ([]turnresult.Update, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []turnresult.Update
	for k, v := range s.resultSummaries {
		if k.ref == ref && slices.Contains(turns, k.id) {
			out = append(out, turnresult.Update{TurnID: k.id, Result: v})
		}
	}
	slices.SortFunc(out, func(a, b turnresult.Update) int { return strings.Compare(a.TurnID, b.TurnID) })
	return out, nil
}

func (s *Store) PutImageUpload(_ context.Context, machine, owner, id string, content turnresult.Content) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resultUploads[resultUploadKey{machine, owner, id}] = resultUpload{content, time.Now().Add(24 * time.Hour)}
	return nil
}

func (s *Store) GetImageUpload(_ context.Context, machine, owner, id string) (turnresult.Content, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	up, ok := s.resultUploads[resultUploadKey{machine, owner, id}]
	if !ok || time.Now().After(up.expires) {
		return turnresult.Content{}, turnresult.ErrNotFound
	}
	return up.content, nil
}

func (s *Store) FinishForMachine(_ context.Context, machine string, id int64, output, failure string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id < 1 || id > int64(len(s.commands)) {
		return turnresult.ErrNotFound
	}
	c := s.commands[id-1]
	if c.machine != machine || !c.claimed || c.done {
		return turnresult.ErrNotFound
	}
	c.output, c.failure, c.done = output, failure, true
	return nil
}

func (s *Store) ForgetTurnResult(_ context.Context, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id > 0 && id <= int64(len(s.commands)) {
		c := s.commands[id-1]
		c.output, c.failure = "", ""
	}
	return nil
}
