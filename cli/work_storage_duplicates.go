//go:build darwin || linux

package cli

import (
	"context"
	"crypto/sha256"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"golang.org/x/sys/unix"
)

const (
	storageMinDuplicateBytes = 1 << 20
	storageHashBudget        = 512 << 20
	storageMaxHashFile       = 128 << 20
	storageDuplicateSamples  = 20000
	storageDuplicatePerSize  = 96
)

type storageDuplicates struct {
	VerificationRequested bool                    `json:"verification_requested"`
	MinBytes              int64                   `json:"minimum_logical_bytes"`
	SizeGroups            int                     `json:"same_size_groups"`
	VerifiedGroups        int                     `json:"verified_groups"`
	Groups                []storageDuplicateGroup `json:"groups"`
	OmittedGroups         int                     `json:"omitted_groups"`
	OmittedFiles          int                     `json:"omitted_samples"`
	ProtectedFiles        int                     `json:"verification_protected_files"`
	BudgetSkipped         int                     `json:"verification_budget_skipped_files"`
	FailedFiles           int                     `json:"verification_failed_files"`
}

type storageDuplicateGroup struct {
	Status string   `json:"status"`
	Size   int64    `json:"logical_bytes_per_file"`
	Paths  []string `json:"paths"`
}

type storageDuplicateFile struct {
	path      string
	stat      unix.Stat_t
	protected bool
}

type storageDuplicateScan struct {
	report storageDuplicates
	bySize map[int64][]storageDuplicateFile
	count  int
}

func newStorageDuplicateScan(verify bool) storageDuplicateScan {
	return storageDuplicateScan{
		report: storageDuplicates{
			VerificationRequested: verify, MinBytes: storageMinDuplicateBytes, Groups: []storageDuplicateGroup{},
		},
		bySize: map[int64][]storageDuplicateFile{},
	}
}

func (s *storageDuplicateScan) add(dir, name string, stat unix.Stat_t, category string, open bool, now time.Time) {
	group := s.bySize[stat.Size]
	if s.count >= storageDuplicateSamples || len(group) >= storageDuplicatePerSize {
		s.report.OmittedFiles++
		return
	}
	recent := time.Unix(int64(stat.Mtim.Sec), int64(stat.Mtim.Nsec)).After(now.Add(-2 * time.Minute))
	protected := open || category == storageActive || stat.Nlink > 1 || recent
	s.bySize[stat.Size] = append(group, storageDuplicateFile{filepath.Join(dir, name), stat, protected})
	s.count++
}

func (s *storageDuplicateScan) finish(ctx context.Context) storageDuplicates {
	sizes := make([]int64, 0, len(s.bySize))
	for size, files := range s.bySize {
		if len(files) >= 2 {
			sizes = append(sizes, size)
		}
	}
	slices.Sort(sizes)
	slices.Reverse(sizes)
	s.report.SizeGroups = len(sizes)
	budget := int64(storageHashBudget)
	for _, size := range sizes {
		if ctx.Err() != nil {
			break
		}
		files := s.bySize[size]
		slices.SortFunc(files, func(a, b storageDuplicateFile) int {
			if a.path < b.path {
				return -1
			}
			if a.path > b.path {
				return 1
			}
			return 0
		})
		byHash := map[[sha256.Size]byte][]string{}
		unverified := make([]string, 0, len(files))
		for _, file := range files {
			if !s.report.VerificationRequested {
				unverified = append(unverified, file.path)
				continue
			}
			if file.protected {
				s.report.ProtectedFiles++
				unverified = append(unverified, file.path)
				continue
			}
			if size > storageMaxHashFile || size > budget {
				s.report.BudgetSkipped++
				unverified = append(unverified, file.path)
				continue
			}
			budget -= size
			hash, ok := file.hash(ctx)
			if !ok {
				s.report.FailedFiles++
				unverified = append(unverified, file.path)
				continue
			}
			byHash[hash] = append(byHash[hash], file.path)
		}
		for _, paths := range byHash {
			if len(paths) > 1 {
				s.report.VerifiedGroups++
				s.appendGroup("sha256_verified", size, paths)
			}
		}
		// If any member is unknown, all original members remain potential matches.
		if len(unverified) > 0 {
			paths := make([]string, 0, len(files))
			for _, file := range files {
				paths = append(paths, file.path)
			}
			s.appendGroup("same_size_only", size, paths)
		}
	}
	slices.SortFunc(s.report.Groups, func(a, b storageDuplicateGroup) int {
		if a.Size != b.Size {
			if a.Size > b.Size {
				return -1
			}
			return 1
		}
		if a.Status != b.Status {
			if a.Status == "sha256_verified" {
				return -1
			}
			return 1
		}
		if a.Paths[0] < b.Paths[0] {
			return -1
		}
		if a.Paths[0] > b.Paths[0] {
			return 1
		}
		return 0
	})
	return s.report
}

func (s *storageDuplicateScan) appendGroup(status string, size int64, paths []string) {
	if len(s.report.Groups) >= storageTop {
		s.report.OmittedGroups++
		return
	}
	s.report.Groups = append(s.report.Groups, storageDuplicateGroup{status, size, paths})
}

func (sample storageDuplicateFile) hash(ctx context.Context) ([sha256.Size]byte, bool) {
	var sum [sha256.Size]byte
	if ctx.Err() != nil {
		return sum, false
	}
	dir, _, err := openStorageRoot(filepath.Dir(sample.path))
	if err != nil {
		return sum, false
	}
	defer dir.Close()
	dirFD := int(dir.Fd())
	name := filepath.Base(sample.path)
	var stat unix.Stat_t
	if unix.Fstatat(dirFD, name, &stat, unix.AT_SYMLINK_NOFOLLOW) != nil || !sample.valid(stat) {
		return sum, false
	}
	fd, err := unix.Openat(dirFD, name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return sum, false
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	if unix.Fstat(fd, &stat) != nil || !sample.valid(stat) || storageMountID(file) != storageMountID(dir) {
		return sum, false
	}
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(file, stat.Size+1))
	if err != nil || n != stat.Size || unix.Fstat(fd, &stat) != nil || !sample.valid(stat) {
		return sum, false
	}
	copy(sum[:], hash.Sum(sum[:0]))
	return sum, true
}

func (sample storageDuplicateFile) valid(stat unix.Stat_t) bool {
	return stat.Mode&unix.S_IFMT == unix.S_IFREG && !storageUnavailable(stat) && stat.Nlink == 1 &&
		storageID(stat) == storageID(sample.stat) && stat.Size == sample.stat.Size &&
		stat.Mtim == sample.stat.Mtim && stat.Ctim == sample.stat.Ctim
}
