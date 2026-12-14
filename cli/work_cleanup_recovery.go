//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/AllenXu93/oneAgent/config"
	"golang.org/x/sys/unix"
)

type cleanupAction int

const (
	cleanupApply cleanupAction = iota
	cleanupRestore
	cleanupPurge
)

func executeCleanup(ctx context.Context, opts *options, plan cleanupPlan, raw []byte, approval string, action cleanupAction, now time.Time) (string, error) {
	cfg, root, stat, err := cleanupRoot(opts, plan.Root)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if cleanupID(stat) != plan.Scope {
		return "", errors.New("cleanup root identity changed")
	}
	guard, err := cleanupProtection(ctx, opts, plan.Root)
	if err != nil {
		return "", err
	}
	if guard.source != plan.WorkSource {
		return "", errors.New("cleanup manifest belongs to a different local work database")
	}
	journal, err := openCleanupRecovery(root, approval, false)
	if errors.Is(err, os.ErrNotExist) && action == cleanupApply {
		if _, err := verifyCleanupBatch(ctx, root, nil, cfg, plan, guard, false); err != nil {
			return "", err
		}
		journal, err = openCleanupRecovery(root, approval, true)
	}
	if err != nil {
		return "", fmt.Errorf("cannot open cleanup recovery directory: %w", err)
	}
	defer journal.Close()
	if err := unix.Flock(int(journal.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return "", errors.New("cleanup manifest is currently in use")
	}
	journalPath := filepath.Join(plan.Root, recoveryDirectory, approval, recoveryManifest)
	if err := ensureCleanupJournal(journal, raw, action == cleanupApply); err != nil {
		return "", err
	}
	if action == cleanupPurge {
		return journalPath, purgeCleanupBatch(ctx, opts, root, journal, cfg, plan, raw, guard, now)
	}
	restore := action == cleanupRestore
	moves, err := verifyCleanupBatch(ctx, root, journal, cfg, plan, guard, restore)
	if err != nil {
		return journalPath, err
	}
	for _, move := range moves {
		if err := moveCleanupFile(ctx, opts, root, journal, cfg, plan, move, restore); err != nil {
			return journalPath, err
		}
	}
	return journalPath, nil
}

func openCleanupRecovery(root *os.File, approval string, create bool) (*os.File, error) {
	var rootStat unix.Stat_t
	if err := unix.Fstat(int(root.Fd()), &rootStat); err != nil {
		return nil, err
	}
	parent, err := openCleanupPrivateDir(root, recoveryDirectory, rootStat, create)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	return openCleanupPrivateDir(parent, approval, rootStat, create)
}

func openCleanupPrivateDir(parent *os.File, name string, rootStat unix.Stat_t, create bool) (*os.File, error) {
	if create {
		if err := unix.Mkdirat(int(parent.Fd()), name, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		if err := parent.Sync(); err != nil {
			return nil, err
		}
	}
	var stat unix.Stat_t
	fd, err := openStorageDir(int(parent.Fd()), name, &stat)
	if err != nil {
		return nil, err
	}
	dir := os.NewFile(uintptr(fd), name)
	if stat.Uid != uint32(os.Geteuid()) || stat.Mode&0077 != 0 || stat.Dev != rootStat.Dev ||
		(storageMountID(parent) != 0 && storageMountID(parent) != storageMountID(dir)) {
		dir.Close()
		return nil, errors.New("unsafe recovery directory")
	}
	return dir, nil
}

func ensureCleanupJournal(dir *os.File, raw []byte, create bool) error {
	dirFD := int(dir.Fd())
	if create {
		var stat unix.Stat_t
		if err := unix.Fstatat(dirFD, recoveryManifest, &stat, unix.AT_SYMLINK_NOFOLLOW); errors.Is(err, os.ErrNotExist) {
			temp := ".manifest-" + rand.Text()
			fd, err := unix.Openat(dirFD, temp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0600)
			if err != nil {
				return err
			}
			defer unix.Unlinkat(dirFD, temp, 0)
			f := os.NewFile(uintptr(fd), temp)
			_, writeErr := f.Write(raw)
			if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
				return err
			}
			if err := renameCleanupFile(dirFD, temp, dirFD, recoveryManifest); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if err := dir.Sync(); err != nil {
			return err
		}
	}
	fd, err := unix.Openat(dirFD, recoveryManifest, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), recoveryManifest)
	defer f.Close()
	if _, err := cleanupFileStat(f); err != nil {
		return err
	}
	current, err := io.ReadAll(io.LimitReader(f, cleanupMaxPlan+1))
	if err != nil || !bytes.Equal(raw, current) {
		return errors.New("recovery record differs from the approved manifest")
	}
	return nil
}

type cleanupMove struct {
	entry  cleanupFile
	backup string
}

func verifyCleanupBatch(ctx context.Context, root, journal *os.File, cfg config.Config, plan cleanupPlan, guard cleanupGuard, restore bool) ([]cleanupMove, error) {
	moves := make([]cleanupMove, 0, len(plan.Entries))
	seen := make(map[cleanupIdentity]bool)
	for i, entry := range plan.Entries {
		backup := fmt.Sprintf("%04d", i+1)
		if seen[entry.Identity] {
			return nil, errors.New("cleanup manifest repeats a file identity")
		}
		seen[entry.Identity] = true
		saved, savedErr := cleanupFile{}, error(os.ErrNotExist)
		if journal != nil {
			saved, savedErr = scanCleanupFile(ctx, journal, backup)
		}
		if restore && errors.Is(savedErr, os.ErrNotExist) {
			continue
		}
		parent, parentID, err := cleanupParent(root, plan, cfg, entry.Path)
		if err != nil {
			return nil, err
		}
		if parentID != entry.Parent {
			parent.Close()
			return nil, fmt.Errorf("parent directory changed for %q", entry.Path)
		}
		source, sourceErr := scanCleanupFile(ctx, parent, filepath.Base(entry.Path))
		parent.Close()
		switch {
		case sourceErr == nil && errors.Is(savedErr, os.ErrNotExist) &&
			sameCleanupFile(source, entry, true):
			if guard.blocked(entry) {
				return nil, fmt.Errorf("file is in use or protected by a work item: %q", entry.Path)
			}
			moves = append(moves, cleanupMove{entry, backup})
		case errors.Is(sourceErr, os.ErrNotExist) && savedErr == nil && sameCleanupFile(saved, entry, false):
			if restore {
				path := filepath.Join(plan.Root, recoveryDirectory, journal.Name(), backup)
				if guard.process.paths[path] || guard.process.inodes[storageIdentity{entry.Identity[0], entry.Identity[1]}] {
					return nil, fmt.Errorf("recovery file is open: %q", entry.Path)
				}
				moves = append(moves, cleanupMove{entry, backup})
			}
		default:
			return nil, fmt.Errorf("file changed, is missing, or conflicts with an existing recovery copy: %q", entry.Path)
		}
	}
	return moves, nil
}

func sameCleanupFile(current, entry cleanupFile, checkChangeTime bool) bool {
	entry.Path, entry.Parent = current.Path, current.Parent
	if !checkChangeTime {
		entry.Changed = current.Changed
	}
	return current == entry
}

func moveCleanupFile(ctx context.Context, opts *options, root, journal *os.File, cfg config.Config, plan cleanupPlan, move cleanupMove, restore bool) error {
	entry := move.entry
	parent, parentID, err := cleanupParent(root, plan, cfg, entry.Path)
	if err != nil {
		return err
	}
	defer parent.Close()
	if parentID != entry.Parent {
		return fmt.Errorf("parent directory changed for %q", entry.Path)
	}
	from, fromName := parent, filepath.Base(entry.Path)
	to, toName := journal, move.backup
	if restore {
		from, fromName, to, toName = to, toName, from, fromName
	}
	current, err := scanCleanupFile(ctx, from, fromName)
	if err != nil || !sameCleanupFile(current, entry, !restore) {
		return fmt.Errorf("file changed immediately before moving %q", entry.Path)
	}
	guard, err := cleanupProtection(ctx, opts, plan.Root)
	if err != nil {
		return err
	}
	if guard.source != plan.WorkSource {
		return errors.New("cleanup work database changed")
	}
	identity := storageIdentity{entry.Identity[0], entry.Identity[1]}
	if (!restore && guard.blocked(entry)) || (restore && guard.process.inodes[identity]) {
		return fmt.Errorf("file is in use or protected by a work item: %q", entry.Path)
	}
	var stat unix.Stat_t
	if err := unix.Fstatat(int(from.Fd()), fromName, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return fmt.Errorf("file changed immediately before moving %q", entry.Path)
	}
	latest, err := cleanupStat(stat)
	latest.SHA256 = current.SHA256
	if err != nil || latest != current {
		return fmt.Errorf("file changed immediately before moving %q", entry.Path)
	}

	if err := renameCleanupFile(int(from.Fd()), fromName, int(to.Fd()), toName); err != nil {
		return fmt.Errorf("cannot move %q: %w", entry.Path, err)
	}
	moved, err := scanCleanupFile(ctx, to, toName)
	if err != nil || !sameCleanupFile(moved, entry, false) {
		rollbackErr := renameCleanupFile(int(to.Fd()), toName, int(from.Fd()), fromName)
		return errors.Join(fmt.Errorf("file changed while moving %q", entry.Path), rollbackErr, from.Sync(), to.Sync())
	}
	return errors.Join(from.Sync(), to.Sync())
}
