//go:build darwin || linux

package engine

import (
	"os"
	"path/filepath"
	"testing"
)

func TestArchiveLocalTranscripts(t *testing.T) {
	for _, tt := range []struct{ engine, path string }{{"claude", "projects/a/abc.jsonl"}, {"pi", "--a--/time_abc.jsonl"}, {"grok", "sessions/a/abc/chat_history.jsonl"}} {
		t.Run(tt.engine, func(t *testing.T) {
			root := t.TempDir()
			target := ArchiveTarget{Root: root, NativeID: "abc"}
			path := filepath.Join(root, tt.path)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			d, _ := Lookup(tt.engine)
			archive := d.(SessionArchiver)
			for _, want := range []bool{true, true, false, false, true} {
				if err := archive.SetArchived(t.Context(), target, want); err != nil {
					t.Fatal(err)
				}
				files, err := d.Sessions().Discover(root)
				if err != nil || (len(files) == 0) != want {
					t.Fatalf("archive=%v: %v %v", want, files, err)
				}
				location := path
				if want {
					location += archivedSuffix
				}
				if b, err := os.ReadFile(location); err != nil || string(b) != "original" {
					t.Fatal(err, string(b))
				}
			}
			if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := archive.SetArchived(t.Context(), target, false); err == nil {
				t.Fatal("accepted conflict")
			}
			if b, _ := os.ReadFile(path); string(b) != "replacement" {
				t.Fatal("replacement overwritten")
			}
			target.NativeID = "../abc"
			if err := archive.SetArchived(t.Context(), target, true); err == nil {
				t.Fatal("accepted traversal")
			}
		})
	}
}
