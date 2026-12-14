//go:build darwin || linux

package local

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenWorkReadOnlyKeepsExistingSchemaAndDisallowsWrites(t *testing.T) {
	dir := newWorkReadTestState(t)
	path := filepath.Join(dir, WorkFileName)
	writer, err := OpenWork(dir)
	if err != nil {
		t.Fatal(err)
	}
	id := writer.SourceID()
	if _, err := writer.db.Exec("DROP TABLE work_attachments; DROP TABLE work_files; PRAGMA user_version = 1"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	reader, err := OpenWorkReadOnly(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if reader.SourceID() != id {
		t.Fatal("reader discarded the existing source identity")
	}
	files, err := reader.WorkFiles(ctx)
	if err != nil || len(files) != 0 {
		t.Fatalf("pre-file-registry schema: %v, %v", files, err)
	}
	if _, err := reader.db.Exec("UPDATE work_source SET id = 'changed'"); err == nil {
		t.Fatal("read-only store accepted a SQL write")
	}
	var version int
	if err := reader.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 1 {
		t.Fatalf("database schema changed: %d, %v", version, err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("database contents changed: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0400 {
		t.Fatalf("database permissions changed: %v, %v", info, err)
	}
}

func TestOpenWorkReadOnlyRejectsUnsafeDatabasePaths(t *testing.T) {
	dir := newWorkReadTestState(t)
	writer, err := OpenWork(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	path := filepath.Join(dir, WorkFileName)
	refuse := func(root, reason string) {
		t.Helper()
		db, err := OpenWorkReadOnly(ctx, root)
		if err == nil {
			db.Close()
			t.Fatal("read-only store accepted an unsafe path")
		}
		if !strings.Contains(err.Error(), reason) {
			t.Fatalf("wrong rejection: %v, want %q", err, reason)
		}
	}
	stateLink := filepath.Join(newWorkReadTestState(t), "state-link")
	if err := os.Symlink(dir, stateLink); err != nil {
		t.Fatal(err)
	}
	refuse(stateLink, "local work state directory must be private")
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	refuse(dir, "local work database must be a private regular file")
	info, err := os.Lstat(path)
	if err != nil || info.Mode().Perm() != 0644 {
		t.Fatalf("unsafe permissions were changed: %v, %v", info, err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	renamed := filepath.Join(dir, "existing.db")
	if err := os.Rename(path, renamed); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(renamed, path); err != nil {
		t.Fatal(err)
	}
	refuse(dir, "local work database must be a private regular file")
}

func TestOpenWorkReadOnlyRejectsWALWithoutCreatingSidecars(t *testing.T) {
	dir := newWorkReadTestState(t)
	writer, err := OpenWork(dir)
	if err != nil {
		t.Fatal(err)
	}
	var journal string
	if err := writer.db.QueryRow("PRAGMA journal_mode = wal").Scan(&journal); err != nil || journal != "wal" {
		t.Fatalf("WAL fixture: %q, %v", journal, err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	reader, err := OpenWorkReadOnly(context.Background(), dir)
	if err == nil {
		reader.Close()
		t.Fatal("read-only store accepted a WAL database")
	}
	if !strings.Contains(err.Error(), "rollback-journal") {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 || files[0].Name() != WorkFileName {
		t.Fatalf("unexpected WAL sidecar: %v, %v", files, err)
	}
}

func newWorkReadTestState(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}
