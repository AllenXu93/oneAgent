//go:build darwin || linux

package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/workitem"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

func openLocalWorkReader(ctx context.Context, stateDir string) (*local.WorkStore, error) {
	root, err := StateRoot(stateDir)
	if err != nil {
		return nil, errors.New("cannot resolve the local work state directory")
	}
	return local.OpenWorkReadOnly(ctx, root)
}

func WorkReceiptCounts(ctx context.Context, stateDir string) ([]store.WorkReceiptCount, error) {
	db, err := openLocalWorkReader(ctx, stateDir)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.ReceiptCounts(ctx)
	if err != nil {
		return nil, errors.New("unable to read local work receipt counts")
	}
	return rows, nil
}

// SearchWork searches the existing local work store without connecting to the daemon.
func SearchWork(ctx context.Context, stateDir string, query workitem.SearchQuery) ([]store.WorkItem, error) {
	db, err := openLocalWorkReader(ctx, stateDir)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	items, err := workitem.New(db).Search(ctx, query)
	if err != nil {
		return nil, errors.New("unable to read confirmed local work items")
	}
	return items, nil
}

// ResolveWork reads a confirmed item without connecting to the daemon or modifying the state directory.
func ResolveWork(ctx context.Context, stateDir, selector string) (store.WorkItem, error) {
	db, err := openLocalWorkReader(ctx, stateDir)
	if err != nil {
		return store.WorkItem{}, err
	}
	defer db.Close()
	return workitem.New(db).Resolve(ctx, selector)
}

// WorkCleanupProtection reads durable work and managed session metadata without recovering or restarting workers.
func WorkCleanupProtection(ctx context.Context, stateDir string) (source string, files, directories []string, err error) {
	root, err := StateRoot(stateDir)
	if err != nil {
		return "", nil, nil, err
	}
	db, err := local.OpenWorkReadOnly(ctx, root)
	if err != nil {
		return "", nil, nil, err
	}
	defer db.Close()
	items, err := workitem.New(db).List(ctx)
	if err != nil {
		return "", nil, nil, err
	}
	for _, item := range items {
		for _, path := range slices.Concat(item.Outputs, item.References, item.OriginalOutputs) {
			if filepath.IsAbs(path) {
				files = append(files, path)
			}
		}
		if item.Primary != "" {
			directories = append(directories, filepath.Dir(item.Primary))
		}
	}
	pending, err := db.PendingWork(ctx, time.Now().Add(-24*time.Hour))
	if err != nil {
		return "", nil, nil, err
	}
	for _, report := range pending {
		for _, path := range report.LocalOutputs {
			if filepath.IsAbs(path) {
				files = append(files, path)
				directories = append(directories, filepath.Dir(path))
			}
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", nil, nil, err
	}
	for _, entry := range entries {
		if !validID.MatchString(entry.Name()) {
			continue
		}
		run, err := readSession(root, entry.Name())
		if err != nil {
			return "", nil, nil, err
		}
		if run.active() || len(run.Queue) > 0 {
			directories = append(directories, run.CWD)
		}
	}
	directories = append(directories, root)
	return db.SourceID(), files, directories, nil
}
