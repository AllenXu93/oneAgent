//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"
)

const (
	cleanupMaxEntries = 32
	cleanupMaxPlan    = 256 << 10
	recoveryDirectory = ".oneagent-recovery"
	recoveryManifest  = "manifest.json"
)

type cleanupIdentity [2]uint64

type cleanupFile struct {
	Path     string          `json:"original_path"`
	Parent   cleanupIdentity `json:"parent_identity"`
	Identity cleanupIdentity `json:"identity"`
	Size     int64           `json:"size"`
	Mode     uint32          `json:"mode"`
	Modified [2]int64        `json:"modified"`
	Changed  [2]int64        `json:"changed"`
	SHA256   string          `json:"sha256"`
}

type cleanupPlan struct {
	Version    int             `json:"version"`
	Root       string          `json:"root,omitempty"`
	Scope      cleanupIdentity `json:"root_identity"`
	WorkSource string          `json:"work_source,omitempty"`
	Entries    []cleanupFile   `json:"entries"`
}

func workCleanupCommand(opts *options) *cobra.Command {
	var root, manifest, approved string
	var dryRun, apply, restore, purge bool
	cmd := &cobra.Command{
		Use: "cleanup [absolute-file...]", Short: "preview, move, restore, or purge files using a cleanup manifest",
		RunE: func(cmd *cobra.Command, args []string) error {
			if (apply && (restore || purge)) || (restore && purge) ||
				((apply || restore || purge) && (dryRun || len(args) != 0 || root != "")) {
				return errors.New("choose one of preview, --apply, --restore, or --purge; approved operations take paths from the manifest")
			}
			if apply || restore || purge {
				plan, raw, err := readCleanupPlan(manifest, approved)
				if err != nil {
					return err
				}
				action := cleanupApply
				if restore {
					action = cleanupRestore
				} else if purge {
					action = cleanupPurge
				}
				journal, err := executeCleanup(cmd.Context(), opts, plan, raw, approved, action, time.Now())
				if journal != "" {
					fmt.Fprintln(cmd.ErrOrStderr(), journal)
				}
				return err
			}
			if manifest != "" || approved != "" {
				return errors.New("--manifest and --approve require --apply, --restore, or --purge")
			}
			plan, err := previewCleanup(cmd.Context(), opts, root, args)
			if err != nil {
				return err
			}
			raw, err := encodeCleanupPlan(plan)
			if err != nil {
				return err
			}
			_, err = cmd.OutOrStdout().Write(raw)
			return err
		},
	}
	cmd.Flags().StringVar(&root, "root", "", "authorized root for the files being previewed")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "preview only, the default")
	cmd.Flags().BoolVar(&apply, "apply", false, "move files into local recovery")
	cmd.Flags().BoolVar(&restore, "restore", false, "recover files to their original paths")
	cmd.Flags().BoolVar(&purge, "purge", false, "permanently delete approved files held in recovery for at least 30 days")
	cmd.Flags().StringVar(&manifest, "manifest", "", "path to a reviewed JSON cleanup manifest")
	cmd.Flags().StringVar(&approved, "approve", "", "SHA-256 of the reviewed manifest")
	return cmd
}

func cleanupID(stat unix.Stat_t) cleanupIdentity {
	return cleanupIdentity{uint64(stat.Dev), stat.Ino}
}

func cleanupPathOK(path string) bool {
	return len(path) <= 4096 && utf8.ValidString(path) && !strings.ContainsFunc(path, unicode.IsControl) &&
		filepath.IsAbs(path) && filepath.Clean(path) == path && path != string(filepath.Separator)
}

func cleanupRoot(opts *options, root string) (config.Config, *os.File, unix.Stat_t, error) {
	var stat unix.Stat_t
	cfg, err := config.Load(opts.config)
	if err != nil {
		return cfg, nil, stat, errors.New("cannot load OneAgent work configuration")
	}
	if !cleanupPathOK(root) || cfg.Excluded(root) {
		return cfg, nil, stat, errors.New("cleanup root is ineligible")
	}
	authorized := slices.ContainsFunc(cfg.Work.Roots, func(allowed string) bool {
		if !filepath.IsAbs(allowed) {
			return false
		}
		canonical, err := filepath.EvalSymlinks(allowed)
		return err == nil && storageWithin(canonical, root)
	})
	home, err := os.UserHomeDir()
	home = storageSystemPath(home)
	boundary := storageScanner{home: home}
	if err != nil || !authorized || !boundary.allowedPath(root) {
		return cfg, nil, stat, errors.New("cleanup root must be an eligible directory under a configured work root")
	}
	dir, stat, err := openStorageRoot(root)
	if err != nil {
		return cfg, nil, stat, errors.New("cannot securely open cleanup root")
	}
	return cfg, dir, stat, nil
}

func previewCleanup(ctx context.Context, opts *options, root string, paths []string) (cleanupPlan, error) {
	plan := cleanupPlan{Version: 1, Entries: []cleanupFile{}}
	if root == "" && len(paths) == 0 {
		return plan, nil
	}
	if len(paths) == 0 || len(paths) > cleanupMaxEntries {
		return plan, fmt.Errorf("supply between 1 and %d explicit regular files", cleanupMaxEntries)
	}
	// Normalize only the macOS system aliases used by the storage inventory.
	root = storageSystemPath(root)
	cfg, dir, stat, err := cleanupRoot(opts, root)
	if err != nil {
		return plan, err
	}
	defer dir.Close()
	plan.Root, plan.Scope = root, cleanupID(stat)
	protection, err := cleanupProtection(ctx, opts, root)
	if err != nil {
		return plan, err
	}
	plan.WorkSource = protection.source
	seen := make(map[cleanupIdentity]bool)
	for _, path := range paths {
		path = storageSystemPath(path)
		parent, parentID, err := cleanupParent(dir, plan, cfg, path)
		if err != nil {
			return plan, err
		}
		entry, err := scanCleanupFile(ctx, parent, filepath.Base(path))
		parent.Close()
		if err != nil {
			return plan, fmt.Errorf("cannot verify cleanup file %q: %w", path, err)
		}
		entry.Path, entry.Parent = path, parentID
		if seen[entry.Identity] || protection.blocked(entry) {
			return plan, fmt.Errorf("duplicate, in use, or protected by a work item: %q", path)
		}
		seen[entry.Identity] = true
		plan.Entries = append(plan.Entries, entry)
	}
	return plan, nil
}

type cleanupGuard struct {
	source  string
	dirIDs  map[cleanupIdentity]bool
	process storageProcessSnapshot
	files   map[string]bool
	fileIDs map[cleanupIdentity]bool
	dirs    []string
}

func cleanupProtection(ctx context.Context, opts *options, root string) (cleanupGuard, error) {
	source, files, dirs, err := session.WorkCleanupProtection(ctx, workStateDir(opts))
	if err != nil {
		return cleanupGuard{}, errors.New("cannot verify protected work files and active managed sessions")
	}
	// Restrict process working directories to this cleanup root.
	process := storageOpenFiles(ctx, []string{root})
	if !process.checked {
		return cleanupGuard{}, errors.New("cannot verify open files and working directories")
	}
	guard := cleanupGuard{source: source, dirIDs: make(map[cleanupIdentity]bool), process: process, files: make(map[string]bool), fileIDs: make(map[cleanupIdentity]bool)}
	for _, path := range files {
		guard.files[storageSystemPath(path)] = true
		var stat unix.Stat_t
		if unix.Stat(path, &stat) == nil {
			guard.fileIDs[cleanupID(stat)] = true
		}
	}
	for _, path := range dirs {
		if !filepath.IsAbs(path) {
			return cleanupGuard{}, errors.New("cannot verify a protected work directory")
		}
		guard.dirs = append(guard.dirs, storageSystemPath(path))
		var stat unix.Stat_t
		if unix.Stat(path, &stat) == nil {
			guard.dirIDs[cleanupID(stat)] = true
		}
		if canonical, err := filepath.EvalSymlinks(path); err == nil {
			guard.dirs = append(guard.dirs, canonical)
		}
	}
	return guard, nil
}

func (guard cleanupGuard) blocked(entry cleanupFile) bool {
	if guard.files[entry.Path] || guard.fileIDs[entry.Identity] ||
		guard.process.paths[entry.Path] || guard.process.inodes[storageIdentity{entry.Identity[0], entry.Identity[1]}] {
		return true
	}
	for cwd := range guard.process.cwd {
		if storageWithin(cwd, entry.Path) {
			return true
		}
	}
	if slices.ContainsFunc(guard.dirs, func(dir string) bool { return storageWithin(dir, entry.Path) }) {
		return true
	}
	for dir := filepath.Dir(entry.Path); dir != "/"; dir = filepath.Dir(dir) {
		var stat unix.Stat_t
		if unix.Stat(dir, &stat) != nil || guard.dirIDs[cleanupID(stat)] {
			return true
		}
	}
	return false
}

func cleanupParent(root *os.File, plan cleanupPlan, cfg config.Config, path string) (*os.File, cleanupIdentity, error) {
	if !cleanupPathOK(path) || path == plan.Root || !storageWithin(plan.Root, path) || cfg.Excluded(path) {
		return nil, cleanupIdentity{}, fmt.Errorf("cleanup path is outside the approved scope: %q", path)
	}
	rel, err := filepath.Rel(plan.Root, path)
	if err != nil || slices.ContainsFunc(strings.Split(rel, string(filepath.Separator)), storagePrivateName) {
		return nil, cleanupIdentity{}, fmt.Errorf("protected cleanup path: %q", path)
	}
	parentPath := filepath.Dir(path)
	parent, stat, err := openStorageRoot(parentPath)
	if err != nil {
		return nil, cleanupIdentity{}, fmt.Errorf("cannot securely open cleanup parent for %q", path)
	}
	mount := storageMountID(root)
	if uint64(stat.Dev) != plan.Scope[0] || mount != 0 && storageMountID(parent) != mount {
		parent.Close()
		return nil, cleanupIdentity{}, fmt.Errorf("cleanup path crosses a filesystem boundary: %q", path)
	}
	// Confirm the approved root itself still names the directory we opened.
	current, statRoot, err := openStorageRoot(plan.Root)
	if err != nil {
		parent.Close()
		return nil, cleanupIdentity{}, errors.New("cleanup root is no longer accessible")
	}
	current.Close()
	if cleanupID(statRoot) != plan.Scope {
		parent.Close()
		return nil, cleanupIdentity{}, errors.New("cleanup root changed")
	}
	return parent, cleanupID(stat), nil
}

func cleanupFileStat(file *os.File) (cleanupFile, error) {
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		return cleanupFile{}, err
	}
	return cleanupStat(stat)
}

func cleanupStat(stat unix.Stat_t) (cleanupFile, error) {
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 1 || stat.Uid != uint32(os.Geteuid()) || storageUnavailable(stat) {
		return cleanupFile{}, errors.New("expected an owned regular file with one link")
	}
	return cleanupFile{
		Identity: cleanupID(stat), Size: stat.Size, Mode: uint32(stat.Mode),
		Modified: [2]int64{stat.Mtim.Sec, stat.Mtim.Nsec}, Changed: [2]int64{stat.Ctim.Sec, stat.Ctim.Nsec},
	}, nil
}

func scanCleanupFile(ctx context.Context, dir *os.File, name string) (cleanupFile, error) {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return cleanupFile{}, err
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	entry, err := cleanupFileStat(file)
	if err != nil {
		return entry, err
	}
	hash := sha256.New()
	buf := make([]byte, 128<<10)
	for {
		if err := ctx.Err(); err != nil {
			return entry, err
		}
		n, err := file.Read(buf)
		_, _ = hash.Write(buf[:n])
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return entry, err
		}
	}
	after, err := cleanupFileStat(file)
	if err != nil || after != entry {
		return entry, errors.New("file changed during verification")
	}
	entry.SHA256 = hex.EncodeToString(hash.Sum(nil))
	return entry, nil
}

func encodeCleanupPlan(plan cleanupPlan) ([]byte, error) {
	raw, err := json.MarshalIndent(plan, "", "  ")
	if err != nil || len(raw)+1 > cleanupMaxPlan {
		return nil, errors.New("cleanup manifest is too large")
	}
	return append(raw, '\n'), nil
}

func readCleanupPlan(path, approval string) (cleanupPlan, []byte, error) {
	var plan cleanupPlan
	if path == "" || len(approval) != 64 {
		return plan, nil, errors.New("cleanup requires --manifest and its SHA-256 via --approve")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > cleanupMaxPlan {
		return plan, nil, errors.New("expected a regular cleanup manifest")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return plan, nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return plan, nil, errors.New("manifest changed during opening")
	}
	raw, err := io.ReadAll(io.LimitReader(f, cleanupMaxPlan+1))
	if err != nil || len(raw) > cleanupMaxPlan || fmt.Sprintf("%x", sha256.Sum256(raw)) != approval {
		return plan, nil, errors.New("manifest does not match the approved SHA-256")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&plan) != nil || dec.Decode(new(any)) != io.EOF || plan.Version != 1 ||
		plan.WorkSource == "" || len(plan.Entries) == 0 || len(plan.Entries) > cleanupMaxEntries || !cleanupPathOK(plan.Root) {
		return plan, nil, errors.New("invalid cleanup manifest")
	}
	expected, err := encodeCleanupPlan(plan)
	if err != nil || !bytes.Equal(raw, expected) {
		return plan, nil, errors.New("use the manifest produced by cleanup --dry-run")
	}
	paths := make(map[string]bool)
	for _, entry := range plan.Entries {
		if !cleanupPathOK(entry.Path) || paths[entry.Path] {
			return plan, nil, errors.New("invalid or duplicate cleanup path")
		}
		paths[entry.Path] = true
	}
	return plan, raw, nil
}
