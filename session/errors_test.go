//go:build darwin || linux

package session

import (
	"errors"
	"testing"

	"github.com/AllenXu93/oneAgent/engine"
)

func TestBusyMatchesEngineSentinel(t *testing.T) {
	err := fail(ErrBusy, "native session %s is already running", "abc")
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("%v is not ErrBusy", err)
	}
	if !errors.Is(err, engine.ErrSessionBusy) {
		t.Fatalf("%v is not engine.ErrSessionBusy; a host checking one sentinel must see both", err)
	}
	if got := err.Error(); got != "native session abc is already running" {
		t.Fatalf("message = %q, want the caller's wording", got)
	}
}

func TestOtherKindsDoNotMatchBusy(t *testing.T) {
	for _, kind := range []error{ErrInvalid, ErrNotFound, ErrStopped} {
		if errors.Is(fail(kind, "x"), engine.ErrSessionBusy) {
			t.Fatalf("%v matched ErrSessionBusy", kind)
		}
	}
}
