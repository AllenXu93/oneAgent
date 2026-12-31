// Package turnreview records the worktree at the boundaries of a managed turn.
package turnreview

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	StatusPending     = "pending"
	StatusReady       = "ready"
	StatusEmpty       = "empty"
	StatusUnavailable = "unavailable"
	StatusExpired     = "expired"
	StatusFailed      = "failed"

	ScopeTurn      = "turn"
	ScopeWorkspace = "workspace"

	ReasonWorktreeLimit   = "worktree_limit"
	ReasonPartialCoverage = "partial_coverage"
	ReasonCommitFallback  = "commit_fallback"

	checkpointTime = 15 * time.Second
	queryTime      = 3 * time.Second
	maxPatch       = 128 << 10
	maxList        = 100
)

var (
	ErrInvalid      = errors.New("invalid turn review query")
	ErrVersion      = errors.New("turn review version changed")
	ErrFileNotFound = errors.New("file is not in this turn review")
)

type Query struct {
	Version string `json:"version,omitempty"`
	FileID  string `json:"file_id,omitempty"`
	Offset  int    `json:"offset,omitempty"`
	Limit   int    `json:"limit,omitempty"`
	List    bool   `json:"list,omitempty"`
}

type Summary struct {
	Version   string `json:"version,omitempty"`
	Status    string `json:"status"`
	Scope     string `json:"scope,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Partial   bool   `json:"partial,omitempty"`
	FileCount int    `json:"file_count"`
	Added     int    `json:"added"`
	Deleted   int    `json:"deleted"`
}

type File struct {
	ID      string `json:"id"`
	Path    string `json:"path"`
	OldPath string `json:"old_path,omitempty"`
	Status  string `json:"status"`
	Added   int    `json:"added"`
	Deleted int    `json:"deleted"`
	Binary  bool   `json:"binary,omitempty"`
}

type Patch struct {
	FileID    string `json:"file_id"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated,omitempty"`
}

type Reply struct {
	Summary    Summary `json:"summary"`
	Files      []File  `json:"files,omitempty"`
	NextOffset int     `json:"next_offset,omitempty"`
	HasMore    bool    `json:"has_more,omitempty"`
	Patch      *Patch  `json:"patch,omitempty"`
	// Snapshot is local only. The daemon checks scope and image bytes before
	// returning a preview. Never serialize arbitrary binary blobs or host paths.
	Snapshot *SnapshotBlob `json:"-"`
}

type SnapshotBlob struct {
	Path string
	Data []byte
}

// WithoutBaseline builds the reply for a turn imported after it ran.
func WithoutBaseline() Reply {
	return Reply{Summary: Summary{Status: StatusUnavailable, Reason: "no_baseline"}}
}

type repository struct {
	Worktree string
	GitDir   string
	Common   string
}

type point struct {
	Commit   string
	HeadLog  string
	Head     string
	Branch   string
	Bytes    int64 // Bytes written as blobs for this checkpoint.
	Skipped  []string
	Partial  bool
	Unstable bool
}

type record struct {
	Repo      repository
	Before    point
	After     point
	Ref       string
	Summary   Summary
	Files     []File
	StartedAt time.Time `json:",omitzero"`
	ChangedAt time.Time
}

func key(parts ...string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(parts, "\x00"))))
}

func metadata(state, session, turn string) string {
	return filepath.Join(state, "turn-review", "records", key(session, turn)+".json")
}

func read(path string) (record, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return record{}, err
	}
	var value record
	err = json.Unmarshal(data, &value)
	return value, err
}

func write(path string, value record) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".checkpoint-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	value.ChangedAt = time.Now().UTC()
	err = json.NewEncoder(file).Encode(value)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// Read opens the immutable Git objects for the requested turn and version.
// Pathspecs come from the review manifest, never from the API request.
func Read(ctx context.Context, state, session, turn string, q Query) (Reply, error) {
	return ReadWithTurnEnd(ctx, state, session, turn, q, nil)
}

// ReadWithTurnEnd can recover a commit diff for a turn without a usable snapshot.
// It asks for the turn's recorded end only after reading a coverage failure.
func ReadWithTurnEnd(ctx context.Context, state, session, turn string, q Query, finished func() time.Time) (Reply, error) {
	if session == "" || turn == "" || len(turn) > 200 || q.Offset < 0 || q.Limit < 0 ||
		q.FileID != "" && q.List || !q.List && (q.Offset != 0 || q.Limit != 0) ||
		(q.List || q.FileID != "") && q.Version == "" {
		return Reply{}, ErrInvalid
	}
	value, err := read(metadata(state, session, turn))
	if errors.Is(err, os.ErrNotExist) {
		if q.Version != "" {
			return WithoutBaseline(), ErrVersion
		}
		return WithoutBaseline(), nil
	}
	if err != nil {
		return Reply{}, err
	}
	if finished != nil && value.Summary.Status == StatusUnavailable &&
		(value.Summary.Reason == ReasonWorktreeLimit || value.Summary.Reason == ReasonPartialCoverage) {
		commitFallback(ctx, &value, finished())
	}
	reply := Reply{Summary: value.Summary}
	if q.Version != "" && q.Version != value.Summary.Version {
		return reply, ErrVersion
	}
	if value.Summary.Status != StatusReady {
		return reply, nil
	}
	switch {
	case q.List:
		if q.Offset > len(value.Files) {
			return reply, ErrInvalid
		}
		limit := q.Limit
		if limit == 0 || limit > maxList {
			limit = maxList
		}
		reply.NextOffset = min(q.Offset+limit, len(value.Files))
		reply.Files = value.Files[q.Offset:reply.NextOffset]
		reply.HasMore = reply.NextOffset < len(value.Files)
	case q.FileID != "":
		i := slices.IndexFunc(value.Files, func(f File) bool { return f.ID == q.FileID })
		if i == -1 {
			return reply, ErrFileNotFound
		}
		file := value.Files[i]
		reply.Patch = &Patch{FileID: file.ID}
		ctx, cancel := context.WithTimeout(ctx, queryTime)
		defer cancel()
		actual, err := discover(ctx, value.Repo.Worktree)
		if err != nil || actual != value.Repo {
			if ctx.Err() != nil {
				return reply, ctx.Err()
			}
			reply.Summary.Status, reply.Summary.Reason = StatusExpired, "snapshot_missing"
			reply.Patch = nil
			return reply, nil
		}
		var out []byte
		var truncated bool
		if file.Binary {
			reply.Snapshot, truncated, err = snapshotBlob(ctx, value, file)
		} else {
			args := append(diffArgs(), "--patch", value.Before.Commit, value.After.Commit, "--", file.Path)
			if file.OldPath != "" {
				args = append(args, file.OldPath)
			}
			out, truncated, err = run(ctx, value.Repo.Worktree, nil, maxPatch, args...)
		}
		if err != nil {
			if ctx.Err() != nil {
				return reply, ctx.Err()
			}
			// A moved repository or pruned object can no longer serve this version.
			reply.Summary.Status, reply.Summary.Reason = StatusExpired, "snapshot_missing"
			reply.Patch = nil
			return reply, nil
		}
		reply.Patch.Text = strings.ToValidUTF8(string(out), "\uFFFD")
		reply.Patch.Truncated = truncated
	}
	return reply, nil
}

func diffArgs() []string {
	return []string{"diff-tree", "-r", "--no-commit-id", "--no-abbrev", "-M", "-l1000",
		"--no-ext-diff", "--no-textconv", "--ignore-submodules=none", "--submodule=short",
		"--no-color", "--src-prefix=a/", "--dst-prefix=b/"}
}

type limitedOutput struct {
	buffer    bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedOutput) Write(data []byte) (int, error) {
	n := min(len(data), b.limit-b.buffer.Len())
	_, _ = b.buffer.Write(data[:n])
	b.truncated = b.truncated || n < len(data)
	return len(data), nil
}

func run(ctx context.Context, worktree string, stdin io.Reader, limit int, args ...string) ([]byte, bool, error) {
	// Ignore inherited repository/index overrides. No Git command here runs
	// hooks, external diff drivers, textconv, or worktree content filters.
	options := []string{"--literal-pathspecs", "--no-replace-objects", "-c", "core.logAllRefUpdates=false",
		"-c", "core.hooksPath=" + os.DevNull, "-c", "diff.orderFile=" + os.DevNull, "-c", "color.ui=false"}
	cmd := exec.CommandContext(ctx, "git", append(options, args...)...)
	cmd.Dir = worktree
	cmd.WaitDelay = 500 * time.Millisecond
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "GIT_") && !strings.HasPrefix(entry, "LC_ALL=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1", "GIT_CONFIG_COUNT=0", "LC_ALL=C")
	out := &limitedOutput{limit: limit}
	cmd.Stdin, cmd.Stdout = stdin, out
	err := cmd.Run()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return out.buffer.Bytes(), out.truncated, err
}
