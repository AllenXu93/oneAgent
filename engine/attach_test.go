//go:build darwin || linux

package engine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// script writes an executable shell script that stands in for a CLI.
func script(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bin")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAttachArgs(t *testing.T) {
	ctx := context.Background()
	noJobs := script(t, `echo '[]'`)
	background := script(t, `echo '[{"id":"job1","sessionId":"s1","kind":"background"}]'`)
	backgroundNoName := script(t, `echo '[{"sessionId":"s1","kind":"background"}]'`)
	interactive := script(t, `echo '[{"id":"job1","sessionId":"s1","kind":"interactive"}]'`)
	failing := script(t, `exit 1`)

	cases := []struct {
		engine string
		bin    string
		want   []string
	}{
		// A session this tool ran with -p is not a Claude Code background job.
		{"claude", noJobs, []string{"--resume", "s1"}},
		{"claude", background, []string{"attach", "job1"}},
		{"claude", backgroundNoName, []string{"attach", "s1"}},
		{"claude", interactive, []string{"--resume", "s1"}},
		{"claude", failing, []string{"--resume", "s1"}},
		{"codex", "", []string{"resume", "s1"}},
		{"pi", "", []string{"--session", "s1"}},
		{"agy", "", []string{"--conversation", "s1"}},
		{"grok", "", []string{"--resume", "s1"}},
	}
	for _, c := range cases {
		t.Run(c.engine+"/"+filepath.Base(c.bin), func(t *testing.T) {
			d, err := Lookup(c.engine)
			if err != nil {
				t.Fatal(err)
			}
			attacher, ok := d.(Attacher)
			if !ok {
				t.Fatalf("%s cannot attach", c.engine)
			}
			got, err := attacher.AttachArgs(ctx, c.bin, "s1")
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, c.want) {
				t.Fatalf("args = %q, want %q", got, c.want)
			}
		})
	}
}

// Every built-in CLI can attach; a host's driver may opt out.
func TestEveryBuiltinCanAttach(t *testing.T) {
	for _, d := range All() {
		if _, ok := d.(Attacher); !ok {
			t.Errorf("%s does not implement Attacher", d.ID())
		}
	}
}
