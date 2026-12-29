//go:build darwin || linux

package memory

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type job struct {
	Session         string
	Turn            string
	Since, Finished time.Time
	Lines           []string
}

// Enqueue runs after persistence, outside session locks. A rename publishes a
// complete job. The consumer never takes the project lock during inference.
func Enqueue(root, cwd, turn, prompt string, started, finished time.Time, session ...string) error {
	return EnqueueSession(root, cwd, "", turn, prompt, started, finished, session...)
}
func EnqueueSession(root, cwd, workspaceName, turn, prompt string, started, finished time.Time, session ...string) error {
	if _, err := os.Stat(filepath.Join(root, "memory")); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	s, err := OpenSession(root, cwd, workspaceName)
	if err != nil {
		return err
	}
	b, err := s.Read()
	if err != nil || !b.Enabled || b.AutoSince.IsZero() || started.Before(b.AutoSince) {
		return err
	}
	lines := candidates(prompt)
	if len(lines) == 0 {
		return nil
	}
	if err = os.MkdirAll(s.QueueDir(), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".extract-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	j := job{Turn: turn, Since: b.AutoSince, Finished: finished, Lines: lines}
	if len(session) > 0 {
		j.Session = session[0]
	}
	err = json.NewEncoder(f).Encode(j)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	name := fmt.Sprintf("%x.json", sha256.Sum256([]byte(turn)))
	return os.Rename(f.Name(), filepath.Join(s.QueueDir(), name))
}

type Selector func(context.Context, []string) ([]int, error)

func (s Store) Drain(ctx context.Context, selectNotes Selector) (int, error) {
	return s.drain(ctx, selectNotes, nil)
}
func (s Store) drain(ctx context.Context, selectNotes Selector, epoch *time.Time) (int, error) {
	lock, err := os.OpenFile(s.path+".consumer", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return 0, err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return 0, nil
		}
		return 0, err
	}
	files, err := os.ReadDir(s.QueueDir())
	if err != nil {
		return 0, err
	}
	count := 0
	var failures []error
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return count, err
		}
		if !strings.HasSuffix(file.Name(), ".json") || !file.Type().IsRegular() {
			continue
		}
		path := filepath.Join(s.QueueDir(), file.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			return count, err
		}
		var j job
		if json.Unmarshal(data, &j) != nil || j.Turn == "" || len(j.Lines) > 8 || j.Since.IsZero() {
			// A corrupt item must not keep launchd's QueueDirectories busy.
			if err := os.Rename(path, s.path+".invalid-"+file.Name()); err != nil {
				return count, err
			}
			failures = append(failures, errors.New("invalid memory job quarantined"))
			continue
		}
		b, err := s.Read()
		if err != nil {
			return count, err
		}
		if b.Enabled && b.AutoSince.Equal(j.Since) {
			if epoch != nil && !epoch.Equal(j.Since) {
				continue
			}
			choices, err := selectNotes(ctx, j.Lines)
			if err != nil {
				return count, err
			}
			_, err = s.update(ctx, func(current *Book) error {
				if current.Enabled && current.AutoSince.Equal(j.Since) {
					current.learn(j, choices)
				}
				return nil
			})
			if err != nil {
				return count, err
			}
		}
		if err = os.Remove(path); err != nil {
			return count, err
		}
		count++
	}
	return count, errors.Join(failures...)
}
