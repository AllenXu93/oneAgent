//go:build darwin || linux

// Package memory maintains bounded project notes on one machine.
package memory

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxNotes  = 128
	maxPinned = 3
	maxFile   = 1 << 20
)

type Note struct {
	Kind          string    `json:"kind,omitempty"`
	ExpiresAt     time.Time `json:"expires_at,omitzero"`
	SourceSession string    `json:"source_session,omitempty"`
	SourceTurn    string    `json:"source_turn,omitempty"`
	Dormant       bool      `json:"dormant,omitempty"`
	Key           string    `json:"key"`
	Text          string    `json:"text"`
	Pinned        bool      `json:"pinned,omitempty"`
	Updated       time.Time `json:"updated"`
}

type Book struct {
	Temporary     []Note                `json:"temporary,omitempty"`
	ForkAcks      []string              `json:"fork_acks,omitempty"`
	Selection     *Selection            `json:"selection,omitempty"`
	ForkSince     time.Time             `json:"fork_since,omitzero"`
	PendingForks  map[string]ForkTicket `json:"pending_forks,omitempty"`
	LastFork      time.Time             `json:"last_fork,omitzero"`
	ForkFailure   string                `json:"fork_failure,omitempty"`
	CacheRead     int64                 `json:"cache_read,omitempty"`
	ReviewDate    string                `json:"review_date,omitempty"`
	ReviewBatches int                   `json:"review_batches,omitempty"`
	ReviewedTurns int                   `json:"reviewed_turns,omitempty"`
	Follow        bool                  `json:"follow,omitempty"`
	Core          []string              `json:"core,omitempty"`
	LastRetired   int                   `json:"last_retired,omitempty"`
	Policy        *Policy               `json:"policy,omitempty"`
	Failure       string                `json:"failure,omitempty"`
	RetryAt       time.Time             `json:"retry_at,omitzero"`

	AutoSince     time.Time `json:"auto_since,omitzero"`
	LastTidy      time.Time `json:"last_tidy,omitzero"`
	LastProcessed time.Time `json:"last_processed,omitzero"`
	Project       string    `json:"project"`
	Enabled       bool      `json:"enabled"`
	Notes         []Note    `json:"notes"` // newest first
}

type Store struct{ project, path string }

func projectStore(root, project string) Store {
	name := fmt.Sprintf("%x.json", sha256.Sum256([]byte(project)))
	return Store{project, filepath.Join(root, "memory", name)}
}

func (s Store) readRaw() (Book, error) {
	f, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return Book{Project: s.project, Follow: s.project != GlobalScope, Notes: []Note{}}, nil
	}
	if err != nil {
		return Book{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return Book{}, err
	}
	var b Book
	if len(data) > maxFile || json.Unmarshal(data, &b) != nil || b.Project != s.project || b.Notes == nil {
		return Book{}, errors.New("invalid project memory file")
	}
	if b.Policy != nil {
		*b.Policy = b.Policy.normalized()
	}
	for i, n := range b.Notes {
		b.Notes[i].Kind = n.Type()
	}
	return b, b.validate()
}

func (b Book) validate() error {
	if len(b.Notes)+len(b.Temporary) > maxNotes {
		return fmt.Errorf("project memory holds at most %d notes", maxNotes)
	}
	seen := make(map[string]bool)
	kinds := map[string]string{}
	pinned := 0
	for _, timed := range []bool{false, true} {
		clear(seen)
		for _, n := range *b.layer(timed) {
			if n.Temporary() != timed || (n.Kind != "" && n.Kind != Fact && n.Kind != Preference) {
				return errors.New("记忆类型或有效期无效")
			}
			if k, ok := kinds[n.Key]; ok && k != n.Type() {
				return errors.New("同名临时记忆与原记忆的类型必须一致")
			}
			kinds[n.Key] = n.Type()
			if n.Key == "" || len(n.Key) > 96 || seen[n.Key] || !utf8.ValidString(n.Key) || strings.ContainsFunc(n.Key, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) || r == '=' }) {
				return errors.New("memory keys must be unique, 1–96 bytes, without spaces, control characters or '='")
			}
			seen[n.Key] = true
			if n.Text == "" || len(n.Text) > 768 || !utf8.ValidString(n.Text) || strings.ContainsFunc(n.Text, unicode.IsControl) {
				return errors.New("memory text must be one line, 1–768 bytes, without control characters")
			}
			// Even HTML-escaped JSON must fit alongside the other pinned notes.
			if raw, err := json.Marshal(n); err != nil || len(raw) > (maxBytes-2)/maxPinned-1 {
				return errors.New("memory note too large after JSON encoding")
			}
			if n.Pinned {
				pinned++
			}
		}
	}
	if pinned > maxPinned {
		return fmt.Errorf("at most %d pinned notes per project", maxPinned)
	}
	return nil
}

func (s Store) Enable(ctx context.Context, enabled bool) (Book, error) {
	if g, err := globalStore(s.root()).Read(); err != nil {
		return Book{}, err
	} else if g.Selection != nil {
		if g.Enabled && !enabled {
			return Book{}, errors.New("已全局开启，请先在记忆设置中关闭全局启用")
		}
		if !g.Enabled {
			keys := slices.DeleteFunc(g.Selection.Keys, func(k string) bool { return k == s.project })
			if enabled {
				keys = append(keys, s.project)
			}
			if err = globalStore(s.root()).rules(ctx, false, keys, g.Settings()); err != nil {
				return Book{}, err
			}
		}
		return s.Read()
	}
	return s.update(ctx, func(b *Book) error {
		b.Follow = false
		if enabled && !b.Enabled && b.Policy != nil && b.Policy.background() {
			b.AutoSince = time.Now().UTC()
		}
		b.Enabled = enabled
		if !enabled {
			b.AutoSince = time.Time{}
		}
		return nil
	})
}

func (s Store) Set(ctx context.Context, key, text string, pinned bool) (Book, error) {
	return s.SetNote(ctx, Note{Key: key, Text: text, Pinned: pinned})
}

func (s Store) SetNote(ctx context.Context, n Note) (Book, error) {
	return s.update(ctx, func(b *Book) error {
		return b.putNote(Note{Key: n.Key, Text: n.Text, Kind: n.Kind, Pinned: n.Pinned, ExpiresAt: n.ExpiresAt})
	})
}

func (s Store) Forget(ctx context.Context, key string) (Book, error) {
	return s.update(ctx, func(b *Book) error {
		count := len(b.Notes) + len(b.Temporary)
		for _, layer := range []*[]Note{&b.Notes, &b.Temporary} {
			*layer = slices.DeleteFunc(*layer, func(n Note) bool { return n.Key == key })
		}
		if count == len(b.Notes)+len(b.Temporary) {
			return errors.New("unknown memory key")
		}
		b.revokeJobs()
		return nil
	})
}

func (b *Book) revokeJobs() {
	b.PendingForks = nil
	// Revoke outstanding jobs so an in-flight extraction cannot undo forget.
	if !b.AutoSince.IsZero() {
		b.AutoSince = time.Now().UTC()
	}
}

// Lock a stable sibling across read/modify/rename. Readers see a complete
// snapshot without waiting for writers, including during model startup.
func (s Store) update(ctx context.Context, change func(*Book) error) (Book, error) {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return Book{}, err
	}
	lock, err := os.OpenFile(s.path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return Book{}, err
	}
	defer lock.Close()
	for {
		if err = ctx.Err(); err != nil {
			return Book{}, err
		}
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			break
		}
		select {
		case <-ctx.Done():
			return Book{}, ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	if err != nil {
		return Book{}, err
	}
	b, err := s.Read()
	if err != nil {
		return Book{}, err
	}
	before := b
	if err = change(&b); err != nil {
		return Book{}, err
	}
	if err = b.validate(); err != nil {
		return Book{}, err
	}
	saved := b
	if saved.Follow {
		saved.Policy = nil
		saved.Enabled = false
	}
	data, err := json.MarshalIndent(saved, "", "  ")
	if len(data) > maxFile {
		return Book{}, errors.New("记忆库文件已满")
	}
	if err != nil {
		return Book{}, err
	}
	tmp, err := os.CreateTemp(dir, ".memory-")
	if err != nil {
		return Book{}, err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(append(data, '\n')); err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), s.path)
	}
	if err != nil {
		return Book{}, err
	}
	if !b.LastTidy.IsZero() || len(b.Notes) > 0 || len(before.Notes) > 0 || len(b.Temporary)+len(before.Temporary) > 0 {
		if err = s.writeIndex(b); err != nil {
			return b, err
		}
	}
	return b, nil
}
