package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/AllenXu93/oneAgent/store"
	"github.com/jackc/pgx/v5"
)

// WriteMachine stores what a machine reports about itself.
func (s *Store) WriteMachine(ctx context.Context, machine string, info store.MachineInfo) error {
	data, err := json.Marshal(info)
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err = tx.Exec(ctx, `
		INSERT INTO machine_info (machine, info) VALUES ($1, $2::jsonb)
		ON CONFLICT (machine) DO UPDATE SET info = EXCLUDED.info, updated_at = now()`, machine, string(data)); err != nil {
		return err
	}
	// The report names the registry even for a workspace with no session yet, so
	// the app can merge it before anything runs there.
	for _, w := range info.Workspaces {
		if err = syncWorkspace(ctx, tx, machine, w.Key, w.Name, w.Path, w.Paths); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// ReadMachine returns what a machine last reported.
func (s *Store) ReadMachine(ctx context.Context, machine string) (store.MachineInfo, error) {
	var info store.MachineInfo
	var data []byte
	var updated time.Time
	err := s.pool.QueryRow(ctx, `SELECT info::text, updated_at FROM machine_info WHERE machine = $1`, machine).Scan(&data, &updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return info, fmt.Errorf("no information for machine %s: its daemon has not reported yet", machine)
	}
	if err == nil {
		err = json.Unmarshal(data, &info)
	}
	info.Updated = updated.UTC()
	return info, err
}

// Heartbeat marks the machine online.
func (s *Store) Heartbeat(ctx context.Context, machine string) error {
	_, err := s.pool.Exec(ctx, `
		WITH stale_results AS (
			DELETE FROM commands WHERE machine=$1 AND (payload->>'kind'='turn_result' OR payload->>'kind'='browse_dirs')
			AND created_at < now()-interval '5 minutes'
		)
		INSERT INTO machines (machine, last_seen) VALUES ($1, now())
		ON CONFLICT (machine) DO UPDATE SET last_seen = now()`, machine)
	return err
}

// Online reports whether the machine has sent a recent heartbeat.
func (s *Store) Online(ctx context.Context, machine string) (bool, error) {
	var online bool
	err := s.pool.QueryRow(ctx, `SELECT last_seen > now() - make_interval(secs => $2) FROM machines WHERE machine = $1`,
		machine, store.OfflineAfter.Seconds()).Scan(&online)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return online, err
}

// Machines lists every machine that has sent a heartbeat, most recently seen
// first.
func (s *Store) Machines(ctx context.Context) ([]store.MachineStatus, error) {
	rows, err := s.pool.Query(ctx, `SELECT machine, last_seen,
		last_seen > now() - make_interval(secs => $1) FROM machines ORDER BY last_seen DESC`,
		store.OfflineAfter.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.MachineStatus
	for rows.Next() {
		var m store.MachineStatus
		if err = rows.Scan(&m.Machine, &m.LastSeen, &m.Online); err != nil {
			return nil, err
		}
		m.LastSeen = m.LastSeen.UTC()
		out = append(out, m)
	}
	return out, rows.Err()
}
