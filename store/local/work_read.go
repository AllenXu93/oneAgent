//go:build darwin || linux

package local

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"syscall"

	"github.com/AllenXu93/oneAgent/store"
)

// OpenWorkReadOnly opens an existing private store without running setup or migrations.
func OpenWorkReadOnly(ctx context.Context, dir string) (*WorkStore, error) {
	path, fileInfo, err := inspectWorkReadPath(dir)
	if err != nil {
		return nil, err
	}
	dsn := (&url.URL{Scheme: "file", Path: path, RawQuery: url.Values{
		"mode":    {"ro"},
		"_pragma": {"busy_timeout(500)", "query_only(ON)", "trusted_schema(OFF)", "temp_store(MEMORY)"},
	}.Encode()}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, errors.New("unable to open the local work database")
	}
	db.SetMaxOpenConns(1)
	store, err := readWorkSchema(ctx, db)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	after, err := os.Lstat(path)
	if err != nil || !privateWorkReadInfo(after, false) || !os.SameFile(fileInfo, after) {
		_ = db.Close()
		return nil, errors.New("local work database changed or has unsafe permissions")
	}
	return store, nil
}

func (w *WorkStore) ReceiptCounts(ctx context.Context) ([]store.WorkReceiptCount, error) {
	rows, err := w.db.QueryContext(ctx, `SELECT engine, state, supplement, count(*) FROM work_reports
		GROUP BY engine, state, supplement ORDER BY engine, state, supplement`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := []store.WorkReceiptCount{}
	for rows.Next() {
		var group store.WorkReceiptCount
		if err := rows.Scan(&group.Engine, &group.State, &group.Supplement, &group.Count); err != nil {
			return nil, err
		}
		counts = append(counts, group)
	}
	return counts, rows.Err()
}

func inspectWorkReadPath(dir string) (string, os.FileInfo, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return "", nil, errors.New("cannot resolve the local work state directory")
	}
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil, errors.New("no local work database exists in the selected state directory")
	}
	if err != nil || !privateWorkReadInfo(info, true) {
		return "", nil, errors.New("local work state directory must be private, owned by this user, and free of symbolic links")
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", nil, errors.New("cannot resolve the local work state directory")
	}
	actual, err := os.Lstat(resolved)
	if err != nil || !os.SameFile(info, actual) {
		return "", nil, errors.New("local work state directory changed")
	}
	path := filepath.Join(resolved, WorkFileName)
	info, err = os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil, errors.New("no local work database exists in the selected state directory")
	}
	unavailable := errors.New("local work database must be a private regular file owned by this user")
	if err != nil || !privateWorkReadInfo(info, false) {
		return "", nil, unavailable
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", nil, unavailable
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !privateWorkReadInfo(opened, false) || !os.SameFile(info, opened) {
		return "", nil, unavailable
	}
	var header [20]byte
	if _, err := io.ReadFull(file, header[:]); err != nil || string(header[:16]) != "SQLite format 3\x00" {
		return "", nil, errors.New("invalid local work database format")
	}
	// The work store uses SQLite's rollback journal. Even a read-only WAL
	// connection can create shared-memory files, so leave such stores alone.
	if header[18] != 1 || header[19] != 1 {
		return "", nil, errors.New("local work database is not in the supported rollback-journal format")
	}
	journal, err := os.Lstat(path + "-journal")
	if !errors.Is(err, os.ErrNotExist) && (err != nil || !privateWorkReadInfo(journal, false)) {
		return "", nil, errors.New("local work database journal has unsafe permissions")
	}
	return path, info, nil
}

func privateWorkReadInfo(info os.FileInfo, dir bool) bool {
	if dir && !info.IsDir() || !dir && !info.Mode().IsRegular() {
		return false
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	return ok && owner.Uid == uint32(os.Getuid()) && info.Mode().Perm()&0077 == 0
}

func readWorkSchema(ctx context.Context, db *sql.DB) (*WorkStore, error) {
	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return nil, errors.New("unable to read the local work database schema")
	}
	if version < 1 || version > workSchemaVersion {
		return nil, fmt.Errorf("unsupported local work database schema version %d", version)
	}
	var tables int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_list
		WHERE schema = 'main' AND type = 'table' AND (
			name IN ('work_source','work_items','work_reports') OR (? >= 2 AND name = 'work_files')
			OR (? >= 3 AND name = 'work_attachments'))`, version, version).Scan(&tables); err != nil || tables != version+2 {
		return nil, errors.New("invalid local work database schema")
	}
	var sourceID string
	if err := db.QueryRowContext(ctx, "SELECT id FROM work_source").Scan(&sourceID); err != nil || sourceID == "" {
		return nil, errors.New("invalid local work database identity")
	}
	return &WorkStore{db: db, sourceID: sourceID, schemaVersion: version}, nil
}
