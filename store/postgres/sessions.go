package postgres

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/jackc/pgx/v5"
)

// The status of a session nobody manages is worked out after the query, from its state.
// Use the latest stored transcript event for existing and newly uploaded
// sessions. Files with no timestamped events still carry their metadata time.
const sessionActivity = `COALESCE(GREATEST(s.activity_at, (SELECT e.ts FROM events e
	WHERE e.machine = s.machine AND e.engine = s.engine AND e.native_id = s.native_id AND e.ts IS NOT NULL
	ORDER BY e.ts DESC LIMIT 1)), s.updated_at)`
const sessionTitle = `COALESCE(NULLIF(custom_title, ''), title)`
const sessionColumns = `machine, engine, native_id, cwd, parent, ` + sessionTitle + `, started_at, ` + sessionActivity + `, COALESCE(managed_id, ''), state, COALESCE(status, ''), model, effort, owner, workspace, workspace_id, archived, parent_thread_id, agent_path, project_id, project_name, project_path, is_worktree, custom_title, title, updated_at, incomplete_reason`

func scanSession(row pgx.Row, extra ...any) (store.Session, error) {
	var out store.Session
	var metadataUpdated time.Time
	fields := []any{&out.Machine, &out.Engine, &out.NativeID, &out.CWD, &out.Parent, &out.Title, &out.Started, &out.Updated, &out.ManagedID, &out.State, &out.Status, &out.Model, &out.Effort, &out.Owner, &out.Workspace, &out.WorkspaceID, &out.Archived, &out.ParentThreadID, &out.AgentPath, &out.ProjectID, &out.ProjectName, &out.ProjectPath, &out.IsWorktree, &out.CustomTitle, &out.OriginalTitle, &metadataUpdated, &out.IncompleteReason}
	err := row.Scan(append(fields, extra...)...)
	out.Address = out.Ref.String()
	if out.CustomTitle == "" {
		out.OriginalTitle = ""
	}
	out.Status = store.NormalizeStatus(out.Status)
	if out.Status == "" {
		out.Status = store.CollectedStatus(out.State, metadataUpdated, time.Now())
	}
	if out.Status == store.StatusIncomplete && out.IncompleteReason == "" {
		out.IncompleteReason = store.CollectedReason(out.State, metadataUpdated, time.Now())
	}
	return out, err
}

// ListSessions returns sessions, newest first, optionally for one machine.
func (s *Store) ListSessions(ctx context.Context, machine string, limit int) ([]store.Session, error) {
	query := `SELECT ` + sessionColumns + ` FROM sessions s
		WHERE parent = '' AND ($1 = '' OR machine = $1) ORDER BY ` + sessionActivity + ` DESC`
	args := []any{machine}
	if limit > 0 {
		query += ` LIMIT $2`
		args = append(args, limit)
	}
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sessions := []store.Session{}
	for rows.Next() {
		session, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, session)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	s.placeWorkspaces(ctx, sessions)
	return sessions, nil
}

// SearchSessions finds sessions whose title, message text or tool output contains
// the query, newest first.
func (s *Store) SearchSessions(ctx context.Context, opts store.SearchOptions) ([]store.Session, error) {
	prefix := ""
	if opts.CWD != "" {
		prefix = strings.TrimSuffix(opts.CWD, "/") + "/"
	}
	query := `SELECT ` + sessionColumns + ` FROM sessions s
		WHERE parent = ''
		AND ($1 = '' OR machine = $1)
		AND ($2 = '' OR engine = $2)
		AND ($3 = '' OR cwd = $3 OR left(cwd, length($4)) = $4)
		AND (strpos(lower(` + sessionTitle + `), lower($5)) > 0 OR (s.owner = '' AND EXISTS (
			SELECT 1 FROM events e
			WHERE e.machine = s.machine AND e.engine = s.engine AND e.native_id = s.native_id
			AND (strpos(lower(e.body), lower($5)) > 0 OR strpos(lower(e.output), lower($5)) > 0))))
		ORDER BY updated_at DESC`
	args := []any{opts.Machine, opts.Engine, opts.CWD, prefix, opts.Query}
	if opts.Limit > 0 {
		query += fmt.Sprintf(` LIMIT $%d`, len(args)+1)
		args = append(args, opts.Limit)
	}
	return s.querySessions(ctx, query, args)
}

// QuerySessions filters and limits in the database, so a list of a few rows from a large
// fleet stays small. The active clause is store.Session.IsActive over stored columns:
// a stored status wins, and a session without one takes its status from its state.
func (s *Store) QuerySessions(ctx context.Context, q store.SessionQuery) ([]store.Session, int, error) {
	var args []any
	arg := func(value any) string {
		args = append(args, value)
		return fmt.Sprintf("$%d", len(args))
	}
	where := `parent = ''`
	if q.LinkID != "" {
		id := arg(q.LinkID)
		where += ` AND (native_id = ` + id + ` OR managed_id = ` + id + ` OR (engine || ':' || native_id) = ` + id + ` OR (machine || ':' || engine || ':' || native_id) = ` + id + `)`
	}
	if q.Machine != "" {
		where += ` AND machine = ` + arg(q.Machine)
	}
	if len(q.Machines) != 0 {
		where += ` AND machine = ANY(` + arg(q.Machines) + `)`
	}
	if q.Engine != "" {
		where += ` AND engine = ` + arg(q.Engine)
	}
	if q.CWD != "" {
		dir := path.Clean(q.CWD)
		where += ` AND (cwd = ` + arg(dir) + ` OR starts_with(cwd, ` + arg(strings.TrimSuffix(dir, "/")+"/") + `))`
	}
	if q.Workspace != "" {
		where += ` AND workspace = ` + arg(q.Workspace)
	}
	if q.WorkspaceID != "" {
		where += ` AND workspace_id = ` + arg(q.WorkspaceID)
	}
	if q.Managed {
		where += ` AND managed_id IS NOT NULL`
	}
	switch {
	case q.ParentThreadID != "":
		where += ` AND parent_thread_id = ` + arg(q.ParentThreadID)
	case q.Archived:
		where += ` AND archived`
	default:
		where += ` AND NOT archived`
	}
	if q.Active {
		where += ` AND (status = ANY(` + arg(append(store.StoredWords(store.StatusInProgress), store.StatusHeld)) + `)
			OR (state = ` + arg(engine.StateAsking) + ` AND COALESCE(status, '') = '' AND incomplete_reason = '')
			OR (status = ANY(` + arg(store.StoredWords(store.StatusIncomplete)) + `) AND
				(incomplete_reason = ` + arg(store.ReasonInputRequired) + ` OR (incomplete_reason = '' AND state = ` + arg(engine.StateAsking) + `)))
			OR (COALESCE(status, '') = '' AND state = ` + arg(engine.StateRunning) + `)
			OR (COALESCE(status, '') = '' AND state = ` + arg(engine.StateOpen) + ` AND updated_at >= ` + arg(time.Now().Add(-store.ActiveWindow)) + `))`
	}
	if q.Query != "" {
		where += ` AND strpos(lower(concat_ws(chr(31), ` + sessionTitle + `, cwd, workspace, model, status,
			machine, engine, native_id, agent_path, project_id, project_name, project_path)), lower(` + arg(q.Query) + `)) > 0`
	}
	var total int
	if err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM sessions s WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	const refOrder = `(machine || ':' || engine || ':' || native_id) COLLATE "C"`
	if p := q.After; p != nil {
		at := arg(p.Updated)
		where += ` AND (` + sessionActivity + ` < ` + at + ` OR (` + sessionActivity + ` = ` + at + ` AND
			` + refOrder + ` > ` + arg(p.Ref.String()) + `))`
	}
	query := `SELECT ` + sessionColumns + ` FROM sessions s WHERE ` + where + ` ORDER BY ` + sessionActivity + ` DESC, ` + refOrder
	if q.Limit > 0 {
		query += ` LIMIT ` + arg(q.Limit)
	}
	sessions, err := s.querySessions(ctx, query, args)
	return sessions, total, err
}

// querySessions runs a query that selects sessionColumns.
func (s *Store) querySessions(ctx context.Context, query string, args []any) ([]store.Session, error) {
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sessions := []store.Session{}
	for rows.Next() {
		session, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, session)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	s.placeWorkspaces(ctx, sessions)
	return sessions, nil
}

// placeWorkspaces groups a row by the workspace its directory belongs to when
// the row predates the daemon that reported one: an older upload has no
// workspace columns, and the phone would show the session under a directory.
func (s *Store) placeWorkspaces(ctx context.Context, sessions []store.Session) {
	missing := false
	for i := range sessions {
		if sessions[i].WorkspaceID == "" && sessions[i].CWD != "" {
			missing = true
			break
		}
	}
	if !missing {
		return
	}
	rows, err := s.pool.Query(ctx, `SELECT machine, key, name, path FROM workspace_members WHERE path <> ''`)
	if err != nil {
		return
	}
	byMachine := map[string][]memberPath{}
	for rows.Next() {
		var machine string
		var member memberPath
		if err = rows.Scan(&machine, &member.key, &member.name, &member.path); err != nil {
			rows.Close()
			return
		}
		byMachine[machine] = append(byMachine[machine], member)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return
	}
	// The deepest directory wins, so a workspace inside another one keeps its
	// own sessions.
	for _, members := range byMachine {
		sort.Slice(members, func(a, b int) bool { return len(members[a].path) > len(members[b].path) })
	}
	for i := range sessions {
		row := &sessions[i]
		if row.WorkspaceID != "" {
			continue
		}
		for _, member := range byMachine[row.Machine] {
			if store.UnderDir(row.CWD, member.path) {
				row.WorkspaceID = member.key
				if row.Workspace == "" {
					row.Workspace = member.name
				}
				break
			}
		}
	}
}

// GetSession returns one session.
func (s *Store) GetSession(ctx context.Context, ref store.Ref) (store.Session, error) {
	session, err := scanSession(s.pool.QueryRow(ctx, `SELECT `+sessionColumns+` FROM sessions s
		WHERE machine = $1 AND engine = $2 AND native_id = $3`, ref.Machine, ref.Engine, ref.NativeID))
	if errors.Is(err, pgx.ErrNoRows) {
		return session, fmt.Errorf("no session %s in the database", ref)
	}
	return session, err
}
