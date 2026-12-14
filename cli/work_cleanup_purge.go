//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/config"
	"golang.org/x/sys/unix"
)

const cleanupRetention = 30 * 24 * time.Hour

type cleanupPurgeEntry struct {
	cleanupMove
	saved cleanupFile
}

func purgeCleanupBatch(ctx context.Context, opts *options, root, journal *os.File, cfg config.Config, plan cleanupPlan, raw []byte, guard cleanupGuard, now time.Time) error {
	entries := make([]cleanupPurgeEntry, 0, len(plan.Entries))
	seen := make(map[cleanupIdentity]bool)
	trustedTime := cleanupRecoveryChangeTime(journal)
	for i, entry := range plan.Entries {
		if seen[entry.Identity] {
			return errors.New("cleanup manifest repeats a file identity")
		}
		seen[entry.Identity] = true
		backup := fmt.Sprintf("%04d", i+1)
		saved, err := cleanupPurgeStat(journal, backup)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		saved.SHA256 = entry.SHA256
		if err != nil || !sameCleanupFile(saved, entry, false) {
			return fmt.Errorf("recovery file changed or could not be verified: %q", entry.Path)
		}
		if err := verifyCleanupRetention(entry, saved, trustedTime, now); err != nil {
			return err
		}
		current, err := scanCleanupFile(ctx, journal, backup)
		if err != nil || current != saved {
			return fmt.Errorf("recovery file changed or could not be verified: %q", entry.Path)
		}
		candidate := cleanupPurgeEntry{cleanupMove{entry, backup}, saved}
		if err := verifyCleanupPurgeProtection(journal, cfg, plan, guard, candidate.cleanupMove); err != nil {
			return err
		}
		entries = append(entries, candidate)
	}
	for _, candidate := range entries {
		if err := purgeCleanupFile(ctx, opts, root, journal, cfg, plan, raw, candidate); err != nil {
			return err
		}
	}
	return nil
}

func verifyCleanupRetention(entry, saved cleanupFile, trustedTime bool, now time.Time) error {
	source, validSource := cleanupChangeTime(entry.Changed)
	changed, validSaved := cleanupChangeTime(saved.Changed)
	if !trustedTime || !validSource || !validSaved || !changed.After(source) || changed.After(now) {
		return fmt.Errorf("cannot verify recovery time for %q", entry.Path)
	}
	// Allow for timestamps rounded down to the filesystem's clock tick.
	if now.Before(changed.Add(cleanupRetention + time.Second)) {
		return fmt.Errorf("%q must stay in recovery for at least 30 days", entry.Path)
	}
	return nil
}

func cleanupChangeTime(ts [2]int64) (time.Time, bool) {
	return time.Unix(ts[0], ts[1]), ts[0] > 0 && ts[1] >= 0 && ts[1] < int64(time.Second)
}

func verifyCleanupPurgeProtection(journal *os.File, cfg config.Config, plan cleanupPlan, guard cleanupGuard, move cleanupMove) error {
	entry := move.entry
	if !cleanupPathOK(entry.Path) || entry.Path == plan.Root || !storageWithin(plan.Root, entry.Path) || cfg.Excluded(entry.Path) {
		return fmt.Errorf("cleanup path is outside the approved scope: %q", entry.Path)
	}
	rel, err := filepath.Rel(plan.Root, entry.Path)
	if err != nil || slices.ContainsFunc(strings.Split(rel, string(filepath.Separator)), storagePrivateName) {
		return fmt.Errorf("protected cleanup path: %q", entry.Path)
	}
	// Confirm the approved root itself still names the directory we opened.
	current, statRoot, err := openStorageRoot(plan.Root)
	if err != nil {
		return errors.New("cleanup root is no longer accessible")
	}
	current.Close()
	if cleanupID(statRoot) != plan.Scope {
		return errors.New("cleanup root changed")
	}
	recovery := entry
	recovery.Path = filepath.Join(plan.Root, recoveryDirectory, journal.Name(), move.backup)
	if guard.blocked(recovery) || guard.blockedPurgeOrigin(entry) {
		return fmt.Errorf("file is in use or protected by a work item: %q", entry.Path)
	}
	return nil
}

func (guard cleanupGuard) blockedPurgeOrigin(entry cleanupFile) bool {
	if guard.files[entry.Path] || guard.fileIDs[entry.Identity] || guard.dirIDs[entry.Parent] ||
		guard.process.inodes[storageIdentity{entry.Identity[0], entry.Identity[1]}] {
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
		err := unix.Stat(dir, &stat)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENOTDIR) {
			continue
		}
		if err != nil || guard.dirIDs[cleanupID(stat)] {
			return true
		}
	}
	return false
}

func purgeCleanupFile(ctx context.Context, opts *options, root, journal *os.File, cfg config.Config, plan cleanupPlan, raw []byte, candidate cleanupPurgeEntry) error {
	entry := candidate.entry
	current, err := scanCleanupFile(ctx, journal, candidate.backup)
	if err != nil || current != candidate.saved {
		return fmt.Errorf("recovery file changed before purging %q", entry.Path)
	}
	guard, err := cleanupProtection(ctx, opts, plan.Root)
	if err != nil {
		return err
	}
	if guard.source != plan.WorkSource {
		return errors.New("cleanup work database changed")
	}
	if err := verifyCleanupPurgeProtection(journal, cfg, plan, guard, candidate.cleanupMove); err != nil {
		return err
	}
	currentJournal, err := openCleanupRecovery(root, journal.Name(), false)
	if err != nil {
		return fmt.Errorf("cannot reopen cleanup recovery directory: %w", err)
	}
	defer currentJournal.Close()
	before, beforeErr := journal.Stat()
	after, afterErr := currentJournal.Stat()
	if beforeErr != nil || afterErr != nil || !os.SameFile(before, after) {
		return errors.New("cleanup recovery directory changed")
	}
	if err := ensureCleanupJournal(currentJournal, raw, false); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	latest, err := cleanupPurgeStat(journal, candidate.backup)
	latest.SHA256 = current.SHA256
	if err != nil || latest != current {
		return fmt.Errorf("recovery file changed before purging %q", entry.Path)
	}
	if err := unix.Unlinkat(int(journal.Fd()), candidate.backup, 0); err != nil {
		return fmt.Errorf("cannot purge %q: %w", entry.Path, err)
	}
	return journal.Sync()
}

func cleanupPurgeStat(journal *os.File, backup string) (cleanupFile, error) {
	var stat unix.Stat_t
	if err := unix.Fstatat(int(journal.Fd()), backup, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return cleanupFile{}, err
	}
	return cleanupStat(stat)
}
