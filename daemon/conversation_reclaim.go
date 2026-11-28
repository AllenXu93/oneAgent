//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

type reclaimProof struct {
	tip     int64
	matches map[string]map[int64]bool
}

func matchedWorkerEvents(events []local.ConversationEvent) map[string]map[int64]bool {
	matches := map[string]map[int64]bool{}
	for _, e := range events {
		if len(e.Sources) != 2 {
			continue
		}
		run, end, ok := strings.Cut(strings.TrimPrefix(e.Sources[0], "w/"), "/")
		if !ok {
			continue
		}
		position, err := strconv.ParseInt(end, 10, 64)
		if err != nil {
			continue
		}
		if matches[run] == nil {
			matches[run] = map[int64]bool{}
		}
		matches[run][position] = true
	}
	return matches
}

type reclaimCheck struct {
	tip int64
	log session.WorkerLogRevision
	at  time.Time
}

func (s *Conversations) reclaimSettled(ctx context.Context) error {
	runs, err := s.manager.List(ctx, session.ListOptions{})
	if err != nil {
		return err
	}
	var failures []error
	for _, run := range runs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if run.NativeID == "" {
			continue
		}
		if !session.Terminal(run.Status) {
			// A later queued turn can run for hours. Publish verified native
			// positions for earlier completed turns as collection catches up.
			if run.Turns > 1 && s.db.HasCompletionRef(ctx, run.Engine, run.NativeID) {
				ref := store.Ref{Engine: run.Engine, NativeID: run.NativeID}
				check := s.reclaimChecks[run.ID]
				tip, err := s.db.CollectedTip(ctx, ref)
				if err == nil && tip != check.tip && time.Since(check.at) >= reclaimEvery {
					_, _, err = s.snapshot(ctx, run.ID, true)
					if err == nil {
						s.reclaimChecks[run.ID] = reclaimCheck{tip: tip, at: time.Now()}
					}
				}
				if err != nil {
					failures = append(failures, err)
				}
			}
			continue
		}
		revision, ok := s.manager.ReclaimableWorkerLog(run.ID)
		if !ok {
			if err := s.forgetReclaimCheck(ctx, run.ID); err != nil {
				failures = append(failures, err)
			}
			continue
		}
		tip, err := s.db.CollectedTip(ctx, store.Ref{Engine: run.Engine, NativeID: run.NativeID})
		if err != nil {
			failures = append(failures, err)
			continue
		}
		check := reclaimCheck{tip: tip, log: revision}
		if tip == 0 {
			continue
		}
		verified, err := s.reclaimCheck(ctx, run.ID)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if verified == check {
			continue
		}
		c, _, err := s.snapshot(ctx, run.ID, true)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		s.mu.Lock()
		proof := s.proofs[c.ID]
		s.mu.Unlock()
		matches := proof.matches[run.ID]
		if proof.tip == 0 || len(matches) == 0 {
			if err := s.rememberReclaimCheck(ctx, run.ID, check); err != nil {
				failures = append(failures, err)
			}
			continue
		}
		err = s.manager.ReclaimWorkerLog(ctx, run.ID, matches, func(start int64, body []byte, ends []int64) error {
			return s.db.ArchiveWorkerPrefix(ctx, c.ID, run.ID, c.Ref, proof.tip, start, body, ends)
		})
		if err == nil {
			if err := s.rememberReclaimCheck(ctx, run.ID, check); err != nil {
				failures = append(failures, err)
			}
		} else if !errors.Is(err, session.ErrWorkerLogBusy) && !errors.Is(err, local.ErrConversationChanged) {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// reclaimCheck is the last verified position for a run: in memory while the
// daemon runs, in the store after a restart so settled sessions are not
// snapshotted again just to learn nothing changed.
func (s *Conversations) reclaimCheck(ctx context.Context, runID string) (reclaimCheck, error) {
	if check, ok := s.reclaimChecks[runID]; ok {
		return check, nil
	}
	saved, ok, err := s.db.ReclaimCheck(ctx, runID)
	if err != nil || !ok {
		return reclaimCheck{}, err
	}
	check := reclaimCheck{tip: saved.Tip, log: session.WorkerLogRevision{
		Size: saved.LogSize, LogModified: saved.LogModified, ResultsModified: saved.ResultsModified,
	}}
	s.reclaimChecks[runID] = check
	return check, nil
}

// rememberReclaimCheck keeps a verified position for the next pass and, when it
// names a worker log revision, across restarts. The throttle an in-progress run
// records has no revision and stays in memory.
func (s *Conversations) rememberReclaimCheck(ctx context.Context, runID string, check reclaimCheck) error {
	s.reclaimChecks[runID] = check
	if check.log.Size == 0 {
		return nil
	}
	return s.db.SaveReclaimCheck(ctx, runID, local.ReclaimCheck{
		Tip: check.tip, LogSize: check.log.Size,
		LogModified: check.log.LogModified, ResultsModified: check.log.ResultsModified,
	})
}

func (s *Conversations) forgetReclaimCheck(ctx context.Context, runID string) error {
	delete(s.reclaimChecks, runID)
	return s.db.DeleteReclaimCheck(ctx, runID)
}
