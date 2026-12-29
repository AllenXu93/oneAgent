package streamproto

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/AllenXu93/oneAgent/engine"
)

// HistoryBase describes a full-view window held across a disconnect. The
// cursor alone cannot detect edits to existing events (e.g. late attachments).
type HistoryBase struct {
	Cursor int64  `json:"cursor"`
	First  string `json:"first"`
	Count  int    `json:"count"`
	Digest string `json:"digest"`
}

func NewHistoryBase(cursor int64, events []engine.Event) *HistoryBase {
	if cursor <= 0 || len(events) == 0 || len(events) > MaxWatchTail || events[0].MessageID == "" {
		return nil
	}
	h := sha256.New()
	enc := json.NewEncoder(h)
	for i := range events {
		if err := enc.Encode(&events[i]); err != nil {
			return nil
		}
	}
	return &HistoryBase{Cursor: cursor, First: events[0].MessageID, Count: len(events), Digest: hex.EncodeToString(h.Sum(nil))}
}
