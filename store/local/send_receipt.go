package local

import (
	"context"
	"database/sql"
	"errors"

	"github.com/AllenXu93/oneAgent/store"
)

const sendReceiptSchema = `
CREATE TABLE IF NOT EXISTS local_send_receipts (
    request_key TEXT PRIMARY KEY,
    scope TEXT NOT NULL,
    digest TEXT NOT NULL,
    result TEXT NOT NULL DEFAULT '',
    failure TEXT NOT NULL DEFAULT '',
    finished INTEGER NOT NULL DEFAULT 0,
    started INTEGER NOT NULL DEFAULT (unixepoch())
);
`

// BeginSend atomically reserves the only attempt allowed to execute this local request.
func (s *Store) BeginSend(ctx context.Context, scope, key, digest string) (bool, error) {
	r, err := s.db.ExecContext(ctx, `INSERT INTO local_send_receipts (request_key, scope, digest)
        VALUES(?, ?, ?) ON CONFLICT DO NOTHING`, key, scope, digest)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	if err != nil || n > 0 {
		return n > 0, err
	}
	var previousScope, previousDigest string
	err = s.readDB.QueryRowContext(ctx, `SELECT scope, digest FROM local_send_receipts WHERE request_key=?`, key).
		Scan(&previousScope, &previousDigest)
	if err == nil && (previousScope != scope || previousDigest != digest) {
		return false, store.ErrRequestConflict
	}
	return false, err
}

func (s *Store) FinishSend(ctx context.Context, key string, receipt store.SendReceipt) error {
	_, err := s.db.ExecContext(ctx, `UPDATE local_send_receipts SET result=?,failure=?,finished=1
        WHERE request_key=?`, string(receipt.Result), receipt.Failure, key)
	return err
}

func (s *Store) SendReceipt(ctx context.Context, scope, key string) (store.SendReceipt, error) {
	var result, failure string
	var finished, stale bool
	err := s.readDB.QueryRowContext(ctx, `SELECT result,failure,finished,started < unixepoch() - 120
        FROM local_send_receipts WHERE request_key=? AND scope=?`, key, scope).Scan(&result, &failure, &finished, &stale)
	if errors.Is(err, sql.ErrNoRows) {
		return store.SendReceipt{State: store.SendUnknown}, nil
	}
	if err != nil {
		return store.SendReceipt{}, err
	}
	if !finished && stale {
		return store.SendReceipt{State: store.SendUnknown}, nil
	}
	return store.CommandSendReceipt(result, failure, finished), nil
}
