package local

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// The media map of a native file is rebuilt by parsing the whole file, which
// is slow on the long sessions people keep. It only changes when the file
// grows, so the last scan is kept here: a daemon restart resumes instead of
// re-reading every session from the start.
const conversationMediaSchema = `
CREATE TABLE IF NOT EXISTS conversation_media (
	ref TEXT PRIMARY KEY,
	scanned INTEGER NOT NULL,
	text TEXT NOT NULL
);`

// MediaEntry is one user message whose native text carries images.
type MediaEntry struct {
	Offset int64  `json:"o"`
	Index  int32  `json:"i"`
	Text   string `json:"t"`
}

// LoadConversationMedia returns the last scan of a native session's file.
func (s *Store) LoadConversationMedia(ctx context.Context, ref string) (int64, map[[2]int64]string, bool, error) {
	var scanned int64
	var text string
	err := s.readDB.QueryRowContext(ctx, `SELECT scanned, text FROM conversation_media WHERE ref = ?`, ref).Scan(&scanned, &text)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil, false, nil
	}
	if err != nil {
		return 0, nil, false, err
	}
	var entries []MediaEntry
	if err = json.Unmarshal([]byte(text), &entries); err != nil {
		return 0, nil, false, err
	}
	out := make(map[[2]int64]string, len(entries))
	for _, e := range entries {
		out[[2]int64{e.Offset, int64(e.Index)}] = e.Text
	}
	return scanned, out, true, nil
}

// SaveConversationMedia keeps a scan for the next process. One oversized
// session must not make the state directory grow without bound.
func (s *Store) SaveConversationMedia(ctx context.Context, ref string, scanned int64, text map[[2]int64]string) error {
	return s.saveConversationMedia(ctx, ref, scanned, text, nil, 0)
}

// SaveConversationMediaAtGeneration drops results from a reader that raced a
// native transcript replacement.
func (s *Store) SaveConversationMediaAtGeneration(ctx context.Context, key Key, generation, scanned int64, text map[[2]int64]string) error {
	return s.saveConversationMedia(ctx, key.Engine+":"+key.NativeID, scanned, text, &key, generation)
}

func (s *Store) saveConversationMedia(ctx context.Context, ref string, scanned int64, text map[[2]int64]string, key *Key, generation int64) error {
	entries := make([]MediaEntry, 0, len(text))
	for key, value := range text {
		entries = append(entries, MediaEntry{Offset: key[0], Index: int32(key[1]), Text: value})
	}
	data, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	if len(data) > 4<<20 {
		return nil
	}
	if key != nil {
		_, err = s.db.ExecContext(ctx, `INSERT INTO conversation_media (ref, scanned, text)
			SELECT ?, ?, ? WHERE NOT EXISTS (
				SELECT 1 FROM sessions WHERE engine = ? AND native_id = ? AND (source_generation <> ? OR excluded <> 0)
			)
			ON CONFLICT (ref) DO UPDATE SET scanned = excluded.scanned, text = excluded.text
			WHERE excluded.scanned > conversation_media.scanned
			   OR (excluded.scanned = conversation_media.scanned AND length(excluded.text) >= length(conversation_media.text))`,
			ref, scanned, string(data), key.Engine, key.NativeID, generation)
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO conversation_media (ref, scanned, text) VALUES (?, ?, ?)
		ON CONFLICT (ref) DO UPDATE SET scanned = excluded.scanned, text = excluded.text
		WHERE excluded.scanned > conversation_media.scanned
		   OR (excluded.scanned = conversation_media.scanned AND length(excluded.text) >= length(conversation_media.text))`,
		ref, scanned, string(data))
	return err
}
