package postgres

import (
	"context"
	"errors"

	"github.com/AllenXu93/oneAgent/store"
)

func (s *Store) SetWorkspaceMapping(ctx context.Context, m store.WorkspaceMapping) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	var base string
	if err = tx.QueryRow(ctx, "SELECT workspace_id FROM workspace_members WHERE machine=$1 AND key=$2", m.Machine, m.Key).Scan(&base); err != nil {
		return err
	}
	if m.To == "" {
		m.To = base
	}
	// Serialize with other mappings into the same group and with legacy merges.
	rows, err := tx.Query(ctx, "SELECT id FROM workspaces WHERE id=ANY($1) ORDER BY id FOR UPDATE", []string{base, m.From, m.To})
	if err != nil {
		return err
	}
	var exists bool
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		exists = exists || id == m.To
	}
	if err = rows.Err(); err != nil {
		return err
	}
	var currentBase, current string
	err = tx.QueryRow(ctx, `SELECT m.workspace_id,coalesce(o.workspace_id,m.workspace_id)
		FROM workspace_members m LEFT JOIN workspace_mappings o USING(machine,key)
		WHERE m.machine=$1 AND m.key=$2 FOR UPDATE OF m`, m.Machine, m.Key).Scan(&currentBase, &current)
	if err != nil {
		return err
	}
	if currentBase != base {
		return errors.New("workspace mapping changed; reload and try again")
	}
	if current == m.To {
		return nil
	}
	if current != m.From {
		return errors.New("workspace mapping changed; reload and try again")
	}
	if m.To == base {
		_, err = tx.Exec(ctx, "DELETE FROM workspace_mappings WHERE machine=$1 AND key=$2", m.Machine, m.Key)
	} else {
		var occupied bool
		err = tx.QueryRow(ctx, `SELECT EXISTS(
			SELECT 1 FROM workspace_members m LEFT JOIN workspace_mappings o USING(machine,key)
			WHERE m.machine=$1 AND coalesce(o.workspace_id,m.workspace_id)=$2
		)`, m.Machine, m.To).Scan(&occupied)
		if err != nil {
			return err
		}
		if !exists || occupied {
			return errors.New("target workspace is missing or already has a directory mapping for this machine")
		}
		_, err = tx.Exec(ctx, `INSERT INTO workspace_mappings(machine,key,workspace_id) VALUES($1,$2,$3)
			ON CONFLICT(machine,key) DO UPDATE SET workspace_id=excluded.workspace_id`, m.Machine, m.Key, m.To)
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
