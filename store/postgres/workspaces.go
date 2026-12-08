package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/AllenXu93/oneAgent/store"
	"github.com/jackc/pgx/v5"
)

// syncWorkspace records one machine workspace in its server workspace. The
// server ID is stable per key, but a key already merged into another workspace
// keeps that one, so a repeat report does not split it apart again.
func syncWorkspace(ctx context.Context, tx pgx.Tx, machine, key, name, path string, paths []string) error {
	if machine == "" || key == "" {
		return nil
	}
	id := ""
	err := tx.QueryRow(ctx, `SELECT workspace_id FROM workspace_members WHERE key = $1 LIMIT 1`, key).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		id, err = store.WorkspaceIDFor(key), nil
	}
	if err != nil {
		return err
	}
	if name == "" {
		name = key
	}
	if _, err = tx.Exec(ctx, `
		INSERT INTO workspaces (id, name, repo) VALUES ($1, $2, $3)
		ON CONFLICT (id) DO NOTHING`, id, clean(name), store.WorkspaceRepo(key)); err != nil {
		return err
	}
	pathsJSON := "[]"
	if len(paths) > 0 {
		cleaned := make([]string, 0, len(paths))
		for _, p := range paths {
			if cp := clean(p); cp != "" {
				cleaned = append(cleaned, cp)
			}
		}
		if encoded, err := json.Marshal(cleaned); err == nil {
			pathsJSON = string(encoded)
		}
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO workspace_members (machine, key, workspace_id, name, path, paths)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb)
		ON CONFLICT (machine, key) DO UPDATE SET
			workspace_id = EXCLUDED.workspace_id,
			name = CASE WHEN EXCLUDED.name = '' THEN workspace_members.name ELSE EXCLUDED.name END,
			path = CASE WHEN EXCLUDED.path = '' THEN workspace_members.path ELSE EXCLUDED.path END,
			paths = CASE WHEN jsonb_array_length(EXCLUDED.paths) = 0 THEN workspace_members.paths ELSE EXCLUDED.paths END,
			updated_at = now()`, machine, key, id, clean(name), clean(path), pathsJSON)
	return err
}

func (s *Store) WorkspaceGroups(ctx context.Context) ([]store.WorkspaceGroup, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT w.id, w.name, w.repo, m.machine, m.key, m.name, m.path, m.paths, m.mapped
		FROM workspaces w LEFT JOIN (
			SELECT m.*, coalesce(o.workspace_id, m.workspace_id) AS effective_id, o.workspace_id IS NOT NULL AS mapped
			FROM workspace_members m LEFT JOIN workspace_mappings o USING(machine, key)
		) m ON m.effective_id = w.id
		ORDER BY w.name, w.id, m.machine, m.key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []store.WorkspaceGroup{}
	index := map[string]int{}
	for rows.Next() {
		var id, name, repo string
		var machine, key, memberName, memberPath *string
		var memberPaths []byte
		var mapped *bool
		if err = rows.Scan(&id, &name, &repo, &machine, &key, &memberName, &memberPath, &memberPaths, &mapped); err != nil {
			return nil, err
		}
		i, ok := index[id]
		if !ok {
			i = len(out)
			index[id] = i
			out = append(out, store.WorkspaceGroup{ID: id, Name: name, Repo: repo, Members: []store.WorkspaceRef{}})
		}
		if machine != nil && key != nil {
			var parsedPaths []string
			if len(memberPaths) > 0 {
				_ = json.Unmarshal(memberPaths, &parsedPaths)
			}
			out[i].Members = append(out[i].Members, store.WorkspaceRef{
				Machine: *machine, Key: *key, Name: deref(memberName), Path: deref(memberPath), Paths: parsedPaths, Mapped: mapped != nil && *mapped,
			})
		}
	}
	return out, rows.Err()
}

func (s *Store) MergeWorkspaces(ctx context.Context, ids []string, name string) (store.WorkspaceGroup, error) {
	ids = distinctIDs(ids)
	// A single ID with a name names that workspace instead of merging: the
	// desktop uses it for "new multi-machine workspace".
	if len(ids) == 0 || (len(ids) == 1 && strings.TrimSpace(name) == "") {
		return store.WorkspaceGroup{}, errors.New("merge needs two workspaces, or a name for one")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return store.WorkspaceGroup{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	parent := map[string]string{}
	rows, err := tx.Query(ctx, `SELECT id, name, repo FROM workspaces WHERE id = ANY($1) ORDER BY id FOR UPDATE`, ids)
	if err != nil {
		return store.WorkspaceGroup{}, err
	}
	for rows.Next() {
		var id, name, repo string
		if err = rows.Scan(&id, &name, &repo); err != nil {
			rows.Close()
			return store.WorkspaceGroup{}, err
		}
		parent[id] = repo
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return store.WorkspaceGroup{}, err
	}
	target := ids[0]
	targetRepo, ok := parent[target]
	if !ok {
		return store.WorkspaceGroup{}, fmt.Errorf("workspace %s not found", target)
	}
	for _, id := range ids[1:] {
		repo, ok := parent[id]
		if !ok {
			return store.WorkspaceGroup{}, fmt.Errorf("workspace %s not found", id)
		}
		if repo != targetRepo {
			return store.WorkspaceGroup{}, fmt.Errorf("workspace %s has git address %q, %s has %q", id, repo, target, targetRepo)
		}
	}
	if len(ids) > 1 {
		var mapped bool
		err = tx.QueryRow(ctx, `SELECT EXISTS(
			SELECT 1 FROM workspace_mappings o JOIN workspace_members m USING(machine,key)
			WHERE o.workspace_id = ANY($1) OR m.workspace_id = ANY($1)
		)`, ids).Scan(&mapped)
		if err != nil {
			return store.WorkspaceGroup{}, err
		}
		if mapped {
			return store.WorkspaceGroup{}, errors.New("remove explicit workspace mappings before merging these groups")
		}
		if _, err = tx.Exec(ctx, `
			UPDATE workspace_members SET workspace_id = $1, updated_at = now()
			WHERE workspace_id = ANY($2)`, target, ids[1:]); err != nil {
			return store.WorkspaceGroup{}, err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM workspaces WHERE id = ANY($1)`, ids[1:]); err != nil {
			return store.WorkspaceGroup{}, err
		}
	}
	if name != "" {
		if _, err = tx.Exec(ctx, `UPDATE workspaces SET name = $2, updated_at = now() WHERE id = $1`, target, clean(name)); err != nil {
			return store.WorkspaceGroup{}, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return store.WorkspaceGroup{}, err
	}
	return s.readWorkspaceGroup(ctx, target)
}

func (s *Store) readWorkspaceGroup(ctx context.Context, id string) (store.WorkspaceGroup, error) {
	var g store.WorkspaceGroup
	if err := s.pool.QueryRow(ctx, `SELECT id, name, repo FROM workspaces WHERE id = $1`, id).Scan(&g.ID, &g.Name, &g.Repo); err != nil {
		return g, err
	}
	rows, err := s.pool.Query(ctx, `SELECT m.machine, m.key, m.name, m.path, m.paths, o.workspace_id IS NOT NULL
		FROM workspace_members m LEFT JOIN workspace_mappings o USING(machine, key)
		WHERE coalesce(o.workspace_id, m.workspace_id) = $1 ORDER BY m.machine, m.key`, id)
	if err != nil {
		return g, err
	}
	defer rows.Close()
	g.Members = []store.WorkspaceRef{}
	for rows.Next() {
		var member store.WorkspaceRef
		var memberPaths []byte
		if err = rows.Scan(&member.Machine, &member.Key, &member.Name, &member.Path, &memberPaths, &member.Mapped); err != nil {
			return g, err
		}
		if len(memberPaths) > 0 {
			_ = json.Unmarshal(memberPaths, &member.Paths)
		}
		g.Members = append(g.Members, member)
	}
	return g, rows.Err()
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func distinctIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// memberPath is one machine workspace's directory, for placing a row whose
// upload did not name its workspace.
type memberPath struct {
	key  string
	name string
	path string
}
