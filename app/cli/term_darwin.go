//go:build darwin

package cli

import (
	"os"

	"golang.org/x/sys/unix"
)

// isTTY reports whether f is a terminal rather than a file or a pipe. A character
// device is not enough: /dev/null is one too, and a full-screen CLI would run into it.
func isTTY(f *os.File) bool {
	_, err := unix.IoctlGetTermios(int(f.Fd()), unix.TIOCGETA)
	return err == nil
}
