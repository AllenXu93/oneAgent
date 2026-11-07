package engine

import (
	"bufio"
	"os"
	"path/filepath"
	"testing"
)

// Real files sanity check (manual, skipped in CI): parse the newest local Claude and
// Codex session files and eyeball the usage sums.
func TestRealFilesUsage(t *testing.T) {
	if os.Getenv("USAGE_REAL_FILES") == "" {
		t.Skip("set USAGE_REAL_FILES=1")
	}
	home, _ := os.UserHomeDir()
	for name, files := range map[string]SessionFiles{
		"claude": claudeSessions{},
		"codex":  codexSessions{},
	} {
		root := files.DefaultRoot()
		if root == "" {
			root = filepath.Join(home, "."+name)
		}
		discovered, err := files.Discover(root)
		if err != nil || len(discovered) == 0 {
			t.Logf("%s: no sessions: %v", name, err)
			continue
		}
		for _, f := range discovered[:min(3, len(discovered))] {
			rc, err := files.Open(f.Path)
			if err != nil {
				continue
			}
			var meta SessionMeta
			var total TokenUsage
			scanner := bufio.NewScanner(rc)
			scanner.Buffer(make([]byte, 1<<20), 1<<24)
			n := 0
			for scanner.Scan() {
				events, _ := files.ParseLine(scanner.Bytes(), &meta)
				for _, e := range events {
					if e.Usage != nil {
						total.Input += e.Usage.Input
						total.Output += e.Usage.Output
						total.CacheRead += e.Usage.CacheRead
						total.CacheWrite += e.Usage.CacheWrite
						n++
					}
				}
			}
			rc.Close()
			t.Logf("%s %s: model=%q usage-events=%d in=%d out=%d cache-read=%d cache-write=%d",
				name, filepath.Base(f.Path), meta.Model, n, total.Input, total.Output, total.CacheRead, total.CacheWrite)
		}
	}
}
