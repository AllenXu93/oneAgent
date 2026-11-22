package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AllenXu93/oneAgent/store"
)

const scheduleSchema = `
CREATE TABLE IF NOT EXISTS schedules (
	id text PRIMARY KEY, owner text NOT NULL, machine text NOT NULL, rule jsonb NOT NULL,
	next_at timestamptz, paused boolean NOT NULL DEFAULT false, deleted boolean NOT NULL DEFAULT false
);
CREATE INDEX IF NOT EXISTS schedules_due ON schedules(next_at) WHERE NOT paused AND NOT deleted;
CREATE INDEX IF NOT EXISTS schedules_owner ON schedules(owner) WHERE NOT deleted;
CREATE TABLE IF NOT EXISTS schedule_runs (
	schedule text NOT NULL REFERENCES schedules(id), due_at timestamptz NOT NULL, command_id bigint,
	detail text NOT NULL DEFAULT '', PRIMARY KEY(schedule, due_at)
);
`

func (s *Store) CreateSchedule(ctx context.Context, rule store.Schedule) error {
	data, err := json.Marshal(rule)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO schedules(id,owner,machine,rule,next_at) VALUES($1,$2,$3,$4,$5)`,
		rule.ID, rule.Owner, rule.Machine, data, rule.NextAt)
	return err
}

type scheduleScanner interface {
	Scan(...any) error
}

func scanSchedule(row scheduleScanner) (store.Schedule, error) {
	var data []byte
	var next *time.Time
	var paused, deleted bool
	var rule store.Schedule
	if err := row.Scan(&data, &next, &paused, &deleted); err != nil {
		return rule, err
	}
	if err := json.Unmarshal(data, &rule); err != nil {
		return rule, err
	}
	rule.NextAt, rule.Paused, rule.Deleted = next, paused, deleted
	return rule, nil
}

func (s *Store) ListSchedules(ctx context.Context, owner string) ([]store.Schedule, error) {
	rows, err := s.pool.Query(ctx, `SELECT rule,next_at,paused,deleted FROM schedules
		WHERE owner=$1 AND NOT deleted ORDER BY (rule->>'starts_at')::timestamptz DESC, id`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rules := []store.Schedule{}
	for rows.Next() {
		rule, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		rules = append(rules, rule)
	}
	return rules, rows.Err()
}

func (s *Store) ChangeSchedule(ctx context.Context, owner, id, action string, allowed []string, now time.Time) (store.Schedule, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return store.Schedule{}, err
	}
	defer tx.Rollback(ctx)
	rule, err := scanSchedule(tx.QueryRow(ctx, `SELECT rule,next_at,paused,deleted FROM schedules
		WHERE id=$1 AND owner=$2 AND NOT deleted AND (cardinality($3::text[])=0 OR machine=ANY($3)) FOR UPDATE`,
		id, owner, allowed))
	if errors.Is(err, pgx.ErrNoRows) {
		return rule, store.ErrScheduleNotFound
	}
	if err != nil {
		return rule, err
	}
	switch action {
	case "pause":
		rule.Paused = true
	case "resume":
		if rule.Paused && rule.NextAt != nil && rule.NextAt.Before(now) {
			rule.NextAt = rule.After(now)
		}
		rule.Paused = false
	case "delete":
		rule.Deleted, rule.NextAt = true, nil
	default:
		return rule, errors.New("invalid schedule action")
	}
	_, err = tx.Exec(ctx, `UPDATE schedules SET next_at=$2, paused=$3, deleted=$4 WHERE id=$1`,
		id, rule.NextAt, rule.Paused, rule.Deleted)
	if err != nil {
		return rule, err
	}
	return rule, tx.Commit(ctx)
}

func (s *Store) ScheduleRuns(ctx context.Context, owner, id string, allowed []string, now time.Time) ([]store.ScheduleRun, error) {
	var exists bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schedules
		WHERE id=$1 AND owner=$2 AND NOT deleted AND (cardinality($3::text[])=0 OR machine=ANY($3)))`,
		id, owner, allowed).Scan(&exists)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, store.ErrScheduleNotFound
	}
	rows, err := s.pool.Query(ctx, `SELECT r.due_at, CASE
		WHEN r.command_id IS NULL THEN 'skipped'
		WHEN c.finished_at IS NOT NULL AND c.error <> '' THEN 'failed'
		WHEN c.finished_at IS NOT NULL THEN 'dispatched'
		WHEN c.claimed_at IS NULL AND c.created_at <= $2::timestamptz - interval '`+commandTTL+`' THEN 'expired'
		WHEN c.claimed_at IS NULL THEN 'queued'
		WHEN c.claimed_at <= $2::timestamptz - interval '5 minutes' THEN 'unknown'
		ELSE 'claiming' END,
		coalesce(nullif(r.detail,''),c.error,''),coalesce(c.output,'')
		FROM schedule_runs r LEFT JOIN commands c ON c.id=r.command_id
		WHERE r.schedule=$1 ORDER BY r.due_at DESC LIMIT 50`, id, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	runs := []store.ScheduleRun{}
	for rows.Next() {
		var run store.ScheduleRun
		if err = rows.Scan(&run.ScheduledAt, &run.State, &run.Detail, &run.Result); err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

func (s *Store) DispatchSchedules(ctx context.Context, allowed, owners []string, now time.Time) error {
	for range 50 {
		advanced, err := s.dispatchSchedule(ctx, allowed, owners, now)
		if err != nil || !advanced {
			return err
		}
	}
	return nil
}

// Advance the schedule and insert the shared command in one transaction. A
// gateway restart or a second gateway cannot publish the same occurrence twice.
func (s *Store) dispatchSchedule(ctx context.Context, allowed, owners []string, now time.Time) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	rule, err := scanSchedule(tx.QueryRow(ctx, `SELECT j.rule,j.next_at,j.paused,j.deleted
		FROM schedules j LEFT JOIN machines m ON m.machine=j.machine
		WHERE NOT j.paused AND NOT j.deleted AND j.next_at <= $1
		AND (cardinality($2::text[])=0 OR j.machine=ANY($2))
		AND j.owner=ANY($5::text[]) AND (j.next_at <= $3 OR m.last_seen > $4)
		ORDER BY j.next_at,j.id LIMIT 1 FOR UPDATE OF j SKIP LOCKED`,
		now, allowed, now.Add(-store.ScheduleGrace), now.Add(-store.OfflineAfter), owners))
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var commandID *int64
	detail := ""
	if !rule.NextAt.After(now.Add(-store.ScheduleGrace)) {
		detail = "dispatch window elapsed"
	} else {
		command, why, err := scheduleCommand(ctx, tx, rule)
		if err != nil {
			return false, err
		}
		if why != "" {
			detail = why
		} else {
			command.Version = command.RequiredVersion()
			data, err := json.Marshal(command)
			if err != nil {
				return false, err
			}
			var id int64
			err = tx.QueryRow(ctx, `INSERT INTO commands(machine,payload,created_at) VALUES($1,$2,$3) RETURNING id`,
				rule.Machine, data, now).Scan(&id)
			if err != nil {
				return false, err
			}
			commandID = &id
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO schedule_runs(schedule,due_at,command_id,detail) VALUES($1,$2,$3,$4)`,
		rule.ID, rule.NextAt, commandID, detail); err != nil {
		return false, err
	}
	if _, err = tx.Exec(ctx, `UPDATE schedules SET next_at=$2 WHERE id=$1`, rule.ID, rule.After(now)); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

func scheduleCommand(ctx context.Context, tx pgx.Tx, rule store.Schedule) (store.Command, string, error) {
	if rule.Session == "" {
		return store.Command{Kind: "run", Engine: rule.Engine, Workspace: rule.Workspace, Prompt: rule.Prompt}, "", nil
	}
	ref, err := store.ParseRef(rule.Session)
	if err != nil || rule.Machine != ref.Machine {
		return store.Command{}, "invalid session reference", nil
	}
	var managed, cwd string
	var archived bool
	err = tx.QueryRow(ctx, `SELECT coalesce(managed_id,''),cwd,archived
		FROM sessions WHERE machine=$1 AND engine=$2 AND native_id=$3`,
		ref.Machine, ref.Engine, ref.NativeID).Scan(&managed, &cwd, &archived)
	if errors.Is(err, pgx.ErrNoRows) || archived {
		return store.Command{}, "target session is missing or archived", nil
	}
	if err != nil {
		return store.Command{}, "", err
	}
	if managed != "" {
		return store.Command{Kind: "send", ID: managed, Text: rule.Prompt, Queue: true}, "", nil
	}
	if cwd == "" {
		return store.Command{}, "target session has no working directory", nil
	}
	return store.Command{Kind: "run", Engine: ref.Engine, Resume: ref.NativeID, CWD: cwd, Prompt: rule.Prompt}, "", nil
}
