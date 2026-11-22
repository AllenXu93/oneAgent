package daemon

import (
	"os"
	"syscall"
)

func nativeFileIdentity(info os.FileInfo) nativeIdentity {
	st := info.Sys().(*syscall.Stat_t)
	return nativeIdentity{Device: uint64(st.Dev), Inode: st.Ino, Change: st.Ctimespec.Nano()}
}
