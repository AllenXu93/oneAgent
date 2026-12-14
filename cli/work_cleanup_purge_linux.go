package cli

import (
	"os"

	"golang.org/x/sys/unix"
)

func cleanupRecoveryChangeTime(dir *os.File) bool {
	var stat unix.Statfs_t
	return unix.Fstatfs(int(dir.Fd()), &stat) == nil && uint32(stat.Type) == unix.EXT4_SUPER_MAGIC
}
