//go:build darwin || linux

package session

import (
	"errors"
	"fmt"

	"github.com/AllenXu93/oneAgent/engine"
)

// The kinds of failure a caller can tell apart with errors.Is. The text of each error
// is the message for the user; the kind is for code, such as an API choosing a status.
var (
	ErrNotFound = errors.New("session: not found")
	ErrStopped  = errors.New("session: stopped")
	// ErrBusy means the native session is already running somewhere. It is the
	// same condition as engine.ErrSessionBusy, found before a turn starts; a host
	// checking either sentinel handles both a refused start and a refused resume.
	ErrBusy    = busyError{}
	ErrInvalid = errors.New("session: invalid request")
)

type busyError struct{}

func (busyError) Error() string { return "session: native session in use" }

func (busyError) Is(target error) bool { return target == engine.ErrSessionBusy }

// kindError gives an error a kind without changing its message.
type kindError struct {
	error
	kind error
}

func (e kindError) Unwrap() error { return e.error }

// Is matches the kind itself and anything the kind stands for, so errors.Is on a
// fail(ErrBusy, ...) also finds engine.ErrSessionBusy.
func (e kindError) Is(target error) bool {
	return target == e.kind || errors.Is(e.kind, target)
}

func fail(kind error, format string, args ...any) error {
	return kindError{fmt.Errorf(format, args...), kind}
}
