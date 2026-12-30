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
	Kind            string `json:"-"`
	Session         string
	Turn            string
	Since, Finished time.Time
	Lines           []string
}

// Enqueue runs after persistence, outside session locks. A rename publishes a
// complete job. The consumer never takes the project lock during inference.
func Enqueue(root, cwd, turn, prompt string, started, finished time.Time, session ...string) error {
	t := TurnInput{ID: turn, Prompt: prompt, Started: started, Finished: finished}
	if len(session) > 0 {
		t.Session = session[0]
	}
	return EnqueueSession(root, cwd, "", t)
}

type TurnInput struct {
	Session, ID, Prompt, Answer string
	Number                      int
	Started, Finished           time.Time
}

func EnqueueSession(root, cwd, workspaceName string, t TurnInput) error {
	turn, prompt, started, finished := t.ID, t.Prompt, t.Started, t.Finished
	if _, err := os.Stat(filepath.Join(root, "memory")); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	s, err := OpenSession(root, cwd, workspaceName)
	if err != nil {
		return err
	}
	b, err := s.Read()
	if err != nil || !b.Enabled {
		return err
	}
	p := b.Settings()
	if p.IdleMinutes > 0 {
		if err = s.scheduleFork(b, t); err != nil {
			return err
		}
	}
	if b.AutoSince.IsZero() || started.Before(b.AutoSince) {
		return nil
	}
	lines := candidates(prompt)
	if p.ReviewDaily && p.ReviewReplies {
		if pair := solutionCandidate(prompt, t.Answer); pair != "" {
			lines = append(lines[:min(len(lines), 7)], pair)
		}
	}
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
	j.Session = t.Session
	err = json.NewEncoder(f).Encode(j)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(s.QueueDir(), jobName(turn, started, p.ReviewDaily)))
}

func jobName(turn string, started time.Time, daily bool) string {
	name := fmt.Sprintf("%x.json", sha256.Sum256([]byte(turn)))
	if daily {
		return started.UTC().Format("20060102T150405.000000000") + "-" + name
	}
	return name
}

// Fork and daily review must not send the same turn to two models at once.
// This lock never blocks normal reads, writes or enqueues.
var errConsumerBusy = errors.New("工作空间正在复盘，稍后再试")

func (s Store) consumer() (*os.File, error) {
	lock, err := os.OpenFile(s.path+".consumer", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errConsumerBusy
		}
		return nil, err
	}
	return lock, nil
}

// Acknowledgements are committed with the fork results, even when no note
// qualified. If the process exits before unlink, the next consumer finishes
// the cleanup without opening the queued text or invoking the daily model.
func (s Store) clearForkAcks(ctx context.Context, b Book) error {
	if len(b.ForkAcks) == 0 {
		return nil
	}
	for _, name := range b.ForkAcks {
		if filepath.Base(name) != name || !strings.HasSuffix(name, ".json") {
			return errors.New("无效的复盘任务文件名")
		}
		if err := os.Remove(filepath.Join(s.QueueDir(), name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	_, err := s.update(ctx, func(cur *Book) error { cur.ForkAcks = nil; return nil })
	return err
}

type Selector func(context.Context, []string) ([]int, error)

func (s Store) Drain(ctx context.Context, selectNotes Selector) (int, error) {
	return s.drain(ctx, selectNotes, nil)
}

// A successful batch is saved before its jobs are removed. Each job carries
// the original turn ID and timestamp, so replay after a crash is idempotent.
const (
	reviewBatchLines    = 16
	reviewBatchesPerDay = 4
)

type pendingJob struct {
	job
	path string
}

func (s Store) applyBatch(ctx context.Context, jobs []pendingJob, selectNotes classifier, scheduled bool) error {
	b, err := s.Read()
	if err != nil {
		return err
	}
	if !b.Enabled || !b.AutoSince.Equal(jobs[0].Since) {
		return errors.New("复盘设置已变化")
	}
	var lines []string
	for _, j := range jobs {
		lines = append(lines, j.Lines...)
	}
	choices, err := selectNotes(ctx, lines)
	if err != nil {
		return err
	}
	keep, err := choices.kinds(lines)
	if err != nil {
		return err
	}
	_, err = s.update(ctx, func(current *Book) error {
		if !current.Enabled || !current.AutoSince.Equal(b.AutoSince) {
			return nil
		}
		current.LastProcessed = time.Now().UTC()
		current.Failure = ""
		current.RetryAt = time.Time{}
		offset := 0
		for _, j := range jobs {
			for i := range j.Lines {
				if kind := keep[offset+i]; kind != "" {
					j.Kind = kind
					current.learn(j.job, []int{i})
				}
			}
			offset += len(j.Lines)
		}
		if scheduled {
			day := time.Now().Format(time.DateOnly)
			if current.ReviewDate != day {
				current.ReviewDate = day
				current.ReviewBatches = 0
				current.ReviewedTurns = 0
			}
			current.ReviewBatches++
			current.ReviewedTurns += len(jobs)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, j := range jobs {
		if err = os.Remove(j.path); err != nil {
			return err
		}
	}
	return nil
}

func (s Store) drain(ctx context.Context, selectNotes Selector, epoch *time.Time) (int, error) {
	return s.drainClassified(ctx, func(ctx context.Context, lines []string) (selection, error) {
		ids, err := selectNotes(ctx, lines)
		return inferred(lines, ids), err
	}, epoch)
}

func (s Store) drainClassified(ctx context.Context, selectNotes classifier, epoch *time.Time) (int, error) {
	lock, err := s.consumer()
	if err != nil {
		return 0, err
	}
	defer lock.Close()
	book, err := s.Read()
	if err != nil {
		return 0, err
	}
	if err = s.clearForkAcks(ctx, book); err != nil {
		return 0, err
	}
	if epoch != nil && !epoch.Equal(book.AutoSince) {
		return 0, errors.New("提取设置已变化")
	}
	daily := book.Settings().ReviewDaily && book.Enabled
	if daily && epoch == nil {
		return 0, errors.New("每日复盘请使用记忆设置中的立即整理")
	}
	limit, batches := 1, -1
	if daily {
		limit, batches = reviewBatchLines, reviewBatchesPerDay
		if book.ReviewDate == time.Now().Format(time.DateOnly) {
			batches -= book.ReviewBatches
		}
		if batches <= 0 {
			return 0, nil
		}
	}
	files, err := os.ReadDir(s.QueueDir())
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	count := 0
	var batch []pendingJob
	size := 0
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := s.applyBatch(ctx, batch, selectNotes, daily); err != nil {
			return err
		}
		count += len(batch)
		batch = nil
		size = 0
		batches--
		return nil
	}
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
		if json.Unmarshal(data, &j) != nil || j.Turn == "" || len(j.Lines) == 0 || len(j.Lines) > 8 || j.Since.IsZero() {
			// A corrupt item must not keep launchd's QueueDirectories busy.
			if err := os.Rename(path, s.path+".invalid-"+file.Name()); err != nil {
				return count, err
			}
			failures = append(failures, errors.New("invalid memory job quarantined"))
			continue
		}
		if !book.Enabled || !book.AutoSince.Equal(j.Since) {
			// Never delete a newer generation if settings changed during this pass.
			current, e := s.Read()
			if e != nil {
				return count, e
			}
			if current.Enabled && current.AutoSince.Equal(j.Since) {
				continue
			}
			if err = os.Remove(path); err != nil {
				return count, err
			}
			count++
			continue
		}
		if size+len(j.Lines) > limit {
			if err = flush(); err != nil {
				return count, err
			}
			if batches == 0 {
				break
			}
		}
		batch = append(batch, pendingJob{j, path})
		size += len(j.Lines)
		if size >= limit {
			if err = flush(); err != nil {
				return count, err
			}
			if batches == 0 {
				break
			}
		}
	}
	if err = flush(); err != nil {
		return count, err
	}
	return count, errors.Join(failures...)
}
