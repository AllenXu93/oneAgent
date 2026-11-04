package store

import "testing"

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
