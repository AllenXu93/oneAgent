//go:build darwin || linux

package session

import (
	"path/filepath"

	"github.com/AllenXu93/oneAgent/pkg/journalwatch"
)

// watchSessionDir wakes a follower when the session's journal may have grown.
// The directory is watched, not the file: a worker may recreate or atomically
// replace events.jsonl, and a watch on the old inode would stop reporting.
// A wake says only "read again"; the caller compares its byte offset and skips
// when nothing new was written. The fallback ticker covers a lost watch.
//
// The watch is shared with the daemon's own journal watcher, so a followed
// session costs one descriptor for the process, not one per reader.
func watchSessionDir(dir string) (<-chan journalwatch.Event, func()) {
	return journalwatch.Shared().Subscribe(dir, func(event journalwatch.Event) bool {
		return filepath.Base(event.Name) == "events.jsonl"
	})
}
