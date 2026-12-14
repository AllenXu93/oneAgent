package local

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

const (
	infoKey       = "info"
	modelCheckKey = "models_checked_at"
)

// MachineInfo returns the most recent local inventory, including after upload.
func (s *Store) MachineInfo(ctx context.Context) (store.MachineInfo, bool, error) {
	var info store.MachineInfo
	var data []byte
	err := s.readDB.QueryRowContext(ctx, `SELECT value FROM machine WHERE key = ?`, infoKey).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return info, false, nil
	}
	if err != nil {
		return info, false, err
	}
	err = json.Unmarshal(data, &info)
	return info, err == nil, err
}

// SetInfo records what this machine reports about itself, and marks it for upload when
// it differs from the last report.
func (s *Store) SetInfo(ctx context.Context, info store.MachineInfo) error {
	return s.SetInfoWithModelCheck(ctx, info, time.Time{})
}

// LastModelCheck tracks the latest model probe across daemon restarts.
func (s *Store) LastModelCheck(ctx context.Context) (time.Time, error) {
	var raw string
	err := s.readDB.QueryRowContext(ctx, `SELECT value FROM machine WHERE key = ?`, modelCheckKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339Nano, raw)
}

// SetInfoWithModelCheck records a completed model probe with its inventory.
// A zero time updates the inventory without advancing the probe schedule.
func (s *Store) SetInfoWithModelCheck(ctx context.Context, info store.MachineInfo, checked time.Time) error {
	info.Updated = time.Time{}
	data, err := json.Marshal(info)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO machine (key, value, dirty) VALUES (?1, ?2, 1)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value, dirty = 1 WHERE machine.value <> excluded.value`, infoKey, string(data))
		if err != nil || checked.IsZero() {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO machine (key,value) VALUES (?,?)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value`, modelCheckKey, checked.UTC().Format(time.RFC3339Nano))
		return err
	})
}

// PendingInfo returns the machine report if it has not been uploaded. The text is what
// InfoUploaded takes back.
func (s *Store) PendingInfo(ctx context.Context) (info store.MachineInfo, text string, err error) {
	err = s.readDB.QueryRowContext(ctx, `SELECT value FROM machine WHERE key = ? AND dirty = 1`, infoKey).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return info, "", nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(text), &info)
	}
	return info, text, err
}

// InfoUploaded records that the report PendingInfo gave reached the Sink.
func (s *Store) InfoUploaded(ctx context.Context, text string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE machine SET dirty = 0 WHERE key = ? AND value = ?`, infoKey, text)
	return err
}
