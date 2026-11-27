package engine

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// SessionProject keeps the displayed root separate from all roots used for matching.
type SessionProject struct {
	ID, Name, Path string
	Roots          []string
}

// SessionProjects is an immutable discovery snapshot shared by the session files.
// CanInfer is false when a side store could not be read; an incomplete snapshot
// must not erase a previously known assignment just because it cannot find it.
type SessionProjects struct {
	Assignments map[string]SessionProject
	Projectless map[string]bool
	Candidates  []SessionProject
	CanInfer    bool
}

// ApplyProject updates project ownership without changing the execution directory.
func (file SessionFile) ApplyProject(meta *SessionMeta) bool {
	snapshot := file.Projects
	if snapshot == nil {
		return false
	}
	project, assigned := snapshot.Assignments[file.NativeID]
	switch {
	case snapshot.Projectless[file.NativeID]:
		project = SessionProject{}
	case assigned:
		// An explicit but unresolved ID is not permission to guess another project.
		if project.Name == "" {
			return false
		}
	case !snapshot.CanInfer || meta.InitialCWD == "":
		return false
	default:
		best, ambiguous := -1, false
		for _, candidate := range snapshot.Candidates {
			for _, root := range candidate.Roots {
				root = filepath.Clean(root)
				cwd := filepath.Clean(meta.InitialCWD)
				prefix := root
				if !strings.HasSuffix(prefix, string(filepath.Separator)) {
					prefix += string(filepath.Separator)
				}
				if root == "." || (cwd != root && !strings.HasPrefix(cwd, prefix)) {
					continue
				}
				if len(root) > best {
					project, best, ambiguous = candidate, len(root), false
				} else if len(root) == best && project.ID != candidate.ID {
					ambiguous = true
				}
			}
		}
		if ambiguous {
			project = SessionProject{}
		}
	}
	if meta.ProjectID == project.ID && meta.ProjectName == project.Name && meta.ProjectPath == project.Path {
		return false
	}
	meta.ProjectID, meta.ProjectName, meta.ProjectPath = project.ID, project.Name, project.Path
	return true
}

type codexGlobalProjects struct {
	Projects map[string]struct {
		ID    string   `json:"id"`
		Name  string   `json:"name"`
		Roots []string `json:"rootPaths"`
	} `json:"local-projects"`
	Assignments map[string]struct {
		Kind string `json:"projectKind"`
		ID   string `json:"projectId"`
	} `json:"thread-project-assignments"`
	Hosts       map[string]string            `json:"thread-project-membership-host-ids"`
	Projectless []string                     `json:"projectless-thread-ids"`
	IDs         map[string]map[string]string `json:"app-server-project-id-by-legacy-project-id-by-host"`
}

type codexProjectMigration struct {
	ProjectsMigrated    bool `json:"projectsMigrated"`
	AssignmentsMigrated bool `json:"threadAssignmentsMigrated"`
}

func codexProjects(root string) *SessionProjects {
	snapshot := &SessionProjects{Assignments: map[string]SessionProject{}, Projectless: map[string]bool{}, CanInfer: true}
	projects, memberships := map[string]SessionProject{}, map[string]string{}
	found, projectsKnown, dbFailed := false, false, false
	states, _ := filepath.Glob(filepath.Join(root, "state_*.sqlite"))
	// The newest compatible state snapshot supersedes older schema siblings.
	sort.SliceStable(states, func(i, j int) bool { return codexStateVersion(states[i]) < codexStateVersion(states[j]) })
	for _, path := range states {
		current, err := readCodexProjectsDB(path, false)
		if err != nil {
			snapshot.CanInfer, dbFailed = false, true
			continue
		}
		found = found || current.ProjectsKnown || current.MembershipsKnown
		if current.ProjectsKnown {
			projects, projectsKnown = current.Projects, true
		}
		if current.MembershipsKnown {
			memberships = current.Memberships
		}
	}
	// The catalog fills missing threads, but cannot replace a known state NULL:
	// after migration that NULL is an explicit removal from the project.
	catalogs, _ := filepath.Glob(filepath.Join(root, "sqlite", "codex*.db"))
	for _, path := range catalogs {
		current, err := readCodexProjectsDB(path, true)
		if err != nil {
			snapshot.CanInfer, dbFailed = false, true
			continue
		}
		found = found || current.MembershipsKnown
		for thread, id := range current.Memberships {
			if _, known := memberships[thread]; !known {
				memberships[thread] = id
			}
		}
	}
	var global codexGlobalProjects
	var migration codexProjectMigration
	globalRead := false
	data, err := os.ReadFile(filepath.Join(root, ".codex-global-state.json"))
	if err == nil {
		if json.Unmarshal(data, &global) != nil {
			snapshot.CanInfer = false
			global = codexGlobalProjects{}
		} else {
			globalRead, found = true, true
			var fields map[string]json.RawMessage
			_ = json.Unmarshal(data, &fields)
			for key, raw := range fields {
				if !strings.HasPrefix(key, "electron-owner-value:app-server-projects-migration-by-host:") {
					continue
				}
				var byHost map[string]codexProjectMigration
				if json.Unmarshal(raw, &byHost) == nil {
					if state, ok := byHost["local:"+filepath.Clean(root)]; ok {
						migration = state
					}
				}
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		snapshot.CanInfer = false
	}
	if !found {
		return nil
	}
	if migration.ProjectsMigrated && !projectsKnown {
		// Migration expects a current app-server project table. Its temporary
		// absence is not evidence that the old project has disappeared.
		snapshot.CanInfer = false
	}
	// A failed side store also makes legacy assignments and removals ambiguous:
	// they may have been superseded by the part of the current state we could
	// not read. Preserve saved ownership until a complete snapshot is available.
	if !snapshot.CanInfer {
		return nil
	}
	mapping := global.IDs["local:"+filepath.Clean(root)]
	for legacy, p := range global.Projects {
		id := firstNonEmpty(mapping[legacy], p.ID, legacy)
		// Once a project has migrated, the app-server's current name and roots
		// supersede the legacy copy, even while thread assignments are pending.
		if _, ok := projects[id]; ok || (migration.ProjectsMigrated && projectsKnown && !dbFailed) {
			continue
		}
		projects[id] = sessionProject(id, p.Name, p.Roots)
	}
	local := func(id string) bool {
		return global.Hosts[id] == "" || global.Hosts[id] == "local" || global.Hosts[id] == "local:"+filepath.Clean(root)
	}
	if globalRead {
		for _, id := range global.Projectless {
			if local(id) {
				snapshot.Projectless[id] = true
			}
		}
		if !migration.AssignmentsMigrated {
			for thread, assignment := range global.Assignments {
				if !local(thread) || assignment.Kind != "local" {
					continue
				}
				id := firstNonEmpty(mapping[assignment.ID], assignment.ID)
				project, ok := projects[id]
				if !ok {
					project.ID = id
				}
				snapshot.Assignments[thread] = project
			}
		}
	}
	if dbFailed {
		memberships = nil
	}
	for thread, id := range memberships {
		if id == "" {
			if snapshot.CanInfer && globalRead && migration.AssignmentsMigrated {
				snapshot.Projectless[thread] = true
			}
			continue
		}
		project, ok := projects[id]
		if !ok {
			project.ID = id
		}
		snapshot.Assignments[thread] = project
		// A current database assignment supersedes stale legacy projectless state.
		delete(snapshot.Projectless, thread)
	}
	for _, project := range projects {
		snapshot.Candidates = append(snapshot.Candidates, project)
	}
	sort.Slice(snapshot.Candidates, func(i, j int) bool { return snapshot.Candidates[i].ID < snapshot.Candidates[j].ID })
	return snapshot
}

func sessionProject(id, name string, roots []string) SessionProject {
	project := SessionProject{ID: id, Name: name}
	for _, root := range roots {
		if root != "" {
			project.Roots = append(project.Roots, filepath.Clean(root))
		}
	}
	if len(project.Roots) > 0 {
		project.Path = project.Roots[0]
	}
	return project
}

func codexStateVersion(path string) int {
	name := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "state_"), ".sqlite")
	version, _ := strconv.Atoi(name)
	return version
}

func codexTableColumns(db *sql.DB, table string) (map[string]bool, error) {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns := map[string]bool{}
	for rows.Next() {
		var cid, notNull, pk int
		var name, kind string
		var defaultValue any
		if err = rows.Scan(&cid, &name, &kind, &notNull, &defaultValue, &pk); err != nil {
			return nil, err
		}
		columns[name] = true
	}
	return columns, rows.Err()
}

// A file is read into private maps and published only when every query succeeds.
// Failed scans cannot leak a partial authority snapshot into project removal logic.
type codexProjectDB struct {
	Projects                        map[string]SessionProject
	Memberships                     map[string]string
	ProjectsKnown, MembershipsKnown bool
}

func readCodexProjectsDB(path string, catalog bool) (codexProjectDB, error) {
	out := codexProjectDB{Projects: map[string]SessionProject{}, Memberships: map[string]string{}}
	db, err := openEngineDB(path)
	if err != nil {
		return out, err
	}
	defer db.Close()
	table, idColumn := "threads", "id"
	if catalog {
		table, idColumn = "local_thread_catalog", "thread_id"
	}
	columns, err := codexTableColumns(db, table)
	if err != nil {
		return out, err
	}
	if columns[idColumn] && columns["project_id"] {
		query := "SELECT " + idColumn + ",coalesce(project_id,'') FROM " + table
		if catalog && columns["host_id"] {
			query += " WHERE host_id='local'"
		}
		rows, err := db.Query(query)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var thread, id string
			if err = rows.Scan(&thread, &id); err != nil {
				rows.Close()
				return out, err
			}
			out.Memberships[thread] = id
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return out, err
		}
		out.MembershipsKnown = true
	}
	if catalog {
		return out, nil
	}
	pcols, err := codexTableColumns(db, "projects")
	if err != nil {
		return out, err
	}
	rcols, err := codexTableColumns(db, "project_roots")
	if err != nil {
		return out, err
	}
	if !pcols["id"] || !pcols["name"] {
		return out, nil
	}
	roots := map[string][]string{}
	if rcols["project_id"] && rcols["path"] {
		query := "SELECT project_id,path FROM project_roots ORDER BY project_id,path"
		if rcols["position"] {
			query = "SELECT project_id,path FROM project_roots ORDER BY project_id,position"
		}
		rows, err := db.Query(query)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var id, root string
			if err = rows.Scan(&id, &root); err != nil {
				rows.Close()
				return out, err
			}
			roots[id] = append(roots[id], root)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return out, err
		}
	}
	rows, err := db.Query("SELECT id,name FROM projects")
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		if err = rows.Scan(&id, &name); err != nil {
			return out, err
		}
		out.Projects[id] = sessionProject(id, name, roots[id])
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	out.ProjectsKnown = true
	return out, nil
}

// CodexProjectRoots returns the ordered root directories of a local Codex native
// project, or nil if the project cannot be found.
func CodexProjectRoots(projectID string) []string {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	snapshot := codexProjects(filepath.Join(home, ".codex"))
	if snapshot == nil {
		return nil
	}
	for _, candidate := range snapshot.Candidates {
		if candidate.ID == projectID && len(candidate.Roots) > 0 {
			out := make([]string, len(candidate.Roots))
			copy(out, candidate.Roots)
			return out
		}
	}
	for _, assigned := range snapshot.Assignments {
		if assigned.ID == projectID && len(assigned.Roots) > 0 {
			out := make([]string, len(assigned.Roots))
			copy(out, assigned.Roots)
			return out
		}
	}
	return nil
}
