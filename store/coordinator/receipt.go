package coordinator

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

func (s *Store) CommandReceipt(ctx context.Context, ref store.Ref, key string) (store.SendReceipt, error) {
	var output, failure string
	var done bool
	var created int64
	var command store.Command
	err := s.db.QueryRowContext(ctx, `SELECT output, failure, done, created,
        json_extract(body,'$.kind'), coalesce(json_extract(body,'$.engine'),''),
        coalesce(json_extract(body,'$.native_id'),''), coalesce(json_extract(body,'$.resume'),''),
        coalesce(json_extract(body,'$.fork'),0)
        FROM commands WHERE machine=? AND json_extract(body,'$.request_key')=?
        AND json_extract(body,'$.request_key')<>'' ORDER BY id LIMIT 1`, ref.Machine, key).
		Scan(&output, &failure, &done, &created, &command.Kind, &command.Engine, &command.NativeID, &command.Resume, &command.Fork)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (!command.MatchesReceipt(ref) || (!done && created <= time.Now().Add(-5*time.Minute).Unix()))) {
		return store.SendReceipt{State: store.SendUnknown}, nil
	}
	if err != nil {
		return store.SendReceipt{}, err
	}
	return store.CommandSendReceipt(output, failure, done), nil
}
