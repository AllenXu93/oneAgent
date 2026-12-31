package cli

import (
	"os"

	"golang.org/x/sys/unix"
)

func storageLocalFS(fd int) bool {
	var stat unix.Statfs_t
	if unix.Fstatfs(fd, &stat) != nil {
		return false
	}
	switch uint32(stat.Type) {
	case unix.EXT4_SUPER_MAGIC, unix.BTRFS_SUPER_MAGIC, unix.XFS_SUPER_MAGIC, unix.OVERLAYFS_SUPER_MAGIC,
		unix.TMPFS_MAGIC, unix.RAMFS_MAGIC, unix.F2FS_SUPER_MAGIC, unix.MSDOS_SUPER_MAGIC, unix.EXFAT_SUPER_MAGIC,
		0x2fc12fc1: // ZFS
		return true
	}
	return false
}

func storageSystemPath(path string) string  { return path }
func storageUnavailable(_ unix.Stat_t) bool { return false }

func storageMountID(dir *os.File) uint64 {
	var stat unix.Statx_t
	if unix.Statx(int(dir.Fd()), "", unix.AT_EMPTY_PATH, unix.STATX_MNT_ID, &stat) == nil &&
		stat.Mask&unix.STATX_MNT_ID != 0 {
		return stat.Mnt_id
	}
	return 0
}

func renameCleanupFile(from int, name string, to int, destination string) error {
	return unix.Renameat2(from, name, to, destination, unix.RENAME_NOREPLACE)
}
