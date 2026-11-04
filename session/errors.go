//go:build darwin || linux

package session

import (
	"errors"
	"fmt"
)

// The kinds of failure a caller can tell apart with errors.Is. The text of each error
// is the message for the user; the kind is for code, such as an API choosing a status.
var (
	ErrNotFound = errors.New("session: not found")
	ErrStopped  = errors.New("session: stopped")
	// ErrBusy means the native session is already running somewhere.
	ErrBusy    = errors.New("session: native session in use")
	ErrInvalid = errors.New("session: invalid request")
)

// kindError gives an error a kind without changing its message.
type kindError struct {
	error
	kind error
}

func (e kindError) Unwrap() error { return e.error }

func (e kindError) Is(target error) bool { return target == e.kind }

func fail(kind error, format string, args ...any) error {
	return kindError{fmt.Errorf(format, args...), kind}
}
