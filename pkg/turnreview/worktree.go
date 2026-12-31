package turnreview

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// WorktreeReview is a local, live comparison with HEAD. It is never saved
// as a turn record or used for publishing artifacts.
type WorktreeReview struct {
	Summary   Summary
	Files     []File
	Branch    string
	repo      repository
	base      string
	untracked map[string]bool
}

func workingDiff(args ...string) []string {
	return append([]string{"-c", "core.fsmonitor=false", "diff", "--no-ext-diff", "--no-textconv",
		"--no-color", "-M", "-l1000", "--ignore-submodules=all", "--src-prefix=a/", "--dst-prefix=b/"}, args...)
}

// ReadWorktree only follows attachments registered by Git in the same repository.
func ReadWorktree(ctx context.Context, cwd, attached string) (*WorktreeReview, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTime)
	defer cancel()
	repo, err := discover(ctx, cwd)
	if errors.Is(err, errNoRepository) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if attached != "" && attached != repo.Worktree {
		paths, limited, err := run(ctx, repo.Worktree, nil, maxManifestBytes, "worktree", "list", "--porcelain", "-z")
		if err != nil || limited || !slices.Contains(strings.Split(string(paths), "\x00"), "worktree "+attached) {
			return nil, errNoRepository
		}
		other, err := discover(ctx, attached)
		if err != nil || other.Common != repo.Common || other.Worktree != attached {
			return nil, errNoRepository
		}
		repo = other
	}
	base, branch, err := head(ctx, repo)
	if err != nil {
		return nil, err
	}
	w := &WorktreeReview{repo: repo, base: base, Branch: strings.TrimPrefix(branch, "refs/heads/"), untracked: map[string]bool{}}
	if base != "" {
		raw, limited, err := run(ctx, repo.Worktree, nil, maxManifestBytes, workingDiff("--raw", "--numstat", "-z", base, "--")...)
		if err != nil {
			return nil, err
		}
		if limited {
			return nil, errCoverage
		}
		w.Files, _, err = parseManifest(raw, nil, false)
		if err != nil {
			return nil, err
		}
	}
	args := []string{"-c", "core.fsmonitor=false", "ls-files", "--others", "--exclude-standard", "-z"}
	if base == "" {
		args = append(args, "--cached", "--deduplicate")
	}
	names, limited, err := run(ctx, repo.Worktree, nil, maxManifestBytes, args...)
	if err != nil {
		return nil, err
	}
	if limited {
		return nil, errCoverage
	}
	root, err := os.OpenRoot(repo.Worktree)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	seen := map[string]bool{}
	for _, f := range w.Files {
		seen[f.Path] = true
		seen[f.OldPath] = true
	}
	const fileLimit = 500
	const readLimit = 32 << 20
	total := 0
	var buffer []byte
	for name := range strings.SplitSeq(string(names), "\x00") {
		if name == "" || seen[name] {
			continue
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if len(w.Files) >= fileLimit || total >= readLimit {
			w.Summary.Partial = true
			break
		}
		if buffer == nil {
			buffer = make([]byte, maxFileBytes)
		}
		data, err := readNewFile(root, name, buffer)
		if err != nil {
			w.Summary.Partial = true
			continue
		}
		total += len(data)
		f := File{ID: key("", name), Path: name, Status: "added", Binary: bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0}
		if !f.Binary && len(data) > 0 {
			f.Added = bytes.Count(data, []byte{'\n'})
			if data[len(data)-1] != '\n' {
				f.Added++
			}
		}
		w.untracked[f.ID] = true
		w.Files = append(w.Files, f)
	}
	if len(w.Files) > fileLimit {
		w.Files = w.Files[:fileLimit]
		w.Summary.Partial = true
	}
	slices.SortFunc(w.Files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	s := &w.Summary
	s.Status, s.Version, s.FileCount = StatusReady, key(repo.Worktree, base), len(w.Files)
	if len(w.Files) == 0 {
		s.Status = StatusEmpty
	}
	for _, f := range w.Files {
		s.Added += f.Added
		s.Deleted += f.Deleted
	}
	return w, nil
}

func readNewFile(root *os.Root, name string, buf []byte) ([]byte, error) {
	f, skip, err := worktreeFile(root, name, candidate{})
	if err != nil || skip || f.mode == "" {
		return nil, ErrFileNotFound
	}
	var p point
	data, err := readBlob(f, buf, &p)
	if p.Unstable {
		return nil, ErrVersion
	}
	return data, err
}

func (w *WorktreeReview) Patch(ctx context.Context, id string) (*Patch, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTime)
	defer cancel()
	idx := slices.IndexFunc(w.Files, func(f File) bool { return f.ID == id })
	if idx < 0 {
		return nil, ErrFileNotFound
	}
	f := w.Files[idx]
	repo, err := discover(ctx, w.repo.Worktree)
	if err != nil || repo != w.repo {
		return nil, ErrVersion
	}
	args := workingDiff("--patch", w.base, "--", f.Path)
	if f.OldPath != "" {
		args = append(args, f.OldPath)
	}
	var stdin *bytes.Reader
	if w.untracked[id] {
		root, err := os.OpenRoot(repo.Worktree)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		data, err := readNewFile(root, f.Path, make([]byte, maxFileBytes))
		if err != nil {
			return nil, err
		}
		stdin = bytes.NewReader(data)
		args = workingDiff("--no-index", "--", os.DevNull, "-")
	}
	var out []byte
	var truncated bool
	if stdin != nil {
		out, truncated, err = run(ctx, repo.Worktree, stdin, maxPatch, args...)
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			err = nil
		}
	} else {
		out, truncated, err = run(ctx, repo.Worktree, nil, maxPatch, args...)
	}
	if err != nil {
		return nil, err
	}
	return &Patch{FileID: id, Text: strings.ToValidUTF8(string(out), "�"), Truncated: truncated}, nil
}
