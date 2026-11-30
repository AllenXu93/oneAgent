package turnreview

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	maxSnapshotBytes = 256 << 20
	maxFileBytes     = 4 << 20
	maxPathsBytes    = 16 << 20
	maxSnapshotFiles = 60_000
)

var (
	errNoRepository = errors.New("no Git worktree")
	errCoverage     = errors.New("worktree exceeds checkpoint limits")
)

func discover(ctx context.Context, cwd string) (repository, error) {
	if !filepath.IsAbs(cwd) {
		return repository{}, errNoRepository
	}
	out, _, err := run(ctx, cwd, nil, 128<<10, "rev-parse", "--path-format=absolute",
		"--show-toplevel", "--absolute-git-dir", "--git-common-dir")
	if err != nil {
		if ctx.Err() != nil {
			return repository{}, ctx.Err()
		}
		return repository{}, errNoRepository
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(lines) != 3 {
		return repository{}, fmt.Errorf("unexpected Git worktree identity")
	}
	return repository{Worktree: lines[0], GitDir: lines[1], Common: lines[2]}, nil
}

func head(ctx context.Context, repo repository) (commit, branch string, err error) {
	ref, _, refErr := run(ctx, repo.Worktree, nil, 32<<10, "symbolic-ref", "-q", "HEAD")
	branch = strings.TrimSuffix(string(ref), "\n")
	data, _, err := run(ctx, repo.Worktree, nil, 128, "rev-parse", "--verify", "HEAD")
	if refErr == nil && branch != "" && err != nil && ctx.Err() == nil {
		// A symbolic HEAD whose branch does not exist yet is an unborn repository.
		_, _, branchErr := run(ctx, repo.Worktree, nil, 128, "show-ref", "--verify", "--quiet", branch)
		var exit *exec.ExitError
		if errors.As(branchErr, &exit) && exit.ExitCode() == 1 {
			return "", branch, nil
		}
	}
	return strings.TrimSpace(string(data)), branch, err
}

type candidate struct {
	mode, oid string
	sparse    bool
}

func candidates(ctx context.Context, repo repository, commit string) (map[string]candidate, error) {
	paths := make(map[string]candidate)
	if commit != "" {
		out, limited, err := run(ctx, repo.Worktree, nil, maxPathsBytes, "ls-tree", "-rz", "--full-tree", commit)
		if err != nil {
			return nil, err
		}
		if limited {
			return nil, errCoverage
		}
		for item := range bytes.SplitSeq(out, []byte{0}) {
			if len(item) == 0 {
				continue
			}
			fields, name, _ := strings.Cut(string(item), "\t")
			values := strings.Fields(fields)
			if len(values) != 3 {
				return nil, errors.New("invalid Git tree output")
			}
			paths[name] = candidate{mode: values[0], oid: values[2]}
		}
	}
	out, limited, err := run(ctx, repo.Worktree, nil, maxPathsBytes, "ls-files", "-tz", "--stage", "--cached")
	if err != nil {
		return nil, err
	}
	if limited {
		return nil, errCoverage
	}
	for item := range bytes.SplitSeq(out, []byte{0}) {
		if len(item) == 0 {
			continue
		}
		fields, name, _ := strings.Cut(string(item), "\t")
		values := strings.Fields(fields)
		if len(values) != 4 {
			return nil, errors.New("invalid Git index output")
		}
		// Conflicts are represented by the file currently in the worktree.
		if values[3] == "0" {
			paths[name] = candidate{mode: values[1], oid: values[2], sparse: values[0] == "S"}
		} else {
			paths[name] = candidate{}
		}
	}
	out, limited, err = run(ctx, repo.Worktree, nil, maxPathsBytes, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	if limited {
		return nil, errCoverage
	}
	for item := range bytes.SplitSeq(out, []byte{0}) {
		name := string(item)
		if name != "" {
			if _, tracked := paths[name]; !tracked {
				paths[name] = candidate{}
			}
		}
	}
	if len(paths) > maxSnapshotFiles {
		return nil, errCoverage
	}
	return paths, nil
}

type sourceFile struct {
	mode, oid string
	file      *os.File
	data      string
	size      int64
	modified  time.Time
}

// worktreeFile reads working bytes without invoking clean filters or reading outside
// the worktree. Sparse tracked entries carry their existing object when absent.
func worktreeFile(root *os.Root, path string, entry candidate) (sourceFile, bool, error) {
	var file sourceFile
	if !filepath.IsLocal(path) || entry.mode == "160000" || strings.HasSuffix(path, "/") {
		return file, true, nil
	}
	stat, err := root.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		if entry.sparse {
			file.mode, file.oid = entry.mode, entry.oid
		}
		return file, false, nil
	}
	if err != nil {
		return file, true, nil
	}
	switch {
	case stat.Mode()&os.ModeSymlink != 0:
		target, err := root.Readlink(path)
		if err != nil {
			return file, true, nil
		}
		file.mode, file.data, file.size = "120000", target, int64(len(target))
	case stat.Mode().IsRegular():
		if stat.Size() > maxFileBytes {
			return file, true, nil
		}
		f, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return file, true, nil
		}
		opened, err := f.Stat()
		if err != nil || !os.SameFile(stat, opened) || !opened.Mode().IsRegular() || opened.Size() != stat.Size() {
			f.Close()
			return file, true, nil
		}
		file.mode, file.file, file.size, file.modified = "100644", f, stat.Size(), opened.ModTime()
		if stat.Mode()&0100 != 0 {
			file.mode = "100755"
		}
	case stat.IsDir():
		// A file replaced by a directory is absent at the old path.
	default:
		return file, true, nil
	}
	return file, false, nil
}

func snapshot(ctx context.Context, repo repository, ref string) (point, error) {
	commit, branch, err := head(ctx, repo)
	if err != nil {
		return point{}, err
	}
	startHeadLog := headLog(repo)
	paths, err := candidates(ctx, repo, commit)
	if err != nil {
		return point{}, err
	}
	names := make([]string, 0, len(paths))
	for name := range paths {
		names = append(names, name)
	}
	slices.Sort(names)
	root, err := os.OpenRoot(repo.Worktree)
	if err != nil {
		return point{}, err
	}
	defer root.Close()
	p := point{Head: commit, Branch: branch, HeadLog: startHeadLog}
	reader, writer := io.Pipe()
	complete := make(chan struct{})
	go func() {
		defer close(complete)
		bw := bufio.NewWriter(writer)
		err := writeSnapshot(ctx, bw, root, ref, names, paths, &p)
		if err == nil {
			err = bw.Flush()
		}
		writer.CloseWithError(err)
	}()
	_, _, gitErr := run(ctx, repo.Worktree, reader, 0, "fast-import", "--quiet", "--done")
	reader.Close()
	<-complete
	if gitErr != nil {
		return p, gitErr
	}
	finishedHead, finishedBranch, err := head(ctx, repo)
	if err != nil {
		return p, err
	}
	if finishedHead != p.Head || finishedBranch != p.Branch || headLog(repo) != p.HeadLog {
		p.Unstable = true
	}
	out, _, err := run(ctx, repo.Worktree, nil, 128, "rev-parse", "--verify", ref)
	p.Commit = strings.TrimSpace(string(out))
	return p, err
}

func writeSnapshot(ctx context.Context, w io.Writer, root *os.Root, ref string, paths []string, entries map[string]candidate, p *point) error {
	var tree bytes.Buffer
	parents := make(map[string]bool)
	buffer := make([]byte, maxFileBytes)
	var opened *os.Root
	var openedPath string
	closeParent := func() {
		if opened == nil {
			return
		}
		captured, capturedErr := opened.Stat(".")
		current, currentErr := root.Lstat(openedPath)
		if capturedErr != nil || currentErr != nil || !os.SameFile(captured, current) {
			p.Unstable = true
		}
		opened.Close()
	}
	defer closeParent()
	for i, path := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		parent := filepath.Dir(path)
		entry := entries[path]
		if !directory(root, parent, parents) {
			// For example, a directory replaced by a symbolic link has
			// no tracked children in the working tree. Sparseness is
			// separate: an absent sparse directory keeps its index object.
			if entry.sparse && entry.mode != "160000" {
				fmt.Fprintf(&tree, "M %s %s %s\n", entry.mode, entry.oid, quote(path))
			} else if _, err := root.Lstat(parent); err == nil {
				p.Skipped = append(p.Skipped, path)
			}
			continue
		}
		// Neighboring files share a parent. Keep one rooted directory open
		// so we only traverse the full parent path once for each group.
		fileRoot, filePath := root, path
		if parent != "." && filepath.IsLocal(path) && !strings.HasSuffix(path, "/") {
			if parent != openedPath {
				closeParent()
				opened, _ = root.OpenRoot(parent)
				openedPath = parent
			}
			if opened != nil {
				fileRoot, filePath = opened, filepath.Base(path)
			}
		}
		f, skipped, err := worktreeFile(fileRoot, filePath, entry)
		if err != nil {
			return err
		}
		if skipped || entry.oid == "" && f.size > maxSnapshotBytes-p.Bytes {
			if f.file != nil {
				f.file.Close()
			}
			p.Skipped = append(p.Skipped, path)
			continue
		}
		if f.mode == "" {
			continue
		}
		if f.oid == "" {
			data, err := readBlob(f, buffer, p)
			if err != nil {
				return err
			}
			if oid := entry.oid; matchesBlob(oid, data) {
				f.oid = oid
			} else {
				if f.size > maxSnapshotBytes-p.Bytes {
					p.Skipped = append(p.Skipped, path)
					continue
				}
				f.oid = ":" + strconv.Itoa(i+1)
				if err := writeObject(w, f.oid, data); err != nil {
					return err
				}
				p.Bytes += f.size
			}
		}
		// Git paths are C-quoted, including arbitrary Unix filename bytes.
		fmt.Fprintf(&tree, "M %s %s %s\n", f.mode, f.oid, quote(path))
	}
	// A separate ref per boundary makes the write atomic and keeps both commits
	// reachable for Git's normal garbage collector, without touching its index.
	if _, err := fmt.Fprintf(w, "commit %s\ncommitter oneAgent <checkpoint@oneagent.invalid> 1 +0000\ndata 0\ndeleteall\n", ref); err != nil {
		return err
	}
	if _, err := tree.WriteTo(w); err != nil {
		return err
	}
	_, err := io.WriteString(w, "\ndone\n")
	p.Partial = len(p.Skipped) > 0
	return err
}

func directory(root *os.Root, path string, parents map[string]bool) bool {
	if path == "." {
		return true
	}
	if valid, ok := parents[path]; ok {
		return valid
	}
	var valid bool
	if directory(root, filepath.Dir(path), parents) {
		info, err := root.Lstat(path)
		valid = err == nil && info.IsDir()
		if valid {
			// A tracked directory can later become an independent repository.
			// Its files are outside this worktree's snapshot boundary.
			_, nested := root.Lstat(filepath.Join(path, ".git"))
			valid = errors.Is(nested, os.ErrNotExist)
		}
	}
	parents[path] = valid
	return valid
}

func headLog(repo repository) string {
	info, err := os.Stat(filepath.Join(repo.GitDir, "logs", "HEAD"))
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano())
}

// Compare raw worktree bytes with the Git blob, without trusting index stat
// flags or invoking the repository's clean filters.
func matchesBlob(oid string, data []byte) bool {
	var digest hash.Hash
	switch len(oid) {
	case 2 * sha1.Size:
		digest = sha1.New()
	case 2 * sha256.Size:
		digest = sha256.New()
	default:
		return false
	}
	header := strconv.AppendInt([]byte("blob "), int64(len(data)), 10)
	_, _ = digest.Write(append(header, 0))
	_, _ = digest.Write(data)
	return hex.EncodeToString(digest.Sum(nil)) == oid
}

func readBlob(f sourceFile, buffer []byte, p *point) ([]byte, error) {
	if f.file == nil {
		return []byte(f.data), nil
	}
	defer f.file.Close()
	data := buffer[:f.size]
	_, err := io.ReadFull(f.file, data)
	info, statErr := f.file.Stat()
	if statErr != nil || info.Size() != f.size || !info.ModTime().Equal(f.modified) {
		p.Unstable = true
	}
	return data, err
}

func writeObject(w io.Writer, oid string, data []byte) error {
	if _, err := fmt.Fprintf(w, "blob\nmark %s\ndata %d\n", oid, len(data)); err != nil {
		return err
	}
	if _, err := w.Write(data); err != nil {
		return err
	}
	_, err := io.WriteString(w, "\n")
	return err
}

func quote(path string) string {
	var quoted strings.Builder
	quoted.WriteByte('"')
	for _, c := range []byte(path) {
		if c < 32 || c >= 127 || c == '\\' || c == '"' {
			quoted.WriteByte('\\')
			quoted.WriteByte('0' + c>>6)
			quoted.WriteByte('0' + (c>>3)&7)
			quoted.WriteByte('0' + c&7)
		} else {
			quoted.WriteByte(c)
		}
	}
	quoted.WriteByte('"')
	return quoted.String()
}
