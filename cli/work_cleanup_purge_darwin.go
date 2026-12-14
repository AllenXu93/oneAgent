package cli

import (
	"os"

	"golang.org/x/sys/unix"
)

func cleanupRecoveryChangeTime(dir *os.File) bool {
	var stat unix.Statfs_t
	return unix.Fstatfs(int(dir.Fd()), &stat) == nil && stat.Flags&unix.MNT_LOCAL != 0 && unix.ByteSliceToString(stat.Fstypename[:]) == "apfs"
}
