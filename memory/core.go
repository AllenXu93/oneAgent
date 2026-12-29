//go:build darwin || linux

package memory

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Core stores references, never generated prose. Resolve them against the live
// notes on every new session so a forgotten entry cannot survive in a snapshot.
func (b Book) CoreNotes() []Note {
	b = b.effective(time.Now())
	var notes []Note
	seen := map[string]bool{}
	used := 2 // JSON array delimiters
	add := func(n Note) {
		if n.Dormant || len(notes) >= maxRecall || seen[normalized(n.Text)] {
			return
		}
		n.SourceSession, n.SourceTurn = "", ""
		raw, err := json.Marshal(n)
		if err != nil {
			return
		}
		size := 1 + len(raw)
		if used+size > maxBytes {
			return
		}
		seen[normalized(n.Text)] = true
		used += size
		notes = append(notes, n)
	}
	for _, n := range b.Notes {
		if n.Pinned {
			add(n)
		}
	}
	for _, n := range b.Notes {
		if n.SourceTurn == "" || n.Temporary() {
			add(n)
		}
	}
	for _, key := range b.Core {
		i := slices.IndexFunc(b.Notes, func(n Note) bool { return n.Key == key })
		if i >= 0 && !b.Notes[i].Updated.After(b.LastTidy) {
			add(b.Notes[i])
		}
	}
	return notes
}

func noteLine(n Note) string {
	label := n.Type()
	if n.Temporary() {
		label += " until " + n.ExpiresAt.Format(time.RFC3339)
	}
	return "- " + n.Key + " · " + n.Text + " (" + label + ")\n"
}

func coreText(notes []Note) string {
	var text strings.Builder
	for _, n := range notes {
		text.WriteString(noteLine(n))
	}
	return text.String()
}

// The file is a derived, inspectable copy. The book is authoritative.
func (s Store) IndexPath() string {
	return filepath.Join(filepath.Dir(s.path), "core", fmt.Sprintf("%x", sha256.Sum256([]byte(s.project))), "MEMORY.md")
}
func (s Store) writeIndex(b Book) error {
	path := s.IndexPath()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".index-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString("# Core memory\n\n" + coreText(b.CoreNotes()))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
