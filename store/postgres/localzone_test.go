package postgres

import (
	"strings"
	"testing"
)

// The session time zone must be a name Postgres knows: a POSIX TZ string such as
// "CST-8" would make every connection fail, so it falls back to a zone name or UTC.
func TestLocalZone(t *testing.T) {
	t.Setenv("TZ", "Asia/Shanghai")
	if got := localZone(); got != "Asia/Shanghai" {
		t.Fatalf("zone = %q, want Asia/Shanghai", got)
	}
	t.Setenv("TZ", "CST-8")
	got := localZone()
	if strings.HasPrefix(got, "CST") || got == "" || strings.Contains(got, " ") {
		t.Fatalf("POSIX TZ string used as a zone name: %q", got)
	}
}
