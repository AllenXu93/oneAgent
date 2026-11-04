package store

import (
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

func TestParseRef(t *testing.T) {
	ref, err := ParseRef("host:1:codex:abc")
	if err != nil || ref.Machine != "host:1" || ref.Engine != "codex" || ref.NativeID != "abc" {
		t.Fatalf("ref = %+v, %v", ref, err)
	}
	for _, bad := range []string{"", "a:b", ":b:c", "a::c", "a:b:"} {
		if _, err = ParseRef(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestCollectedStatus(t *testing.T) {
	now := time.Now()
	fresh, stale := now.Add(-time.Minute), now.Add(-time.Hour)
	for _, c := range []struct {
		state   string
		updated time.Time
		want    string
	}{
		{engine.StateOpen, fresh, StatusWorking},
		{engine.StateOpen, stale, StatusInterrupted},
		{engine.StateAsking, stale, StatusWaiting},
		{engine.StateDone, fresh, StatusDone},
		{engine.StateFailed, stale, StatusFailed},
		{"", stale, StatusDone},
	} {
		if got := CollectedStatus(c.state, c.updated, now); got != c.want {
			t.Errorf("%q updated %v ago: %s, want %s", c.state, now.Sub(c.updated), got, c.want)
		}
	}
}
