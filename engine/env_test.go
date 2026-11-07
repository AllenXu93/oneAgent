package engine

import (
	"slices"
	"strings"
	"testing"
)

func TestMergeEnv(t *testing.T) {
	base := []string{"A=1", "B=2"}
	if got := MergeEnv(base); !slices.Equal(got, base) {
		t.Fatalf("no overrides = %v", got)
	}
	if got := MergeEnv(base, nil, map[string]string{}); !slices.Equal(got, base) {
		t.Fatalf("empty overrides = %v", got)
	}
	// Later maps win, a base entry is replaced rather than repeated, and the new keys
	// come after the inherited ones in a stable order.
	got := MergeEnv(base, map[string]string{"B": "3"}, map[string]string{"C": "5", "B": "4"})
	want := []string{"A=1", "B=4", "C=5"}
	if !slices.Equal(got, want) {
		t.Fatalf("merged = %v, want %v", got, want)
	}
	// An entry without = is not a variable and passes through untouched.
	if got = MergeEnv([]string{"bare"}, map[string]string{"X": "1"}); !slices.Equal(got, []string{"bare", "X=1"}) {
		t.Fatalf("bare entry = %v", got)
	}
}

func TestCheckEnv(t *testing.T) {
	for _, env := range []map[string]string{nil, {"A": "1"}, {"A": ""}} {
		if err := CheckEnv(env); err != nil {
			t.Fatalf("%v: %v", env, err)
		}
	}
	bad := []map[string]string{{"": "1"}, {"A=B": "1"}, {"A": "x\x00y"}}
	for _, env := range bad {
		if err := CheckEnv(env); err == nil {
			t.Fatalf("%v accepted", env)
		}
	}
	if err := CheckEnv(map[string]string{"": "1"}); !strings.Contains(err.Error(), "needs a name") {
		t.Fatalf("error = %v", err)
	}
}
