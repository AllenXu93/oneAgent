package turnreview

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const maxManifestBytes = 4 << 20

// Use the exact regular file from the manifest's checkpoint. A deleted file
// only exists in the baseline. Never follow links or read the live checkout.
func snapshotBlob(ctx context.Context, r record, file File) (*SnapshotBlob, bool, error) {
	commit := r.After.Commit
	if file.Status == "deleted" {
		commit = r.Before.Commit
	}
	if commit == "" || !filepath.IsLocal(file.Path) || filepath.Clean(file.Path) != file.Path {
		return nil, false, ErrFileNotFound
	}
	line, limited, err := run(ctx, r.Repo.Worktree, nil, 8192, "ls-tree", "-lz", commit, "--", file.Path)
	if err != nil {
		return nil, false, err
	}
	header, name, ok := strings.Cut(string(line), "\t")
	fields := strings.Fields(header)
	if limited || !ok || name != file.Path+"\x00" || len(fields) != 4 {
		return nil, false, ErrFileNotFound
	}
	if (fields[0] != "100644" && fields[0] != "100755") || fields[1] != "blob" {
		return nil, false, nil
	}
	size, err := strconv.ParseInt(fields[3], 10, 64)
	if err != nil || size < 0 {
		return nil, false, ErrFileNotFound
	}
	if size > maxFileBytes {
		return nil, true, nil
	}
	data, limited, err := run(ctx, r.Repo.Worktree, nil, maxFileBytes, "cat-file", "blob", fields[2])
	if err != nil {
		return nil, false, err
	}
	if limited || int64(len(data)) != size {
		return nil, false, ErrFileNotFound
	}
	return &SnapshotBlob{Path: filepath.Join(r.Repo.Worktree, file.Path), Data: data}, false, nil
}

func manifest(ctx context.Context, repo repository, before, after point) ([]File, bool, error) {
	args := append(diffArgs(), "--raw", "--numstat", "-z", before.Commit, after.Commit)
	out, limited, err := run(ctx, repo.Worktree, nil, maxManifestBytes, args...)
	if err != nil {
		return nil, false, err
	}
	if limited {
		return nil, false, errCoverage
	}

	skipped := make(map[string]bool)
	for _, path := range slices.Concat(before.Skipped, after.Skipped) {
		skipped[path] = true
	}
	return parseManifest(out, skipped, before.Partial || after.Partial)
}

func parseManifest(out []byte, skipped map[string]bool, partial bool) ([]File, bool, error) {
	var files []File
	byPath := make(map[string]int)
	items := bytes.Split(out, []byte{0})
	for i := 0; i < len(items) && len(items[i]) != 0; {
		raw := string(items[i])
		i++
		isRaw := strings.HasPrefix(raw, ":")
		first, second, name, err := statFields(raw, isRaw)
		if err != nil {
			return nil, false, err
		}
		var oldPath string
		if isRaw || name == "" {
			if i >= len(items) || len(items[i]) == 0 {
				return nil, false, errors.New("missing Git diff path")
			}
			name = string(items[i])
			i++
			if !isRaw || first == "renamed" || first == "copied" {
				if i >= len(items) || len(items[i]) == 0 {
					return nil, false, errors.New("missing Git rename destination")
				}
				oldPath, name = name, string(items[i])
				i++
			}
		}
		// Omitting a file from either snapshot due to a limit can't prove
		// that it was actually added or deleted.
		if skipped[name] || skipped[oldPath] {
			continue
		}
		if isRaw {
			byPath[name] = len(files)
			files = append(files, File{ID: key(oldPath, name), Path: name,
				OldPath: oldPath, Status: first})
			continue
		}
		index, ok := byPath[name]
		if !ok {
			return nil, false, errors.New("Git diff statistics have no matching file")
		}
		file := &files[index]
		file.Binary = first == "-" || second == "-"
		if !file.Binary {
			file.Added, err = strconv.Atoi(first)
			if err != nil {
				return nil, false, err
			}
			file.Deleted, err = strconv.Atoi(second)
			if err != nil {
				return nil, false, err
			}
		}
	}
	slices.SortFunc(files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	return files, partial, nil
}

func statFields(line string, raw bool) (string, string, string, error) {
	if raw {
		fields := strings.Fields(line)
		if len(fields) != 5 || len(fields[4]) == 0 {
			return "", "", "", errors.New("invalid Git diff metadata")
		}
		status := map[byte]string{'A': "added", 'C': "copied", 'D': "deleted", 'M': "modified", 'R': "renamed", 'T': "type_changed"}
		if name, ok := status[fields[4][0]]; ok {
			return name, "", "", nil
		}
		return "", "", "", errors.New("unsupported Git diff type")
	}
	fields := strings.SplitN(line, "\t", 3)
	if len(fields) != 3 {
		return "", "", "", errors.New("invalid Git diff statistics")
	}
	return fields[0], fields[1], fields[2], nil
}
