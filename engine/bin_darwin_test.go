package engine

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBundledCodex(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	t.Setenv("ONEAGENT_BIN_CODEX", "")
	t.Cleanup(func() { SetBinOverrides(nil) })
	SetBinOverrides(map[string]string{"codex": filepath.Join(t.TempDir(), "codex")})
	candidate := filepath.Join(os.Getenv("HOME"), "Applications", "ChatGPT.app", "Contents", "Resources", "codex-cli", "CodexCLI.app", "Contents", "MacOS", "codex")
	if err := os.MkdirAll(filepath.Dir(candidate), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(candidate, []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	got, err := Binary(codexDriver{}, "")
	if err != nil || got == "" {
		t.Fatalf("bundle = %q, %v", got, err)
	}
	if got != candidate {
		t.Fatal(got)
	}
}
