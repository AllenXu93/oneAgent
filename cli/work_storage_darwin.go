package cli

import (
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

func storageSystemPath(path string) string {
	for _, alias := range []string{"/tmp", "/var"} {
		if storageWithin(alias, path) {
			if target, err := os.Readlink(alias); err == nil && strings.TrimPrefix(target, "/") == "private"+alias {
				return "/private" + path
			}
		}
	}
	return path
}

func storageLocalFS(fd int) bool {
	var stat unix.Statfs_t
	return unix.Fstatfs(fd, &stat) == nil && stat.Flags&unix.MNT_LOCAL != 0
}

func storageUnavailable(stat unix.Stat_t) bool { return stat.Flags&unix.SF_DATALESS != 0 }
func storageMountID(_ *os.File) uint64         { return 0 }

func renameCleanupFile(from int, name string, to int, destination string) error {
	return unix.RenameatxNp(from, name, to, destination, unix.RENAME_EXCL)
}
