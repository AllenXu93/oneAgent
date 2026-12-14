//go:build darwin || linux

package daemon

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

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

func (s *Conversations) snapshot(ctx context.Context, id string, force bool) (session.Conversation, store.Transcript, error) {
	for {
		c, t, err := s.snapshotOnce(ctx, id, force)
		if !errors.Is(err, local.ErrConversationChanged) {
			return c, t, err
		}
	}
}

func (s *Conversations) snapshotOnce(ctx context.Context, id string, force bool) (session.Conversation, store.Transcript, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return session.Conversation{}, store.Transcript{}, err
	}
	// A daemon and an embedded host may share this state directory. Serialize
	// their snapshots so an older worker view cannot overwrite a newer one.
	lock, err := os.OpenFile(filepath.Join(s.manager.Root(), "conversation.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return session.Conversation{}, store.Transcript{}, err
	}
	defer lock.Close()
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return session.Conversation{}, store.Transcript{}, err
		}
		select {
		case <-ctx.Done():
			return session.Conversation{}, store.Transcript{}, ctx.Err()
		case <-time.After(15 * time.Millisecond):
		}
	}
	return s.reconcile(ctx, id, force)
}

func (s *Conversations) reconcile(ctx context.Context, id string, force bool) (session.Conversation, store.Transcript, error) {
	c, err := s.manager.Conversation(ctx, id)
	if err != nil {
		return c, store.Transcript{}, err
	}
	t := store.Transcript{Session: c.ID, Events: []engine.Event{}}
	var latest session.Session
	if len(c.Managed) > 0 {
		latest = c.Managed[len(c.Managed)-1]
		t.Status, t.TurnID = latest.Status, latest.TurnID
	}
	var stamp strings.Builder
	var nativePosition local.CollectedPosition
	workerFiles := make(map[string]os.FileInfo, len(c.Managed))
	if c.Ref.NativeID != "" {
		row, err := s.db.GetSession(ctx, c.Ref)
		if err != nil && latest.ID == "" {
			return c, t, err
		}
		if latest.ID == "" {
			t.Status = row.Status
		} else if err == nil {
			row.ApplyManagedStatus(latest.Status, latest.IncompleteReason, latest.Updated, time.Now())
			t.Status = row.Status
		}
		position, err := s.db.CollectedPosition(ctx, c.Ref)
		if err != nil {
			return c, t, err
		}
		nativePosition = position
		fmt.Fprintf(&stamp, "%s/%d/%d/%d;", c.Ref.String(), position.Tip, position.ClientMessageRevision, position.Generation)
	}
	for _, run := range c.Managed {
		info, err := os.Stat(filepath.Join(s.manager.Root(), run.ID, "events.jsonl"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return c, t, err
		}
		workerFiles[run.ID] = info
		if info != nil {
			fmt.Fprintf(&stamp, "%s/%d/%d/%s;", run.ID, info.Size(), info.ModTime().UnixNano(), run.Status)
		}
	}
	key := stamp.String()
	previous, known := s.seen[c.ID]
	if known && previous == key {
		return c, t, nil
	}
	// An active worker appends to its log constantly; republishing the whole
	// merged conversation on every 75 ms follow tick would keep SQLite busy and
	// make every other read wait. Stream deltas in between and publish the
	// merged view at most this often.
	if !force && known && time.Since(s.reconciled[c.ID]) < reconcileEvery {
		return c, t, nil
	}
	if !known && len(s.seen) >= 32 {
		clear(s.seen)
		clear(s.media)
		clear(s.forkPoints)
		clear(s.workers)
		clear(s.proofs)
		clear(s.reconciled)
	}
	var native, worker []observedEvent
	forkPointsReady := true
	if c.Ref.NativeID != "" {
		events, tip, err := s.db.CollectedEvents(ctx, c.Ref)
		if err != nil {
			return c, t, err
		}
		if tip != nativePosition.Tip {
			return c, t, local.ErrConversationChanged
		}
		identities := make([]string, len(events))
		for i, e := range events {
			id, err := nativeObservationIdentity(e)
			if err != nil {
				return c, t, err
			}
			identities[i] = id
		}
		s.recoverMedia(ctx, c.Ref, tip, events)
		forkPointsReady = s.recoverForkPoints(ctx, c.Ref, tip, events)
		for i, e := range events {
			native = append(native, observedEvent{source: identities[i], event: e.Event, offset: e.Offset, index: e.Index})
		}
	}
	for _, run := range c.Managed {
		events, err := s.workerEvents(run.ID, workerFiles[run.ID])
		if err != nil {
			return c, t, err
		}
		worker = append(worker, events...)
	}
	cwd := latest.CWD
	if cwd == "" && c.Ref.NativeID != "" {
		if row, e := s.db.GetSession(ctx, c.Ref); e == nil {
			cwd = row.CWD
		}
	}
	var evidence nativeEvidence
	if len(worker) > 0 {
		switch c.Ref.Engine {
		case "codex":
			key := local.Key{Engine: c.Ref.Engine, NativeID: c.Ref.NativeID}
			evidence.queueClientID = func(offset int64) string { return s.codexQueueClientID(ctx, key, offset) }
		case "agy":
			evidence.sameAgyImages = func(worker, native string) bool { return agyMatchingImages(ctx, s.db, c.Ref, cwd, worker, native) }
		}
	}
	events := reconcileConversation(native, worker, latest, &evidence)
	for i := range events {
		entry := &events[i]
		if len(entry.Sources) == 0 || entry.Event.MediaText() == "" {
			continue
		}
		source := entry.Sources[0]
		if strings.HasPrefix(source, "n/") {
			var offset int64
			var index int
			if _, parseErr := fmt.Sscanf(source, "n/%d/%d/", &offset, &index); parseErr == nil {
				source = nativeImageIdentity(offset, index, entry.Event)
			}
		}
		if _, err = materializeImages(ctx, s.db, c.Ref, c.ID, cwd, source, &entry.Event); err != nil {
			return c, t, err
		}
	}
	changed, err := s.db.PublishConversation(ctx, c.ID, c.Ref, nativePosition, events)
	if err != nil {
		return c, t, err
	}
	s.proofs[c.ID] = reclaimProof{tip: nativePosition.Tip, matches: matchedWorkerEvents(events)}
	if forkPointsReady {
		s.seen[c.ID] = key
	} else {
		// A temporarily unavailable native file must be retried even when
		// collection and the worker logs have not changed since this read.
		delete(s.seen, c.ID)
	}
	s.reconciled[c.ID] = time.Now()
	// The durable accepted this view. Publish after the transaction, so a
	// follower woken here reads at least this state. A reconcile that found
	// nothing new skips the notice: it would only wake the loop that ran it.
	if changed {
		s.notifyConversation(c)
	}
	return c, t, nil
}

func nativeObservationIdentity(e store.Event) (string, error) {
	event := e.Event
	// Receipt metadata can arrive after the source alias was issued.
	event.MessageID, event.ClientMessageID = "", ""
	payload, err := json.Marshal(event)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("n/%d/%d/%x", e.Offset, e.Index, sha256.Sum256(payload)), nil
}
