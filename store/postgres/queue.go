package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/AllenXu93/oneAgent/store"
	"github.com/jackc/pgx/v5"
)

// Enqueue adds a command for a machine's daemon.
func (s *Store) Enqueue(ctx context.Context, machine string, payload any) (int64, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	if command, ok := payload.(store.Command); ok && command.RequestKey != "" {
		return s.enqueueOnce(ctx, machine, command.RequestKey, data)
	}
	var id int64
	err = s.pool.QueryRow(ctx, `INSERT INTO commands (machine, payload) VALUES ($1, $2::jsonb) RETURNING id`, machine, string(data)).Scan(&id)
	return id, err
}

// Claim takes the machine's oldest pending command, if any. A claimed command is never
// retried: running an agent task twice is worse than reporting it as unknown.
func (s *Store) Claim(ctx context.Context, machine string) (int64, []byte, error) {
	var id int64
	var payload []byte
	err := s.pool.QueryRow(ctx, `
		UPDATE commands SET claimed_at = now() WHERE id = (
			SELECT id FROM commands
			WHERE machine = $1 AND claimed_at IS NULL AND created_at > now() - interval '`+commandTTL+`'
			ORDER BY id FOR UPDATE SKIP LOCKED LIMIT 1)
		RETURNING id, payload::text`, machine).Scan(&id, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, nil
	}
	return id, payload, err
}

// Finish records a command's result.
func (s *Store) Finish(ctx context.Context, id int64, output, failure string) error {
	raw := strings.ToValidUTF8(strings.ReplaceAll(output, "\x00", ""), "�")
	_, err := s.pool.Exec(ctx, `UPDATE commands SET finished_at = now(),
		output = CASE WHEN payload->>'kind' IN ('handoff-scan','handoff-capture') THEN $4 ELSE $2 END,
		error = $3 WHERE id = $1`, id, clean(output), clean(failure), raw)
	return err
}

// Result returns a command's result, with done false until it has finished.
func (s *Store) Result(ctx context.Context, id int64) (output, failure string, done bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT output, error, finished_at IS NOT NULL FROM commands WHERE id = $1`, id).Scan(&output, &failure, &done)
	return output, failure, done, err
}

func (s *Store) DiscardQueueRead(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM commands WHERE id = $1 AND payload->>'kind' = 'queue'`, id)
	return err
}
