//go:build darwin || linux

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"
)

const (
	storageActive            = "active_workspace"
	storageWork              = "workspace"
	storageHistory           = "long_term"
	storageCache             = "rebuildable_cache"
	storageDeps              = "dependency_cache"
	storageUnknown           = "unknown"
	storageTop               = 20
	storageDefaultEntryLimit = 1_000_000
)

type storageUsage struct {
	Files          int   `json:"files"`
	LogicalBytes   int64 `json:"logical_bytes"`
	AllocatedBytes int64 `json:"allocated_bytes"`
	OpenFiles      int   `json:"observed_open_files"`
}

func (u *storageUsage) add(stat unix.Stat_t, open bool) {
	u.Files++
	u.LogicalBytes += stat.Size
	u.AllocatedBytes += stat.Blocks * 512
	if open {
		u.OpenFiles++
	}
}

type storageLocation struct {
	Path              string `json:"path"`
	Category          string `json:"category,omitempty"`
	Evidence          string `json:"evidence,omitempty"`
	EntriesInspected  int    `json:"entries_inspected,omitempty"`
	EntryLimitReached bool   `json:"entry_limit_reached,omitempty"`
	storageUsage
}

type storageReport struct {
	Protection       string                   `json:"protection"`
	EntryLimit       int                      `json:"entry_limit_per_root"`
	ReadOnly         bool                     `json:"read_only"`
	OpenFilesChecked bool                     `json:"open_files_checked"`
	Roots            []*storageLocation       `json:"roots"`
	Categories       map[string]*storageUsage `json:"categories"`
	Locations        []*storageLocation       `json:"locations"`
	OmittedLocations int                      `json:"omitted_locations"`
	Skipped          map[string]int           `json:"skipped"`
	HardlinkAliases  int                      `json:"hardlink_aliases"`
	Duplicates       storageDuplicates        `json:"duplicates"`
	FilesVisited     int                      `json:"files_visited"`
	storageUsage
}

func workStorageCommand(opts *options) *cobra.Command {
	var verify bool
	var maxEntries int
	cmd := &cobra.Command{
		Use:   "storage [directory...]",
		Short: "inventory local workspace, archive, and cache storage",
		Long: "Inventory local development roots and known tool caches, or only the directories supplied. " +
			"Storage findings are for review and the command makes no changes to scanned files.",
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if maxEntries < 0 {
				return errors.New("--max-entries must be nonnegative")
			}
			report, err := inventoryStorage(cmd.Context(), args, verify, maxEntries)
			if err != nil {
				return err
			}
			if opts.json {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(report)
			}
			return printStorageReport(cmd.OutOrStdout(), report)
		},
	}
	cmd.Flags().BoolVar(&verify, "verify-duplicates", false, "read bounded local candidates to confirm matching SHA-256 content")
	cmd.Flags().IntVar(&maxEntries, "max-entries", storageDefaultEntryLimit, "maximum entries per root (0 for no limit)")
	return cmd
}

func storageDefaultRoots(home string) (work, cache []string) {
	if home == "" {
		return nil, nil
	}
	for _, path := range []string{"Documents/agent-work", "Documents/xxcc", "go/src", "ai", ".codex/worktrees", "Documents/Codex"} {
		work = append(work, filepath.Join(home, path))
	}
	for _, path := range []string{
		"Library/Caches/go-build", "Library/Caches/pip", "Library/pnpm/store", "Library/Developer/Xcode/DerivedData",
		".cache/go-build", ".cache/pip", ".cache/pnpm", ".local/share/pnpm/store", ".npm/_cacache", ".gradle/caches",
	} {
		cache = append(cache, filepath.Join(home, path))
	}
	return work, cache
}

type storageIdentity struct {
	device uint64
	inode  uint64
}

func storageID(stat unix.Stat_t) storageIdentity {
	return storageIdentity{uint64(stat.Dev), stat.Ino}
}

type storageBucket struct {
	path, category, evidence string
}

type storageScanner struct {
	report        storageReport
	home          string
	caches        []string
	working       []string
	now           time.Time
	seenLinks     map[storageIdentity]bool
	locations     map[storageBucket]*storageLocation
	duplicateScan storageDuplicateScan
	processes     storageProcessSnapshot
}

func inventoryStorage(ctx context.Context, args []string, verify bool, maxEntries int) (storageReport, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return storageReport{}, errors.New("cannot determine the home directory for storage privacy boundaries")
	}
	home = storageSystemPath(home)
	work, caches := storageDefaultRoots(home)
	s := storageScanner{
		report: storageReport{
			ReadOnly: true, Protection: "review_only", EntryLimit: maxEntries, Roots: []*storageLocation{}, Locations: []*storageLocation{},
			Categories: map[string]*storageUsage{}, Skipped: map[string]int{},
		},
		home: home, caches: caches, now: time.Now(), seenLinks: map[storageIdentity]bool{},
		locations:     map[storageBucket]*storageLocation{},
		duplicateScan: newStorageDuplicateScan(verify),
	}
	if cwd, err := os.Getwd(); err == nil {
		s.working = append(s.working, storageSystemPath(cwd))
	}
	explicit := len(args) > 0
	if !explicit {
		args = append(work, caches...)
		args = append(args, filepath.Join(home, "go/pkg/mod"))
		args = append(args, storageGVMRoots(home)...)
	}
	roots := make([]string, 0, len(args))
	for _, arg := range args {
		path, err := filepath.Abs(arg)
		if err != nil {
			return storageReport{}, errors.New("cannot resolve storage root")
		}
		path = storageSystemPath(path)
		if !s.allowedPath(path) {
			return storageReport{}, errors.New("storage root is too broad or is within a protected location")
		}
		roots = append(roots, path)
	}
	slices.Sort(roots)
	roots = slices.Compact(roots)
	var covered []string
	for _, path := range roots {
		if !slices.ContainsFunc(covered, func(parent string) bool { return storageWithin(parent, path) }) {
			covered = append(covered, path)
		}
	}
	s.processes = storageOpenFiles(ctx, covered)
	s.report.OpenFilesChecked = s.processes.checked
	for cwd := range s.processes.cwd {
		s.working = append(s.working, cwd)
	}
	seenRoots := map[storageIdentity]bool{}
	for _, path := range covered {
		if err := ctx.Err(); err != nil {
			return storageReport{}, err
		}
		dir, stat, err := openStorageRoot(path)
		if err != nil {
			if !explicit && errors.Is(err, fs.ErrNotExist) {
				continue
			}
			s.report.Skipped["unavailable_roots"]++
			continue
		}
		if seenRoots[storageID(stat)] {
			_ = dir.Close()
			continue
		}
		seenRoots[storageID(stat)] = true
		root := &storageLocation{Path: path}
		s.report.Roots = append(s.report.Roots, root)
		bucket := s.classifyRoot(path)
		s.walk(ctx, dir, path, stat, storageMountID(dir), root, bucket)
		_ = dir.Close()
		if root.EntryLimitReached {
			s.report.Skipped["entry_limit_roots"]++
		}
	}
	if err := ctx.Err(); err != nil {
		return storageReport{}, err
	}
	if explicit && len(s.report.Roots) == 0 {
		return storageReport{}, errors.New("no local storage roots could be opened without following links")
	}
	for _, location := range s.locations {
		s.report.Locations = append(s.report.Locations, location)
	}
	slices.SortFunc(s.report.Locations, func(a, b *storageLocation) int {
		if a.AllocatedBytes != b.AllocatedBytes {
			if a.AllocatedBytes > b.AllocatedBytes {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Path, b.Path)
	})
	if len(s.report.Locations) > storageTop {
		s.report.OmittedLocations = len(s.report.Locations) - storageTop
		s.report.Locations = s.report.Locations[:storageTop]
	}
	s.report.Duplicates = s.duplicateScan.finish(ctx)
	return s.report, ctx.Err()
}

func storageWithin(root, path string) bool {
	return root == path || strings.HasPrefix(path, root+string(filepath.Separator))
}

func (s *storageScanner) allowedPath(path string) bool {
	boundaryPath := strings.ToLower(path)
	boundaryHome := strings.ToLower(s.home)
	if storageWithin(boundaryPath, boundaryHome) {
		return false
	}
	for _, protected := range []string{"/dev", "/proc", "/sys", "/system", "/volumes", "/network", "/private/etc", "/etc",
		"/applications", "/library", "/bin", "/sbin", "/usr", "/opt", "/var/run", "/private/var/run"} {
		if storageWithin(protected, boundaryPath) {
			return false
		}
	}
	if (storageWithin("/users", boundaryPath) || storageWithin("/home", boundaryPath) || storageWithin("/root", boundaryPath)) &&
		!storageWithin(boundaryHome, boundaryPath) {
		return false
	}
	if boundaryPath == "/private" || boundaryPath == "/private/var" || boundaryPath == filepath.Join(boundaryHome, "library") {
		return false
	}
	prefix := ""
	for index, component := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		prefix += "/" + component
		if index == 0 && component == "" {
			return false
		}
		if index == 0 && strings.EqualFold(component, "private") {
			continue
		}
		if storagePrivateName(component) {
			if strings.HasPrefix(component, ".") && s.knownHiddenDirectory(path, prefix) {
				continue
			}
			return false
		}
	}
	return true
}

func (s *storageScanner) knownHiddenDirectory(path, prefix string) bool {
	if prefix == filepath.Join(s.home, ".codex") {
		return storageWithin(filepath.Join(s.home, ".codex/worktrees"), path)
	}
	if prefix == filepath.Join(s.home, ".gvm") {
		return storageDependencyRoot(s.home, path) != ""
	}
	for _, cache := range s.caches {
		if storageWithin(cache, path) && storageWithin(prefix, cache) {
			return true
		}
	}
	return false
}

func storageDependencyRoot(home, path string) string {
	goCache := filepath.Join(home, "go/pkg/mod")
	if storageWithin(goCache, path) {
		return goCache
	}
	pkgsets := filepath.Join(home, ".gvm/pkgsets")
	parts := strings.Split(strings.TrimPrefix(path, pkgsets+"/"), "/")
	if storageWithin(pkgsets, path) && len(parts) >= 4 && !storagePrivateName(parts[0]) &&
		parts[1] == "global" && parts[2] == "pkg" && parts[3] == "mod" {
		return filepath.Join(pkgsets, parts[0], "global/pkg/mod")
	}
	return ""
}

func storageGVMRoots(home string) []string {
	pkgsets := filepath.Join(home, ".gvm/pkgsets")
	dir, _, err := openStorageRoot(pkgsets)
	if err != nil {
		return nil
	}
	defer dir.Close()
	entries, _ := dir.ReadDir(-1)
	var roots []string
	for _, entry := range entries {
		if entry.IsDir() && !storagePrivateName(entry.Name()) {
			roots = append(roots, filepath.Join(pkgsets, entry.Name(), "global/pkg/mod"))
		}
	}
	return roots
}

func storagePrivateName(name string) bool {
	name = strings.ToLower(name)
	if strings.HasPrefix(name, ".") {
		return true
	}
	for _, cloud := range []string{"dropbox", "onedrive", "google drive", "googledrive", "icloud drive"} {
		if name == cloud || strings.HasPrefix(name, cloud+" ") || strings.HasPrefix(name, cloud+"-") {
			return true
		}
	}
	switch name {
	case "desktop", "downloads", "pictures", "movies", "music", "mail", "messages", "photos", "contacts",
		"keychains", "cloudstorage", "mobile documents", "dropbox", "icloud drive", "onedrive", "google drive",
		"session", "sessions", "archived_sessions", "transcript", "transcripts", "brain",
		"private", "credentials", "credential", "secrets", "secret", "kubeconfig", "passwd",
		"application support", "containers", "group containers", "safari", "chrome", "chromium", "firefox", "browser":
		return true
	}
	for _, keyword := range []string{"credential", "kubeconfig", "private_key", "private-key", "service-account-key", "transcript", "secret", "password"} {
		if strings.Contains(name, keyword) {
			return true
		}
	}
	for _, suffix := range []string{".pem", ".key", ".pfx", ".p12", ".jks", ".tfstate", ".sqlite", ".sqlite3", ".db", ".jsonl", ".ndjson", ".mobileconfig", ".icloud", ".photoslibrary"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

func openStorageRoot(path string) (*os.File, unix.Stat_t, error) {
	var stat unix.Stat_t
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, stat, err
	}
	for _, component := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		next, openErr := openStorageDir(fd, component, &stat)
		_ = unix.Close(fd)
		if openErr != nil {
			return nil, stat, openErr
		}
		fd = next
	}
	if !storageLocalFS(fd) {
		_ = unix.Close(fd)
		return nil, stat, fs.ErrPermission
	}
	return os.NewFile(uintptr(fd), path), stat, nil
}

func openStorageDir(parent int, name string, stat *unix.Stat_t) (int, error) {
	if err := unix.Fstatat(parent, name, stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return -1, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR || storageUnavailable(*stat) {
		return -1, fs.ErrPermission
	}
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	var opened unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil || storageID(opened) != storageID(*stat) || storageUnavailable(opened) {
		_ = unix.Close(fd)
		return -1, fs.ErrPermission
	}
	*stat = opened
	return fd, nil
}

func (s *storageScanner) classifyRoot(path string) storageBucket {
	if storageDependencyRoot(s.home, path) != "" {
		return storageBucket{path, storageDeps, "go_module_cache_with_possible_private_dependencies"}
	}
	for _, cache := range s.caches {
		if storageWithin(cache, path) {
			return storageBucket{path, storageCache, "known_tool_cache"}
		}
	}
	if storageWithin(filepath.Join(s.home, "Documents/xxcc"), path) {
		return storageBucket{path, storageHistory, "long_term_root"}
	}
	for _, component := range strings.Split(path, "/") {
		if storageArchiveDir(component) {
			return storageBucket{path, storageHistory, "archive_directory"}
		}
	}
	if name := filepath.Base(path); name == "node_modules" || name == "target" {
		parent, _, err := openStorageRoot(filepath.Dir(path))
		if err == nil {
			defer parent.Close()
			if storageNestedCache(int(parent.Fd()), name) {
				return storageBucket{path, storageCache, "build_lockfile"}
			}
		}
	}
	return storageBucket{path, storageUnknown, "unclassified"}
}

func (s *storageScanner) classifyDir(fd int, path string, stat unix.Stat_t, bucket storageBucket) storageBucket {
	if bucket.category == storageCache || bucket.category == storageDeps || bucket.category == storageHistory {
		return bucket
	}
	var marker unix.Stat_t
	if err := unix.Fstatat(fd, ".git", &marker, unix.AT_SYMLINK_NOFOLLOW); err == nil &&
		(marker.Mode&unix.S_IFMT == unix.S_IFDIR || marker.Mode&unix.S_IFMT == unix.S_IFREG) {
		if slices.ContainsFunc(s.working, func(cwd string) bool { return storageWithin(path, cwd) }) {
			return storageBucket{path, storageActive, "current_working_directory"}
		}
		if s.processes.openTrees[path] {
			return storageBucket{path, storageActive, "observed_open_file"}
		}
		if time.Unix(int64(stat.Mtim.Sec), int64(stat.Mtim.Nsec)).After(s.now.Add(-14 * 24 * time.Hour)) {
			return storageBucket{path, storageActive, "recent_checkout"}
		}
		return storageBucket{path, storageWork, "git_working_tree"}
	}
	if storageArchiveDir(filepath.Base(path)) {
		return storageBucket{path, storageHistory, "archive_directory"}
	}
	if bucket.category == storageUnknown &&
		slices.ContainsFunc(s.working, func(cwd string) bool { return path == cwd }) {
		return storageBucket{path, storageActive, "current_working_directory"}
	}
	return bucket
}

func storageArchiveDir(name string) bool {
	switch strings.ToLower(name) {
	case "archive", "archives", "history", "runs", "reports", "backups":
		return true
	}
	return false
}

func storageNestedCache(fd int, name string) bool {
	switch name {
	case "node_modules":
		return storageHasFile(fd, "package.json") && (storageHasFile(fd, "package-lock.json") ||
			storageHasFile(fd, "pnpm-lock.yaml") || storageHasFile(fd, "yarn.lock") ||
			storageHasFile(fd, "bun.lock") || storageHasFile(fd, "bun.lockb"))
	case "target":
		return storageHasFile(fd, "Cargo.toml") && storageHasFile(fd, "Cargo.lock")
	}
	return false
}

func storageHasFile(fd int, name string) bool {
	var stat unix.Stat_t
	return unix.Fstatat(fd, name, &stat, unix.AT_SYMLINK_NOFOLLOW) == nil && stat.Mode&unix.S_IFMT == unix.S_IFREG
}

func (s *storageScanner) walk(ctx context.Context, dir *os.File, path string, dirStat unix.Stat_t, mount uint64, root *storageLocation, bucket storageBucket) {
	fd := int(dir.Fd())
	bucket = s.classifyDir(fd, path, dirStat, bucket)
	for ctx.Err() == nil {
		entries, readErr := dir.ReadDir(128)
		for _, entry := range entries {
			if ctx.Err() != nil || root.EntryLimitReached {
				return
			}
			if limit := s.report.EntryLimit; limit > 0 && root.EntriesInspected >= limit {
				root.EntryLimitReached = true
				return
			}
			root.EntriesInspected++
			name := entry.Name()
			if storagePrivateName(name) {
				s.report.Skipped["protected_entries"]++
				continue
			}
			var stat unix.Stat_t
			if err := unix.Fstatat(fd, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				s.report.Skipped["unreadable_or_changed"]++
				continue
			}
			if stat.Dev != dirStat.Dev || storageUnavailable(stat) {
				s.report.Skipped["other_filesystem_or_cloud"]++
				continue
			}
			switch stat.Mode & unix.S_IFMT {
			case unix.S_IFDIR:
				childBucket := bucket
				childPath := filepath.Join(path, name)
				if bucket.category != storageDeps && bucket.category != storageCache && bucket.category != storageHistory {
					if name == "mod" && storageDependencyRoot(s.home, childPath) == childPath {
						childBucket = storageBucket{childPath, storageDeps, "go_module_cache_with_possible_private_dependencies"}
					} else if storageNestedCache(fd, name) {
						childBucket = storageBucket{childPath, storageCache, "build_lockfile"}
					}
				}
				child, err := openStorageDir(fd, name, &stat)
				if err != nil {
					s.report.Skipped["unreadable_or_changed"]++
					continue
				}
				childFile := os.NewFile(uintptr(child), childPath)
				if stat.Dev != dirStat.Dev || storageMountID(childFile) != mount {
					s.report.Skipped["other_filesystem_or_cloud"]++
				} else {
					s.walk(ctx, childFile, childPath, stat, mount, root, childBucket)
				}
				_ = childFile.Close()
			case unix.S_IFREG:
				s.report.FilesVisited++
				s.addFile(root, bucket, path, name, stat)
			default:
				s.report.Skipped["links_or_special_files"]++
			}
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				s.report.Skipped["unreadable_directories"]++
			}
			return
		}
	}
}

func (s *storageScanner) addFile(root *storageLocation, bucket storageBucket, dir, name string, stat unix.Stat_t) {
	id := storageID(stat)
	if stat.Nlink > 1 {
		if s.seenLinks[id] {
			s.report.HardlinkAliases++
			return
		}
		s.seenLinks[id] = true
	}
	open := s.processes.inodes[id]
	if !open && len(s.processes.paths) > 0 {
		open = s.processes.paths[filepath.Join(dir, name)]
	}
	if bucket.category == storageWork && open {
		bucket.category, bucket.evidence = storageActive, "observed_open_file"
	}
	s.report.storageUsage.add(stat, open)
	root.storageUsage.add(stat, open)
	if s.report.Categories[bucket.category] == nil {
		s.report.Categories[bucket.category] = &storageUsage{}
	}
	s.report.Categories[bucket.category].add(stat, open)
	if s.locations[bucket] == nil {
		s.locations[bucket] = &storageLocation{Path: bucket.path, Category: bucket.category, Evidence: bucket.evidence}
	}
	s.locations[bucket].storageUsage.add(stat, open)
	if bucket.category != storageDeps && stat.Size >= storageMinDuplicateBytes {
		s.duplicateScan.add(dir, name, stat, bucket.category, open, s.now)
	}
}

func printStorageReport(out io.Writer, report storageReport) error {
	lines := []string{fmt.Sprintf("Read-only inventory  %d file(s)  %s allocated  %s logical",
		report.Files, storageBytes(report.AllocatedBytes), storageBytes(report.LogicalBytes))}
	activity := "Open-file observation unavailable or incomplete"
	if report.OpenFilesChecked {
		activity = "Open files are a point-in-time observation"
	}
	lines = append(lines, fmt.Sprintf("%s. %d observed open. All findings are for review.", activity, report.OpenFiles))
	for _, root := range report.Roots {
		limit := ""
		if root.EntryLimitReached {
			limit = fmt.Sprintf("  (partial at %d entries)", root.EntriesInspected)
		}
		lines = append(lines, fmt.Sprintf("  %9s  %q%s", storageBytes(root.AllocatedBytes), root.Path, limit))
	}
	for _, key := range []string{storageActive, storageWork, storageHistory, storageCache, storageDeps, storageUnknown} {
		if usage := report.Categories[key]; usage != nil {
			lines = append(lines, fmt.Sprintf("  %9s  %s  (%d file(s))", storageBytes(usage.AllocatedBytes), key, usage.Files))
		}
	}
	if len(report.Locations) > 0 {
		lines = append(lines, "Largest locations by allocated bytes")
		for _, location := range report.Locations[:min(8, len(report.Locations))] {
			lines = append(lines, fmt.Sprintf("  %9s  %-17s  %q", storageBytes(location.AllocatedBytes), location.Category, location.Path))
		}
	}
	skipped := 0
	for _, count := range report.Skipped {
		skipped += count
	}
	lines = append(lines, fmt.Sprintf("Duplicates  %d same-size group(s), %d verified content group(s), %d hard-link alias(es), %d skipped entries.",
		report.Duplicates.SizeGroups, report.Duplicates.VerifiedGroups, report.HardlinkAliases, skipped))
	for _, group := range report.Duplicates.Groups[:min(3, len(report.Duplicates.Groups))] {
		lines = append(lines, fmt.Sprintf("  %s  %s each  %d paths", group.Status, storageBytes(group.Size), len(group.Paths)))
		for _, path := range group.Paths[:min(2, len(group.Paths))] {
			lines = append(lines, fmt.Sprintf("    %q", path))
		}
	}
	_, err := fmt.Fprintln(out, strings.Join(lines, "\n"))
	return err
}

func storageBytes(bytes int64) string {
	for index, unit := range []string{"GiB", "MiB", "KiB"} {
		scale := int64(1) << (30 - 10*index)
		if bytes >= scale {
			return fmt.Sprintf("%.1f %s", float64(bytes)/float64(scale), unit)
		}
	}
	return fmt.Sprintf("%d B", bytes)
}
