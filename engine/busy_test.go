package engine

import (
	"errors"
	"testing"
)

func TestBusyErrorClassifiesCLIPhrases(t *testing.T) {
	cases := []struct {
		text string
		busy bool
	}{
		{"thread/resume failed: thread abc already has an active writer", true},
		{"Session is already in use", true},
		{"session is currently in use by another process", true},
		{"conversation already in use", true},
		{"the session is busy", true},
		{"locked by another process", true},
		{"rate limit exceeded", false},
		{"no active writer found", false},
	}
	for _, c := range cases {
		err := BusyError(errors.New(c.text))
		if got := errors.Is(err, ErrSessionBusy); got != c.busy {
			t.Errorf("BusyError(%q) busy = %v, want %v", c.text, got, c.busy)
		}
		if err.Error() != c.text {
			t.Errorf("BusyError(%q) changed the message to %q", c.text, err.Error())
		}
		wantKind := ""
		if c.busy {
			wantKind = ErrorKindBusy
		}
		if got := ErrorKindOf(err); got != wantKind {
			t.Errorf("ErrorKindOf(BusyError(%q)) = %q, want %q", c.text, got, wantKind)
		}
		if got := ErrorKindOfText(c.text); got != wantKind {
			t.Errorf("ErrorKindOfText(%q) = %q, want %q", c.text, got, wantKind)
		}
	}
}

func TestBusyErrorKeepsExistingSentinels(t *testing.T) {
	invalid := sessionInvalid{errors.New("no conversation found")}
	if got := BusyError(invalid); !errors.Is(got, ErrSessionInvalid) {
		t.Fatalf("BusyError changed a session-invalid error: %v", got)
	}
	if got := BusyError(nil); got != nil {
		t.Fatalf("BusyError(nil) = %v", got)
	}
}

func TestErrorKindOf(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{nil, ""},
		{errors.New("plain failure"), ""},
		{sessionBusy{errors.New("busy")}, ErrorKindBusy},
		{sessionInvalid{errors.New("gone")}, ErrorKindSessionInvalid},
		{interrupted("stopped"), ErrorKindInterrupted},
	}
	for _, c := range cases {
		if got := ErrorKindOf(c.err); got != c.want {
			t.Errorf("ErrorKindOf(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}
