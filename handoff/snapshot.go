// Package handoff captures the selected working files without changing the
// source index. The receiver checks out a separate copy and verifies its tree.
package handoff

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const maxPatch = 4 << 20

var oid = regexp.MustCompile("^(?:[0-9a-f]{40}|[0-9a-f]{64})$")

type Snapshot struct {
	Subdir string   `json:"subdir,omitempty"`
	Base   string   `json:"base"`
	Tree   string   `json:"tree"`
	Patch  []byte   `json:"patch,omitempty"`
	Paths  []string `json:"paths"`
}

func git(ctx context.Context, dir, index string, input []byte, limit int64, args ...string) ([]byte, error) {
	args = append([]string{"--literal-pathspecs", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false"}, args...)
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	if index != "" {
		cmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+index)
	}
	cmd.Stdin = bytes.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	b, readErr := io.ReadAll(io.LimitReader(out, limit+1))
	if int64(len(b)) > limit || readErr != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if readErr != nil {
			return nil, readErr
		}
		return nil, errors.New("snapshot exceeds size limit; select fewer files")
	}
	if err = cmd.Wait(); err != nil {
		return nil, fmt.Errorf("git %s: %s", args[5], strings.TrimSpace(stderr.String()))
	}
	return b, nil
}

func rootDir(ctx context.Context, dir string) (string, error) {
	b, e := git(ctx, dir, "", nil, 8192, "rev-parse", "--show-toplevel")
	return strings.TrimSuffix(string(b), "\n"), e
}
func Head(ctx context.Context, dir string) (string, error) {
	b, e := git(ctx, dir, "", nil, 128, "rev-parse", "--verify", "HEAD")
	return strings.TrimSpace(string(b)), e
}

func InspectRevision(ctx context.Context, dir string) (Revision, error) {
	out, err := git(ctx, dir, "", nil, 8192, "rev-parse", "HEAD", "--symbolic-full-name", "HEAD")
	if err != nil {
		return Revision{}, err
	}
	head, ref, _ := strings.Cut(strings.TrimSuffix(string(out), "\n"), "\n")
	if !oid.MatchString(head) {
		return Revision{}, errors.New("invalid source commit")
	}
	branch, _ := strings.CutPrefix(ref, "refs/heads/")
	if ref == "HEAD" {
		branch = ""
	}
	return Revision{Head: head, Branch: branch}, nil
}

func RelativeDir(ctx context.Context, dir string) (string, error) {
	prefix, err := git(ctx, dir, "", nil, 8192, "rev-parse", "--show-prefix")
	return strings.TrimSuffix(strings.TrimSuffix(string(prefix), "\n"), "/"), err
}

// Baseline is recorded only for a clean start. Older and dirty sessions
// must name the review scope when publishing.
func Baseline(ctx context.Context, dir string) string {
	head, e := Head(ctx, dir)
	if e != nil {
		return ""
	}
	b, e := git(ctx, dir, "", nil, 1, "status", "--porcelain", "--untracked-files=normal")
	if e != nil || len(b) != 0 {
		return ""
	}
	return head
}
func Changes(ctx context.Context, dir, base string) ([]string, error) {
	if !oid.MatchString(base) {
		return nil, errors.New("invalid base commit")
	}
	root, e := rootDir(ctx, dir)
	if e != nil {
		return nil, e
	}
	var paths []string
	for _, args := range [][]string{{"diff", "--name-only", "--no-renames", "-z", base, "--"}, {"ls-files", "--others", "--exclude-standard", "-z"}} {
		b, e := git(ctx, root, "", nil, 1<<20, args...)
		if e != nil {
			return nil, e
		}
		for _, p := range bytes.Split(b, []byte{0}) {
			if len(p) > 0 {
				paths = append(paths, string(p))
			}
		}
	}
	slices.Sort(paths)
	return slices.Compact(paths), nil
}

func Capture(ctx context.Context, dir, base string, paths []string) (Snapshot, error) {
	var s Snapshot
	root, e := rootDir(ctx, dir)
	if e != nil {
		return s, e
	}
	available, e := Changes(ctx, root, base)
	if e != nil {
		return s, e
	}
	if len(paths) == 0 && len(available) > 0 {
		return s, errors.New("select at least one changed file")
	}
	tmp, e := os.MkdirTemp("", "oneagent-index-")
	if e != nil {
		return s, e
	}
	defer os.RemoveAll(tmp)
	index := filepath.Join(tmp, "index")
	if _, e = git(ctx, root, index, nil, 1024, "read-tree", base); e != nil {
		return s, e
	}
	for _, p := range paths {
		if _, ok := slices.BinarySearch(available, p); !ok {
			return s, fmt.Errorf("file is no longer among the changes: %s", p)
		}
		// git add -A handles a deletion including paths whose parents disappeared.
		if _, e = git(ctx, root, index, nil, 1024, "add", "-A", "--", p); e != nil {
			return s, e
		}
	}
	selected, e := git(ctx, root, index, nil, 1<<20, "diff", "--cached", "--no-renames", "--name-only", "-z", base, "--")
	if e != nil {
		return s, e
	}
	var staged []string
	if len(selected) > 0 {
		staged = strings.Split(strings.TrimSuffix(string(selected), "\x00"), "\x00")
	}
	expected := slices.Clone(paths)
	slices.Sort(staged)
	slices.Sort(expected)
	if !slices.Equal(staged, expected) {
		return s, errors.New("changed file selection is stale; scan the workspace again")
	}
	tree, e := git(ctx, root, index, nil, 128, "write-tree")
	if e != nil {
		return s, e
	}
	patch, e := git(ctx, root, index, nil, maxPatch, "diff", "--cached", "--no-ext-diff", "--no-textconv", "--no-renames", "--binary", "--full-index", base, "--")
	if e != nil {
		return s, e
	}
	subdir, e := RelativeDir(ctx, dir)
	if e != nil {
		return s, e
	}
	return Snapshot{Subdir: subdir, Base: base, Tree: strings.TrimSpace(string(tree)), Patch: patch, Paths: paths}, nil
}

// Restore creates an isolated checkout. It never changes the destination workspace.
func (s Snapshot) Restore(ctx context.Context, repo, parent string) (string, error) {
	if !oid.MatchString(s.Base) || !oid.MatchString(s.Tree) || len(s.Patch) > maxPatch {
		return "", errors.New("invalid snapshot")
	}
	if e := os.MkdirAll(parent, 0700); e != nil {
		return "", e
	}
	dir, e := os.MkdirTemp(parent, "review-")
	if e != nil {
		return "", e
	}
	done := false
	defer func() {
		if !done {
			_ = os.RemoveAll(dir)
		}
	}()
	repository, e := rootDir(ctx, repo)
	if e != nil {
		return "", e
	}
	if _, e = git(ctx, repository, "", nil, 1024, "clone", "--local", "--no-hardlinks", "--no-checkout", "--", repository, dir); e != nil {
		return "", e
	}
	if _, e = git(ctx, dir, "", nil, 1024, "checkout", "--detach", s.Base); e != nil {
		return "", fmt.Errorf("destination needs base commit %s: %w", s.Base, e)
	}
	if len(s.Patch) > 0 {
		if _, e = git(ctx, dir, "", s.Patch, 1024, "apply", "--index", "--binary", "--whitespace=nowarn", "-"); e != nil {
			return "", e
		}
	}
	tree, e := git(ctx, dir, "", nil, 128, "write-tree")
	if e != nil {
		return "", e
	}
	if strings.TrimSpace(string(tree)) != s.Tree {
		return "", errors.New("restored tree differs from published snapshot")
	}
	cwd, err := WorkingDir(dir, s.Subdir)
	if err != nil {
		return "", err
	}
	done = true
	return cwd, nil
}

// WorkingDir resolves a repository-relative working directory inside a checkout.
func WorkingDir(dir, subdir string) (string, error) {
	if !filepath.IsAbs(dir) || (subdir != "" && (!filepath.IsLocal(subdir) || filepath.Clean(subdir) != subdir)) {
		return "", errors.New("invalid workspace working directory")
	}
	cwd := filepath.Join(dir, subdir)
	actual, err := filepath.EvalSymlinks(cwd)
	root, rootErr := filepath.EvalSymlinks(dir)
	if err != nil || rootErr != nil || actual != filepath.Join(root, subdir) {
		return "", errors.New("working directory is missing or symlinked in the workspace")
	}
	stat, err := os.Stat(actual)
	if err != nil || !stat.IsDir() {
		return "", errors.New("workspace working directory is unavailable")
	}
	return cwd, nil
}
