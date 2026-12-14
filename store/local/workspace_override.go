package local

import (
	"context"
	"strings"
	"time"
)

// WorkspaceOverrideNone explicitly removes a session from all workspaces.
const WorkspaceOverrideNone = "none"

const workspaceOverrideSchema = `
CREATE TABLE IF NOT EXISTS session_workspace_overrides (
	session_key  TEXT PRIMARY KEY,
	workspace_id TEXT NOT NULL,
	updated_at   INTEGER NOT NULL
) WITHOUT ROWID;
`

// SetWorkspaceOverride sets or clears the explicit workspace assignment for a
// session. An empty workspaceID clears the override (restoring automatic
// matching); WorkspaceOverrideNone ("none") explicitly excludes the session from
// any workspace; any other non-empty string pins it to that workspace ID.
func (s *Store) SetWorkspaceOverride(ctx context.Context, sessionKey, workspaceID string) error {
	sessionKey = strings.TrimSpace(sessionKey)
	if sessionKey == "" {
		return nil
	}
	workspaceID = strings.TrimSpace(workspaceID)
	if workspaceID == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM session_workspace_overrides WHERE session_key = ?`, sessionKey)
		return err
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO session_workspace_overrides (session_key, workspace_id, updated_at)
		VALUES (?, ?, ?)
		ON CONFLICT(session_key) DO UPDATE SET
			workspace_id = excluded.workspace_id,
			updated_at = excluded.updated_at`,
		sessionKey, workspaceID, time.Now().UTC().Unix())
	return err
}

// WorkspaceOverrides returns all explicit per-session workspace overrides keyed
// by session key.
func (s *Store) WorkspaceOverrides(ctx context.Context) (map[string]string, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT session_key, workspace_id FROM session_workspace_overrides`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var key, wsID string
		if err := rows.Scan(&key, &wsID); err != nil {
			return nil, err
		}
		out[key] = wsID
	}
	return out, rows.Err()
}
