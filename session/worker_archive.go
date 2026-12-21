//go:build darwin || linux

package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store/local"
)

// ErrWorkerLogBusy asks the collector to retry after the worker closes the file.
var ErrWorkerLogBusy = errors.New("worker still has its transcript open")

const archiveMarker = `{"oneagent_archived_through":`

// logOffsets reads the marker from the same inode the reader will use.
// Renaming a compacted log never changes an already open reader's view.
func logOffsets(f *os.File) (base, header, size int64, err error) {
	info, err := f.Stat()
	if err != nil {
		return 0, 0, 0, err
	}
	size = info.Size()
	var prefix [64]byte
	n, err := f.ReadAt(prefix[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, 0, 0, err
	}
	line := prefix[:n]
	if !bytes.HasPrefix(line, []byte(archiveMarker)) {
		return 0, 0, size, nil
	}
	end := bytes.IndexByte(line, '\n')
	if end <= len(archiveMarker) || line[end-1] != '}' {
		return 0, 0, 0, errors.New("invalid worker archive marker")
	}
	base, err = strconv.ParseInt(string(line[len(archiveMarker):end-1]), 10, 64)
	if err != nil || base <= 0 {
		return 0, 0, 0, errors.New("invalid worker archive offset")
	}
	return base, int64(end + 1), size, nil
}

func workerLogReader(path string, after int64) (io.Reader, func(), error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) && after == 0 {
		return bytes.NewReader(nil), func() {}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	closeFile := func() { _ = f.Close() }
	base, header, size, err := logOffsets(f)
	if err != nil {
		closeFile()
		return nil, nil, err
	}
	if after < 0 || after > base+size-header {
		closeFile()
		return nil, nil, fmt.Errorf("cursor out of range: %d", after)
	}
	start := header + max(0, after-base)
	tail := io.NewSectionReader(f, start, size-start)
	if after >= base {
		return tail, closeFile, nil
	}
	dir := filepath.Dir(path)
	data, err := local.ReadWorkerPrefix(filepath.Dir(dir), filepath.Base(dir), after, base)
	if err != nil {
		closeFile()
		return nil, nil, err
	}
	return io.MultiReader(bytes.NewReader(data), tail), closeFile, nil
}

// WorkerLogRevision identifies the input to a reclamation pass. The finalizer
// can update the turn result without appending another event.
type WorkerLogRevision struct {
	Size, LogModified, ResultsModified int64
}

// ReclaimableWorkerLog cheaply skips a log whose remaining bytes are empty.
func (m *Manager) ReclaimableWorkerLog(id string) (WorkerLogRevision, bool) {
	dir, err := sessionDir(m.root, id)
	if err != nil {
		return WorkerLogRevision{}, false
	}
	path := filepath.Join(dir, "events.jsonl")
	info, err := os.Stat(path)
	if err != nil {
		return WorkerLogRevision{}, false
	}
	// An archived log may contain only its offset marker. Cache that
	// distinction with the finished run, but always check the finalizer.
	m.metaMu.Lock()
	stamp := m.metaCache[id]
	m.metaMu.Unlock()
	empty := stamp.logEmpty
	if !sameSessionFile(stamp.logInfo, info) {
		f, err := os.Open(path)
		if err != nil {
			return WorkerLogRevision{}, false
		}
		defer f.Close()
		info, err = f.Stat()
		if err != nil {
			return WorkerLogRevision{}, false
		}
		_, header, size, err := logOffsets(f)
		if err != nil {
			return WorkerLogRevision{}, false
		}
		empty = size <= header
		m.metaMu.Lock()
		if current, ok := m.metaCache[id]; ok {
			current.logInfo, current.logEmpty = info, empty
			m.metaCache[id] = current
		}
		m.metaMu.Unlock()
	}
	if empty {
		return WorkerLogRevision{}, false
	}
	revision := WorkerLogRevision{Size: info.Size(), LogModified: info.ModTime().UnixNano()}
	if results, err := os.Stat(filepath.Join(dir, "turns.jsonl")); err == nil {
		revision.ResultsModified = results.ModTime().UnixNano()
	}
	return revision, true
}

// ReclaimWorkerLog moves a contiguous prefix of finished, verified turns into
// SQLite. The worker lock protects a running or recovering writer and the
// append lock also covers notices written by the manager.
func (m *Manager) ReclaimWorkerLog(ctx context.Context, id string, matched map[int64]bool, save func(int64, []byte, []int64) error) error {
	dir, err := sessionDir(m.root, id)
	if err != nil {
		return err
	}
	archive, err := tryLogLock(dir, "archive.lock")
	if err != nil {
		return err
	}
	defer archive.Close()
	if workerLive(dir) {
		return ErrWorkerLogBusy
	}
	run, err := readSession(m.root, id)
	if err != nil || run.Active != nil || !Terminal(run.Status) {
		return err
	}
	path := filepath.Join(dir, "events.jsonl")
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return err
	}
	base, header, size, err := logOffsets(f)
	if err != nil || size == header {
		return err
	}
	data, err := io.ReadAll(io.NewSectionReader(f, header, size-header))
	if err != nil {
		return err
	}
	results, err := readTurnResults(m.root, id)
	if err != nil {
		return err
	}
	completed := make(map[string]bool, len(results))
	for _, r := range results {
		completed[r.ID] = r.Status == StatusCompleted && !r.Finished.IsZero() &&
			(r.Finalizer == nil || r.Finalizer.State == FinalizerStateDone)
	}
	cut, ends, err := reclaimablePrefix(data, base, completed, matched)
	if err != nil || cut == 0 {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = save(base, data[:cut], ends); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".events-archive-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = fmt.Fprintf(tmp, "%s%d}\n", archiveMarker, base+int64(cut)); err == nil {
		_, err = tmp.Write(data[cut:])
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	// Compression and SQLite sync ran without the worker lock. A worker
	// can start immediately, and we only swap if nothing used this file.
	worker, err := tryLogLock(dir, "worker.lock")
	if err != nil {
		return err
	}
	defer worker.Close()
	appendLock, err := tryLogLock(dir, "events.lock")
	if err != nil {
		return err
	}
	defer appendLock.Close()
	after, err := os.Stat(path)
	if err != nil {
		return err
	}
	run, err = readSession(m.root, id)
	if err != nil {
		return err
	}
	if !os.SameFile(before, after) || before.Size() != after.Size() ||
		!before.ModTime().Equal(after.ModTime()) || run.Active != nil || !Terminal(run.Status) {
		return ErrWorkerLogBusy
	}
	return os.Rename(tmp.Name(), path)
}

func tryLogLock(dir, name string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrWorkerLogBusy
		}
		return nil, err
	}
	return f, nil
}

func lockLogAppend(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, "events.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if !acquire(f) {
		f.Close()
		return nil, errors.New("could not lock worker transcript")
	}
	return f, nil
}

func reclaimablePrefix(data []byte, base int64, completed map[string]bool, matched map[int64]bool) (int, []int64, error) {
	var ends []int64
	var turn string
	pos, cut, count := 0, 0, 0
	var user, reply, verified bool
	for pos < len(data) {
		n := bytes.IndexByte(data[pos:], '\n')
		if n < 0 {
			// A partial line could belong to the last turn in this file.
			return cut, ends[:count], nil
		}
		end := pos + n + 1
		if len(bytes.TrimSpace(data[pos:end])) == 0 {
			pos = end
			continue
		}
		var e engine.Event
		if err := json.Unmarshal(data[pos:end], &e); err != nil {
			return 0, nil, err
		}
		if e.TurnID != turn && e.TurnID != "" {
			if turn != "" {
				if !verified || !user || !reply {
					return cut, ends[:count], nil
				}
				cut, count = pos, len(ends)
			}
			turn, verified, user, reply = e.TurnID, completed[e.TurnID], false, false
		}
		absolute := base + int64(end)
		ends = append(ends, absolute)
		if !e.Imported {
			switch engine.NormalizeType(e.Type) {
			case engine.TypeUser:
				user, verified = true, verified && matched[absolute]
			case engine.TypeAssistant:
				reply, verified = true, verified && matched[absolute]
			}
		}
		pos = end
	}
	if verified && user && reply {
		return pos, ends, nil
	}
	return cut, ends[:count], nil
}
