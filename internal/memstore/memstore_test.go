package memstore

import (
	"context"
	"testing"

	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/store"
)

func TestDeleteSessionBeforeZeroClearsSummaryAssetIndex(t *testing.T) {
	s := New()
	ctx := context.Background()
	ref := store.Ref{Machine: "mac-r65", Engine: "codex", NativeID: "del-zero-index"}
	asset := turnresult.Asset{
		ID: "img_r65_idx_01", Name: "a.png", MIME: "image/png",
		Version: "deadbeef", Status: "ready", Size: 10,
	}
	if err := s.PutTurnSummaryAt(ctx, ref, "turn_r65_01", turnresult.Reply{
		Images: []turnresult.Asset{asset},
	}, 0); err != nil {
		t.Fatal(err)
	}
	if len(s.resultSummaryTurnsByAsset) != 1 {
		t.Fatalf("expected 1 reverse-index entry before delete, got %d", len(s.resultSummaryTurnsByAsset))
	}
	if err := s.DeleteSessionBefore(ctx, ref, 0); err != nil {
		t.Fatal(err)
	}
	if len(s.resultSummaryTurnsByAsset) != 0 {
		t.Fatalf("DeleteSessionBefore(ref, 0) leaked resultSummaryTurnsByAsset entries: %+v", s.resultSummaryTurnsByAsset)
	}
	if _, found, err := s.LookupTurnSummaryAsset(ctx, ref, asset.ID); err != nil || found {
		t.Fatalf("expected LookupTurnSummaryAsset miss after delete, got found=%v err=%v", found, err)
	}
}
