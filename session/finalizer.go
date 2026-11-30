//go:build darwin || linux

package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

// finalizerTTL applies the default TTL to a named finalizer. A zero TTL is the common
// case and means the default, not an immediate expiry.
func finalizerTTL(finalizer string, ttl time.Duration) time.Duration {
	if finalizer != "" && ttl == 0 {
		return DefaultFinalizerTTL
	}
	return ttl
}

// checkFinalizerName validates a finalizer and its TTL without looking at an engine.
func checkFinalizerName(finalizer string, ttl time.Duration) error {
	if ttl < 0 {
		return fail(ErrInvalid, "the finalizer TTL cannot be negative")
	}
	if finalizer == "" && ttl > 0 {
		return fail(ErrInvalid, "a finalizer TTL needs a finalizer name")
	}
	if strings.ContainsRune(finalizer, 0) {
		return fail(ErrInvalid, "a finalizer name cannot contain NUL")
	}
	return nil
}

// hasLabels reports whether every wanted label is on the session with that value.
func hasLabels(labels, wanted map[string]string) bool {
	for key, value := range wanted {
		if labels[key] != value {
			return false
		}
	}
	return true
}

// appendNotice adds a transcript entry when no worker is running to write it.
func appendNotice(root, id, text string) {
	dir, err := sessionDir(root, id)
	if err != nil {
		return
	}
	lock, err := lockLogAppend(dir)
	if err != nil {
		return
	}
	defer lock.Close()
	f, err := os.OpenFile(filepath.Join(dir, "events.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return
	}
	defer f.Close()
	data, err := json.Marshal(engine.Event{Time: time.Now().UTC(), Type: engine.TypeNotice, Text: text})
	if err != nil {
		return
	}
	_, _ = f.Write(append(data, '\n'))
}
