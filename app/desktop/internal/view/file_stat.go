package view

import (
	"os"
	"time"
)

const maxFileStats = 4096

type localFileStatEntry struct {
	exists, isDir bool
	checkedAt     time.Time
}

type localFileStatCache struct {
	entries                            map[string]localFileStatEntry
	pending                            map[string]bool
	busy                               bool
	staleBefore, missingBefore, pruned time.Time
}

func statLocalFile(path string) (exists, isDir bool) {
	info, err := os.Stat(path)
	if err != nil {
		return false, false
	}
	return info.IsDir() || info.Mode().IsRegular(), info.IsDir()
}

func (a *App) invalidateLocalFileStatCache() {
	if c := a.fileStatCache; c != nil {
		c.staleBefore = time.Now()
	}
}

// Rendering consumes cached answers. Batch new probes after building the
// frame so a paragraph with many paths doesn't start a goroutine per path.
func (a *App) localFileStat(path string) (bool, bool) {
	if a.win == nil && a.fileStatCache == nil {
		return statLocalFile(path)
	}
	if a.fileStatCache == nil {
		a.fileStatCache = &localFileStatCache{}
	}
	c := a.fileStatCache
	e, known := c.entries[path]
	if !known && len(c.entries) >= maxFileStats {
		if time.Since(c.pruned) >= 2*time.Second {
			c.pruned = time.Now()
			for key, old := range c.entries {
				if !c.pending[key] && time.Since(old.checkedAt) > 2*time.Second {
					delete(c.entries, key)
				}
			}
		}
		if len(c.entries) >= maxFileStats {
			return false, false
		}
	}
	if time.Since(e.checkedAt) >= 2*time.Second || e.checkedAt.Before(c.staleBefore) || (!e.exists && e.checkedAt.Before(c.missingBefore)) {
		if c.pending == nil {
			c.pending = make(map[string]bool)
		}
		c.pending[path] = true
	}
	return e.exists, e.isDir
}

func (a *App) flushFileStats() {
	c := a.fileStatCache
	if c == nil || c.busy || len(c.pending) == 0 {
		return
	}
	batch := c.pending
	started := time.Now()
	c.pending = nil
	c.busy = true
	a.background(func() {
		results := make(map[string]localFileStatEntry, len(batch))
		for path := range batch {
			exists, dir := statLocalFile(path)
			results[path] = localFileStatEntry{exists, dir, started}
		}
		a.onMain(func() {
			if a.fileStatCache != c {
				return
			}
			c.busy = false
			if c.entries == nil {
				c.entries = make(map[string]localFileStatEntry)
			}
			for path, next := range results {
				delete(c.pending, path)
				if _, ok := c.entries[path]; ok || len(c.entries) < maxFileStats {
					c.entries[path] = next
				}
			}
			a.flushFileStats()
		})
	})
}
