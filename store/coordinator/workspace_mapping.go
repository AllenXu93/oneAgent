package coordinator

import (
	"context"
	"errors"

	"github.com/AllenXu93/oneAgent/store"
)

func (s *Store) SetWorkspaceMapping(ctx context.Context, m store.WorkspaceMapping) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var base, current string
	err = tx.QueryRowContext(ctx, `SELECT m.gid,coalesce(o.gid,m.gid)
		FROM members m LEFT JOIN workspace_mappings o USING(machine,key)
		WHERE m.machine=? AND m.key=?`, m.Machine, m.Key).Scan(&base, &current)
	if err != nil {
		return err
	}
	if m.To == "" {
		m.To = base
	}
	if current == m.To {
		return nil
	}
	if current != m.From {
		return errors.New("workspace mapping changed; reload and try again")
	}
	if m.To == base {
		_, err = tx.ExecContext(ctx, "DELETE FROM workspace_mappings WHERE machine=? AND key=?", m.Machine, m.Key)
	} else {
		var exists, occupied bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM groups WHERE id=?),
			EXISTS(SELECT 1 FROM members m LEFT JOIN workspace_mappings o USING(machine,key)
			WHERE m.machine=? AND coalesce(o.gid,m.gid)=?)`, m.To, m.Machine, m.To).Scan(&exists, &occupied)
		if err != nil {
			return err
		}
		if !exists || occupied {
			return errors.New("target workspace is missing or already has a directory mapping for this machine")
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO workspace_mappings(machine,key,gid) VALUES(?,?,?)
			ON CONFLICT(machine,key) DO UPDATE SET gid=excluded.gid`, m.Machine, m.Key, m.To)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
