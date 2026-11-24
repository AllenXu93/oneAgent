package postgres

import (
	"bytes"
	"context"
	"errors"
	"io/fs"

	"github.com/AllenXu93/oneAgent/store"
	"github.com/jackc/pgx/v5"
)

func (s *Store) PutHandoff(ctx context.Context, kind, id string, data []byte) error {
	if kind == store.WorkspaceRulesKind {
		return fs.ErrInvalid
	}
	if data == nil {
		data = []byte{}
	}
	cmd, e := s.pool.Exec(ctx, "INSERT INTO handoff_documents(kind,id,body) VALUES($1,$2,$3) ON CONFLICT DO NOTHING", kind, id, data)
	if e != nil || cmd.RowsAffected() == 1 {
		return e
	}
	old, e := s.GetHandoff(ctx, kind, id)
	if e == nil && !bytes.Equal(old, data) {
		return errors.New("immutable handoff conflict")
	}
	return e
}

func (s *Store) CompareWorkspaceRules(ctx context.Context, id string, previous, next []byte) (bool, error) {
	var query string
	var params []any
	if previous == nil {
		query = "INSERT INTO handoff_documents(kind,id,body) VALUES($1,$2,$3) ON CONFLICT DO NOTHING"
		params = []any{store.WorkspaceRulesKind, id, next}
	} else {
		query = "UPDATE handoff_documents SET body=$3 WHERE kind=$1 AND id=$2 AND body=$4"
		params = []any{store.WorkspaceRulesKind, id, next, previous}
	}
	result, err := s.pool.Exec(ctx, query, params...)
	return err == nil && result.RowsAffected() == 1, err
}
func (s *Store) GetHandoff(ctx context.Context, kind, id string) ([]byte, error) {
	var b []byte
	e := s.pool.QueryRow(ctx, "SELECT body FROM handoff_documents WHERE kind=$1 AND id=$2", kind, id).Scan(&b)
	if errors.Is(e, pgx.ErrNoRows) {
		e = fs.ErrNotExist
	}
	return b, e
}
func (s *Store) ListHandoffs(ctx context.Context, kind string) ([]string, error) {
	rows, e := s.pool.Query(ctx, "SELECT id FROM handoff_documents WHERE kind=$1 ORDER BY id", kind)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
