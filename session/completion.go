//go:build darwin || linux

package session

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// CompletionReceipt is the worker's metadata-only outbox entry. The daemon
// acknowledges it after committing the local feed, independently of collection.
type CompletionReceipt struct {
	ManagedID, Engine, NativeID, TurnID, Status, Title string
	FinishedAt                                         time.Time
}

// ReceiptsDir is the state directory's inbox of finished turns. The daemon
// watches it so a completion is published without polling.
const ReceiptsDir = "turn-completions"

func prepareReceipt(root string, r CompletionReceipt) error {
	if err := stageReceipt(filepath.Join(root, ReceiptsDir), r); err == nil {
		return nil
	}
	// Keep the worker result and its receipt together on this machine even
	// if the shared notification directory cannot currently be written.
	return stageReceipt(filepath.Join(root, r.ManagedID, ReceiptsDir), r)
}

func stageReceipt(dir string, r CompletionReceipt) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".prepare-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(r)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, r.ManagedID+".pending"))
}

// Called under turns.lock before any writer can replace or prune a saved
// result. After a process crash the exact saved result decides publication.
func settleReceipt(root, id string, results []TurnResult) error {
	return errors.Join(settleReceiptIn(filepath.Join(root, ReceiptsDir), id, results),
		settleReceiptIn(filepath.Join(root, id, ReceiptsDir), id, results))
}

func settleReceiptIn(dir, id string, results []TurnResult) error {
	pending := filepath.Join(dir, id+".pending")
	data, err := os.ReadFile(pending)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var r CompletionReceipt
	if err = json.Unmarshal(data, &r); err != nil {
		return err
	}
	for _, saved := range results {
		if saved.ID == r.TurnID && saved.Status == r.Status && saved.Finished.Equal(r.FinishedAt) {
			name := fmt.Sprintf("%s.%x.ready", id, sha256.Sum256([]byte(r.TurnID)))
			return os.Rename(pending, filepath.Join(dir, name))
		}
	}
	return os.Remove(pending)
}

func (m *Manager) DrainCompletions(ctx context.Context, save func(CompletionReceipt) error) error {
	dir := filepath.Join(m.root, ReceiptsDir)
	files, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var failures []error
	recovered := false
	for _, file := range files {
		if id, ok := strings.CutSuffix(file.Name(), ".pending"); ok {
			if err = changeTurnResults(m.root, id, nil); err != nil {
				failures = append(failures, err)
				continue
			}
			recovered = true
		}
	}
	if recovered {
		if files, err = os.ReadDir(dir); err != nil {
			return err
		}
	}
	type entry struct {
		receipt CompletionReceipt
		path    string
	}
	var ready []entry
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := file.Name()
		if !strings.HasSuffix(name, ".ready") {
			continue
		}
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var r CompletionReceipt
		if err = json.Unmarshal(data, &r); err != nil {
			return err
		}
		ready = append(ready, entry{r, path})
	}
	slices.SortStableFunc(ready, func(a, b entry) int { return a.receipt.FinishedAt.Compare(b.receipt.FinishedAt) })
	for _, item := range ready {
		if err = save(item.receipt); err != nil {
			failures = append(failures, err)
			continue
		}
		if err = os.Remove(item.path); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// RestoreCompletionOutbox moves receipts staged beside their session during
// a spool failure to the normal queue once it is writable again.
func (m *Manager) RestoreCompletionOutbox(id string) error {
	if !validID.MatchString(id) {
		return fail(ErrInvalid, "invalid session ID: %q", id)
	}
	dir := filepath.Join(m.root, id, ReceiptsDir)
	files, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	root := filepath.Join(m.root, ReceiptsDir)
	if err = os.MkdirAll(root, 0700); err != nil {
		return err
	}
	for _, f := range files {
		if strings.HasSuffix(f.Name(), ".pending") {
			if err = changeTurnResults(m.root, id, nil); err != nil {
				return err
			}
			files, err = os.ReadDir(dir)
			if err != nil {
				return err
			}
			break
		}
	}
	for _, f := range files {
		if strings.HasSuffix(f.Name(), ".ready") {
			if err = os.Rename(filepath.Join(dir, f.Name()), filepath.Join(root, f.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}
