//go:build windows

package engine

import "errors"

// OpenInTerminal is not available on Windows: there is no portable "open a new
// terminal window" the way macOS and Linux have, and attach mode on Windows is
// a plain pipe with no terminal to hand over.
func OpenInTerminal(cwd, bin string, args []string) error {
	return errors.New("opening a terminal window is not supported on Windows")
}
