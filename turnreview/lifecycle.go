//go:build darwin || linux

package turnreview

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

const (
	maxHistory           = 256
	maxRepositoryHistory = 64
	maxHistoryInputBytes = 2 << 30
	maxRepoInputBytes    = 512 << 20
	obsoleteAfter        = 90 * 24 * time.Hour
)

type Capture struct {
	state, path, marker string
	value               record
}

func Begin(ctx context.Context, state, session, turn, cwd string, adopted bool) (*Capture, error) {
	path := metadata(state, session, turn)
	previous, err := read(path)
	switch {
	case err == nil && previous.Summary.Status != StatusPending:
		return nil, nil
	case err != nil && !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	capture := &Capture{state: state, path: path}
	if err == nil || adopted {
		// A restarted worker can adopt the CLI, but it cannot prove the previous
		// process reached the endpoint while it still owned this worktree.
		if previous.Repo.GitDir != "" {
			capture.value = previous
			capture.marker = activity(previous.Repo, state, session, turn)
			if err := capture.finishInterrupted(ctx); err != nil {
				return nil, err
			}
		}
		return nil, capture.save(StatusUnavailable, "interrupted_boundary")
	}

	ctx, cancel := context.WithTimeout(ctx, checkpointTime)
	defer cancel()
	repo, err := discover(ctx, cwd)
	if errors.Is(err, errNoRepository) {
		return nil, capture.save(StatusUnavailable, "not_git_worktree")
	}
	if err != nil {
		return nil, errors.Join(err, capture.save(StatusFailed, "worktree_lookup"))
	}
	capture.value = record{Repo: repo, Ref: "refs/oneagent/checkpoints/" + key(state, session, turn), Summary: Summary{Status: StatusPending}}
	capture.marker = activity(repo, state, session, turn)
	lock, err := lockAt(ctx, repo.GitDir, "oneagent-checkpoint.lock")
	if err != nil {
		return nil, errors.Join(err, capture.save(StatusFailed, "checkpoint_busy"))
	}
	defer lock.Close()
	if err := capture.register(); err != nil {
		return nil, errors.Join(err, capture.save(StatusFailed, "checkpoint_registration"))
	}
	capture.value.StartedAt = time.Now().UTC()
	if err := write(path, capture.value); err != nil {
		_ = os.Remove(capture.marker)
		return nil, err
	}
	capture.value.Before, err = snapshot(ctx, repo, capture.value.Ref+"/before")
	if err != nil {
		_ = os.Remove(capture.marker)
		capture.removeRefs()
		status, reason := StatusFailed, "baseline_failed"
		if errors.Is(err, errCoverage) || errors.Is(err, context.DeadlineExceeded) {
			status, reason = StatusUnavailable, ReasonWorktreeLimit
			err = nil
		}
		return nil, errors.Join(err, capture.save(status, reason))
	}
	if err := write(path, capture.value); err != nil {
		_ = os.Remove(capture.marker)
		capture.removeRefs()
		return nil, err
	}
	return capture, nil
}

func (c *Capture) Finish(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, checkpointTime)
	defer cancel()
	repo, err := discover(ctx, c.value.Repo.Worktree)
	if err != nil || repo != c.value.Repo {
		_ = os.Remove(c.marker)
		return errors.Join(err, c.save(StatusUnavailable, "worktree_changed"))
	}
	lock, err := lockAt(ctx, repo.GitDir, "oneagent-checkpoint.lock")
	if err != nil {
		return errors.Join(err, c.save(StatusFailed, "checkpoint_busy"))
	}
	defer lock.Close()
	defer os.Remove(c.marker)
	overlap, err := os.ReadFile(c.marker)
	if err != nil {
		return errors.Join(err, c.save(StatusUnavailable, "interrupted_boundary"))
	}
	c.value.After, err = snapshot(ctx, repo, c.value.Ref+"/after")
	if err != nil {
		c.removeRefs()
		status, reason := StatusFailed, "endpoint_failed"
		if errors.Is(err, errCoverage) || errors.Is(err, context.DeadlineExceeded) {
			status, reason = StatusUnavailable, ReasonWorktreeLimit
			err = nil
		}
		return errors.Join(err, c.save(status, reason))
	}
	files, partial, err := manifest(ctx, repo, c.value.Before, c.value.After)
	if err != nil {
		c.removeRefs()
		if errors.Is(err, errCoverage) || errors.Is(err, context.DeadlineExceeded) {
			return c.save(StatusUnavailable, ReasonWorktreeLimit)
		}
		return errors.Join(err, c.save(StatusFailed, "diff_failed"))
	}
	summary := &c.value.Summary
	summary.Status, summary.Scope = StatusReady, ScopeTurn
	summary.Version = key(c.value.Ref, c.value.Before.Commit, c.value.After.Commit)
	summary.FileCount, summary.Partial = len(files), partial
	switch {
	case string(overlap) != "0":
		summary.Scope, summary.Reason = ScopeWorkspace, "overlapping_turns"
	case c.value.Before.Head != c.value.After.Head || c.value.Before.Branch != c.value.After.Branch ||
		c.value.Before.HeadLog != c.value.After.HeadLog:
		summary.Scope, summary.Reason = ScopeWorkspace, "git_history_changed"
	case c.value.Before.Unstable || c.value.After.Unstable:
		summary.Scope, summary.Reason = ScopeWorkspace, "snapshot_changed"
	}
	if len(files) == 0 {
		// Partial coverage cannot prove that the worktree had no changes.
		if partial {
			summary.Status, summary.Reason = StatusUnavailable, ReasonPartialCoverage
		} else {
			summary.Status = StatusEmpty
		}
		c.removeRefs()
	}
	for _, f := range files {
		summary.Added += f.Added
		summary.Deleted += f.Deleted
	}
	c.value.Files = files
	if err := write(c.path, c.value); err != nil {
		return err
	}
	// A completed snapshot is never replaced when the same turn is retried.
	if summary.Status == StatusReady {
		c.prune(ctx)
	}
	return nil
}

func (c *Capture) save(status, reason string) error {
	c.value.Summary = Summary{Status: status, Reason: reason}
	return write(c.path, c.value)
}

func (c *Capture) finishInterrupted(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, checkpointTime)
	defer cancel()
	repo := c.value.Repo
	lock, err := lockAt(ctx, repo.GitDir, "oneagent-checkpoint.lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	_ = os.Remove(c.marker)
	c.removeRefs()
	return nil
}

func activity(repo repository, state, session, turn string) string {
	return filepath.Join(repo.GitDir, "oneagent-checkpoint-active", key(state, session, turn))
}

func (c *Capture) register() error {
	dir := filepath.Dir(c.marker)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	current := "0"
	for _, other := range entries {
		if other.IsDir() || len(other.Name()) != 64 {
			continue
		}
		info, err := other.Info()
		if err != nil {
			return err
		}
		path := filepath.Join(dir, other.Name())
		if time.Since(info.ModTime()) > 7*24*time.Hour {
			_ = os.Remove(path)
			continue
		}
		current = "1"
		if err := os.WriteFile(path, []byte("1"), 0600); err != nil {
			return err
		}
	}
	return os.WriteFile(c.marker, []byte(current), 0600)
}

func lockAt(ctx context.Context, dir, name string) (*os.File, error) {
	file, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return file, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			file.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			file.Close()
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (c *Capture) removeRefs() {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if c.value.Ref != "" {
		deleteRefs(ctx, c.value.Repo.Worktree, c.value.Ref)
	}
}

func deleteRefs(ctx context.Context, worktree, ref string) {
	commands := fmt.Sprintf("delete %s/before\ndelete %s/after\n", ref, ref)
	_, _, _ = run(ctx, worktree, strings.NewReader(commands), 0, "update-ref", "--no-deref", "--stdin")
}

func (c *Capture) prune(ctx context.Context) {
	spool := filepath.Dir(c.path)
	lock, err := lockAt(ctx, spool, ".retention.lock")
	if err != nil {
		return
	}
	defer lock.Close()
	dir, err := os.Open(spool)
	if err != nil {
		return
	}
	defer dir.Close()
	type retained struct {
		name string
		repo repository
		at   time.Time
		max  int64
		ref  string
	}
	var history []retained
	for {
		entries, err := dir.ReadDir(128)
		for _, entry := range entries {
			if !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			name := filepath.Join(spool, entry.Name())
			value, err := read(name)
			if err == nil && value.Summary.Status == StatusReady {
				history = append(history, retained{name, value.Repo, value.ChangedAt, value.Before.Bytes + value.After.Bytes, value.Ref})
			}
		}
		if err != nil || ctx.Err() != nil {
			if !errors.Is(err, io.EOF) || ctx.Err() != nil {
				return
			}
			break
		}
	}
	sort.Slice(history, func(i, j int) bool { return history[i].at.After(history[j].at) })
	type limits struct {
		count int
		bytes int64
	}
	var global limits
	repositories := make(map[string]limits)
	for _, item := range history {
		if ctx.Err() != nil {
			return
		}
		repo := repositories[item.repo.Common]
		expired := global.count >= maxHistory || global.bytes+item.max > maxHistoryInputBytes ||
			repo.count >= maxRepositoryHistory || repo.bytes+item.max > maxRepoInputBytes ||
			time.Since(item.at) > obsoleteAfter
		if !expired || item.name == c.path {
			global = limits{global.count + 1, global.bytes + item.max}
			repositories[item.repo.Common] = limits{repo.count + 1, repo.bytes + item.max}
			continue
		}
		value, err := read(item.name)
		if err != nil {
			continue
		}
		value.Summary.Status, value.Summary.Reason = StatusExpired, "retention"
		value.Files, value.Before, value.After = nil, point{}, point{}
		if err := write(item.name, value); err == nil {
			deleteRefs(ctx, item.repo.Worktree, item.ref)
		}
	}
}
