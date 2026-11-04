package clis

import (
	"context"
	"testing"
)

func TestModels(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	list, err := Models(context.Background(), ModelsParams{Name: "claude"})
	if err != nil || list.CLI != "claude" || list.Source != "builtin" || len(list.Models) == 0 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if _, err = Models(context.Background(), ModelsParams{Name: "nope"}); err == nil {
		t.Fatal("unknown CLI accepted")
	}
	// A CLI that is not installed still answers, with nothing to list.
	t.Setenv("PATH", t.TempDir())
	pi, err := Models(context.Background(), ModelsParams{Name: "pi"})
	if err != nil || pi.Source != "unavailable" || pi.Models == nil || len(pi.Models) != 0 {
		t.Fatalf("pi = %+v, %v", pi, err)
	}
}
