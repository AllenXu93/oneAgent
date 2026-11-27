//go:build darwin || linux

package daemon

import (
	"fmt"
	"io"
	"syscall"
)

// openFileLimit is enough descriptors for both fsnotify watchers and their
// readers, while staying below the kernel's per-process cap.
const openFileLimit = 65536

// raiseOpenFileLimit gives the fsnotify watchers room for one descriptor per
// watched directory. A soft limit below the hard limit is the usual reason a
// large session tree silently loses watches on macOS. A host that embeds the
// daemon gets the same raise; it is logged so the change is visible.
func raiseOpenFileLimit(log io.Writer) {
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		return
	}
	target := min(limit.Max, uint64(openFileLimit))
	if target <= limit.Cur {
		return
	}
	before := limit.Cur
	limit.Cur = target
	// Say so when the raise fails: a watcher that loses descriptors later is
	// easier to explain from this line than from a silent fallback.
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		fmt.Fprintf(log, "open file limit stays at %d: %v\n", before, err)
		return
	}
	fmt.Fprintf(log, "open file limit raised: %d -> %d\n", before, limit.Cur)
}
