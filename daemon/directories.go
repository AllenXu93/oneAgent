//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
	"golang.org/x/sys/unix"
)

type directoryPage = gatewayapi.AssistantDirectory

var errBrowse = errors.New("无法浏览此目录，请确认目录存在且在机器允许的范围内")

// Only the source daemon decides the roots. An explicit empty list disables
// browsing without disabling remote sessions or changing workspace registration.
func (d *daemon) browseRoots() []string {
	roots := d.cfg.Remote.BrowseRoots
	if roots == nil {
		if home, err := os.UserHomeDir(); err == nil {
			roots = append(roots, home)
		}
	}
	var allowed []string
	for _, path := range roots {
		if !filepath.IsAbs(path) || d.cfg.Excluded(path) {
			continue
		}
		root, err := filepath.EvalSymlinks(path)
		if err != nil || root != filepath.Clean(path) || root == "/" || !visibleDirectory(root) || len(root) > 4096 {
			continue
		}
		if info, err := os.Stat(root); err == nil && info.IsDir() {
			allowed = append(allowed, root)
		}
	}
	slices.Sort(allowed)
	return slices.Compact(allowed)
}

func visibleDirectory(path string) bool {
	return utf8.ValidString(path) && !strings.HasPrefix(path, ".") && !strings.Contains(path, "/.") &&
		strings.IndexFunc(path, unicode.IsControl) == -1
}

// Open every component relative to the previous descriptor. A rename to a
// symlink between validation and open must not redirect a listing.
func (d *daemon) openBrowseDir(path string) (*os.File, error) {
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, errBrowse
	}
	current := os.NewFile(uintptr(fd), "/")
	var excludes []os.FileInfo
	for _, excluded := range d.cfg.Collect.ExcludeDirs {
		if info, err := os.Stat(excluded); err == nil {
			excludes = append(excludes, info)
		}
	}
	for _, component := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		next, err := unix.Openat(int(current.Fd()), component, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		current.Close()
		if err != nil {
			return nil, errBrowse
		}
		current = os.NewFile(uintptr(next), path)
		// Also protect case-insensitive filesystems and alternate spellings.
		if len(excludes) > 0 {
			info, err := current.Stat()
			if err != nil || slices.ContainsFunc(excludes, func(excluded os.FileInfo) bool { return os.SameFile(info, excluded) }) {
				current.Close()
				return nil, errBrowse
			}
		}
	}
	return current, nil
}

func (d *daemon) browseDirectories(ctx context.Context, path, after string) (directoryPage, error) {
	if !d.cfg.Remote.AcceptCommands {
		return directoryPage{}, errBrowse
	}
	return d.directoryPage(ctx, path, after)
}

func (d *daemon) directoryPage(ctx context.Context, path, after string) (directoryPage, error) {
	page := directoryPage{Path: path, Entries: []string{}}
	if len(path) > 4096 || len(after) > 4096 || !visibleDirectory(path) ||
		(path != "" && (!filepath.IsAbs(path) || filepath.Clean(path) != path)) {
		return page, errBrowse
	}
	roots := d.browseRoots()
	// Keep one page and a lookahead even for very large directories. The
	// cursor is the last name, so new siblings cannot shift an offset.
	const limit = 64
	add := func(name string) {
		if name <= after {
			return
		}
		i, _ := slices.BinarySearch(page.Entries, name)
		if i > limit {
			return
		}
		page.Entries = slices.Insert(page.Entries, i, name)
		if len(page.Entries) > limit+1 {
			page.Entries = page.Entries[:limit+1]
		}
	}
	if path == "" {
		for _, root := range roots {
			add(root)
		}
	} else {
		dir, parent, err := d.authorizedDirectory(path, roots)
		if err != nil {
			return page, err
		}
		defer dir.Close()
		page.Parent = parent
		for {
			if err := ctx.Err(); err != nil {
				return page, err
			}
			entries, err := dir.ReadDir(128)
			for _, entry := range entries {
				if !entry.IsDir() || !visibleDirectory(entry.Name()) {
					continue
				}
				child := filepath.Join(path, entry.Name())
				if len(child) <= 4096 && (len(d.cfg.Collect.ExcludeDirs) == 0 || !d.cfg.Excluded(child)) {
					add(entry.Name())
				}
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				return page, errBrowse
			}
		}
	}
	// Bound escaped JSON as well as the number of rows for long root paths.
	size := 0
	for i, name := range page.Entries {
		size += len(name)
		if i == limit || size > 12<<10 {
			page.Entries = page.Entries[:i]
			page.Next = page.Entries[i-1]
			break
		}
	}
	return page, nil
}

// Check the same policy for listing, binding and every later tool read.
// Opening the directory is sufficient for validation. Do not enumerate it.
func (d *daemon) authorizedDirectory(path string, roots []string) (*os.File, string, error) {
	if len(path) > 4096 || !filepath.IsAbs(path) || path != filepath.Clean(path) || !visibleDirectory(path) || d.cfg.Excluded(path) {
		return nil, "", errBrowse
	}
	for _, root := range roots {
		if path == root || strings.HasPrefix(path, root+"/") {
			parent := ""
			if path != root {
				parent = filepath.Dir(path)
			}
			dir, err := d.openBrowseDir(path)
			return dir, parent, err
		}
	}
	return nil, "", errBrowse
}
func (d *daemon) validateAssistantDirectory(path string) error {
	dir, _, err := d.authorizedDirectory(path, d.browseRoots())
	if err == nil {
		dir.Close()
	}
	return err
}
