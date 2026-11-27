package local

import (
	"context"
	"testing"
)

func TestWorkspaceOverridesTriState(t *testing.T) {
	st, err := Open(t.TempDir(), "mac")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()

	if err := st.SetWorkspaceOverride(ctx, "codex:s1", "git:example.com/app"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetWorkspaceOverride(ctx, "codex:s2", WorkspaceOverrideNone); err != nil {
		t.Fatal(err)
	}
	got, err := st.WorkspaceOverrides(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got["codex:s1"] != "git:example.com/app" || got["codex:s2"] != WorkspaceOverrideNone {
		t.Fatalf("overrides = %+v", got)
	}
	// Clearing removes the row.
	if err := st.SetWorkspaceOverride(ctx, "codex:s1", ""); err != nil {
		t.Fatal(err)
	}
	got, err = st.WorkspaceOverrides(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got["codex:s1"]; ok {
		t.Fatalf("expected codex:s1 override to be cleared: %+v", got)
	}
}
