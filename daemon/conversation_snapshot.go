//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

func nativeSourceKey(offset int64, index int, e engine.Event) (string, error) {
	return local.NativeSourceKey(offset, index, e)
}

func (s *Conversations) missingProbesFor(id string) map[string]missingFileProbe {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.missingProbes[id]
	if len(list) == 0 {
		return nil
	}
	out := make(map[string]missingFileProbe, len(list))
	for _, p := range list {
		out[p.path] = p
	}
	return out
}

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
	c, err := resolveConversation(ctx, s.manager, s.db, id)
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
	cwd := latest.CWD
	rowLoaded := false
	rowCWD := ""
	rowGen := int64(-1)
	if c.Ref.NativeID != "" {
		row, g, err := s.db.GetSessionWithGen(ctx, c.Ref)
		if err != nil && latest.ID == "" {
			return c, t, err
		}
		if err == nil {
			rowLoaded, rowCWD, rowGen = true, row.CWD, g
			if cwd == "" {
				cwd = row.CWD
			}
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
			fid := nativeFileIdentity(info)
			fmt.Fprintf(&stamp, "%s/%d/%d/%d/%d/%d/%s;", run.ID, info.Size(), info.ModTime().UnixNano(), fid.Device, fid.Inode, fid.Change, run.Status)
		}
	}
	nextNano := c.NextChainAt.UnixNano()
	fmt.Fprintf(&stamp, "cwd:%q;rowcwd:%q;next:%d;", cwd, rowCWD, nextNano)
	stamp.WriteString(workspaceStamp(s.manager.Root()))
	key := stamp.String()
	previous, known := s.seen[c.ID]
	if known && previous == key && !missingProbesChanged(s.missingProbes[c.ID]) {
		if c.Ref.NativeID != "" {
			s.flushDirtyMedia(ctx, c.Ref)
		}
		return c, t, nil
	}
	// An active worker appends to its log constantly; republishing the whole
	// merged conversation on every 75 ms follow tick would keep SQLite busy and
	// make every other read wait. Stream deltas in between and publish the
	// merged view at most this often, except when a newly discovered chain
	// boundary (NextChainAt) requires immediate reconciliation.
	boundaryChanged := !c.NextChainAt.IsZero() && (!known || s.seenNextChain[c.ID] != nextNano)
	if !force && known && !boundaryChanged && time.Since(s.reconciled[c.ID]) < reconcileEvery {
		return c, t, nil
	}
	if !known && len(s.seen) >= 32 {
		clear(s.seen)
		clear(s.seenNextChain)
		clear(s.media)
		clear(s.forkPoints)
		clear(s.workers)
		clear(s.proofs)
		clear(s.reconciled)
		clear(s.missingProbes)
	}
	var native, worker []observedEvent
	forkPointsReady := true
	var nativeGen int64
	if c.Ref.NativeID != "" {
		events, tip, srcGen, eventCWD, err := s.db.CollectedEventsWithGen(ctx, c.Ref)
		if err != nil {
			return c, t, err
		}
		if tip != nativePosition.Tip {
			return c, t, local.ErrConversationChanged
		}
		if len(events) > 0 && ((rowGen >= 0 && srcGen != rowGen) || (eventCWD != "" && (!rowLoaded || eventCWD != rowCWD))) {
			return c, t, local.ErrConversationChanged
		}
		nativeGen = srcGen
		identities := make([]string, len(events))
		for i, e := range events {
			idKey, err := nativeSourceKey(e.Offset, e.Index, e.Event)
			if err != nil {
				return c, t, err
			}
			identities[i] = idKey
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
	runCWDs := make(map[string]string, len(c.Managed))
	for _, run := range c.Managed {
		if run.CWD != "" {
			runCWDs[run.ID] = run.CWD
		}
	}
	basePolicy := newResultImagePolicy(cwd, s.manager.Root(), s.manager.Config())
	policies := map[string]*resultImagePolicy{cwd: basePolicy}
	policyFor := func(dir string) *resultImagePolicy {
		if p, ok := policies[dir]; ok {
			return p
		}
		p := newResultImagePolicy(dir, s.manager.Root(), s.manager.Config())
		if basePolicy.rootsLoaded {
			p.rootsLoaded, p.roots = true, basePolicy.roots
		}
		policies[dir] = p
		return p
	}
	nativeKey := ""
	var nativeBySource map[string]observedEvent
	var priorAliases []string
	if c.Ref.NativeID != "" {
		if nk := c.Ref.Engine + ":" + c.Ref.NativeID; nk != c.ID {
			nativeKey = nk
			nativeBySource = make(map[string]observedEvent, len(native))
			for _, n := range native {
				nativeBySource[n.source] = n
			}
		} else if len(c.Managed) > 0 && c.Managed[0].ResumedFrom != "" {
			if aliases, aerr := s.db.ConversationAliasesForRef(ctx, c.Ref); aerr == nil {
				for _, alias := range aliases {
					if alias != "" && alias != c.ID {
						priorAliases = append(priorAliases, alias)
					}
				}
			}
		}
	}
	hasMixedCWD := false
	knownCWD := ""
	if rowLoaded && rowCWD != "" {
		knownCWD = filepath.Clean(rowCWD)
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
	events := reconcileConversationBounded(native, worker, latest, c.RootCreated, c.NextChainAt, &evidence)
	for _, run := range c.Managed {
		if run.CWD == "" {
			continue
		}
		clean := filepath.Clean(run.CWD)
		if knownCWD == "" {
			knownCWD = clean
		} else if knownCWD != clean {
			hasMixedCWD = true
			break
		}
	}
	sameSingleCWD := rowLoaded && rowCWD != "" && !hasMixedCWD
	var retryProbes []missingFileProbe
	seenRetry := map[string]struct{}{}
	for i := range events {
		entry := &events[i]
		if len(entry.Sources) == 0 || entry.Event.MediaText() == "" {
			continue
		}
		source := entry.Sources[0]
		eventCWD := cwd
		if strings.HasPrefix(source, "n/") {
			if rowCWD != "" {
				eventCWD = rowCWD
			}
		} else if rest, ok := strings.CutPrefix(source, "w/"); ok {
			if runID, _, ok := strings.Cut(rest, "/"); ok {
				if rcwd := runCWDs[runID]; rcwd != "" {
					eventCWD = rcwd
				}
			}
		}
		canMirrorRelative := !rowLoaded || rowCWD == "" || (eventCWD != "" && filepath.Clean(eventCWD) == filepath.Clean(rowCWD))
		var mirrorAssetIDs []string
		if strings.HasPrefix(source, "n/") {
			var offset int64
			var index int
			if _, parseErr := fmt.Sscanf(source, "n/%d/%d/", &offset, &index); parseErr == nil {
				source = nativeImageIdentity(offset, index, entry.Event)
				if nativeKey != "" {
					_, curImgs := engine.MessageParts(entry.Event.MediaText())
					mirrorAssetIDs = make([]string, len(curImgs))
					for idx, img := range curImgs {
						if !canMirrorRelative && store.IsRelativeImageSource(img.Source) {
							continue
						}
						mirrorAssetIDs[idx] = imageOccurrence(source, idx)
					}
				}
			}
		} else if nativeKey != "" {
			for _, alt := range entry.Sources[1:] {
				if nat, ok := nativeBySource[alt]; ok {
					_, natImgs := engine.MessageParts(nat.event.MediaText())
					_, curImgs := engine.MessageParts(entry.Event.MediaText())
					natID := nativeImageIdentity(nat.offset, nat.index, nat.event)
					matched := local.MatchMessageImages(curImgs, natImgs)
					mirrorAssetIDs = make([]string, len(curImgs))
					for idx, natIdx := range matched {
						if natIdx >= 0 {
							if !canMirrorRelative && store.IsRelativeImageSource(curImgs[idx].Source) {
								continue
							}
							mirrorAssetIDs[idx] = imageOccurrence(natID, natIdx)
						}
					}
					break
				}
			}
		}
		hasMirror := false
		for _, mid := range mirrorAssetIDs {
			if mid != "" {
				hasMirror = true
				break
			}
		}
		opts := imageMaterializeOptions{
			queueUpload:            true,
			mirrorSession:          nativeKey,
			mirrorAssetIDs:         mirrorAssetIDs,
			guardNativeGen:         c.Ref.NativeID != "" && len(native) > 0 && (strings.HasPrefix(entry.Sources[0], "n/") || hasMirror),
			nativeGen:              nativeGen,
			rejectUnpinnedRelative: hasMixedCWD,
		}
		if nativeKey != "" && len(mirrorAssetIDs) > 0 {
			ms, ids, evCWD := nativeKey, mirrorAssetIDs, eventCWD
			opts.storedFallback = func(imageIndex int, _, sourceURL string, requireSourceMatch bool) (turnresult.Asset, []byte, string, bool, error) {
				if imageIndex < 0 || imageIndex >= len(ids) || ids[imageIndex] == "" {
					return turnresult.Asset{}, nil, "", false, nil
				}
				_, asset, digest, _, cachedSource, err := s.db.ResultAssetMeta(ctx, ms, ids[imageIndex])
				if errors.Is(err, turnresult.ErrNotFound) || asset.Status != "ready" || digest == "" {
					return turnresult.Asset{}, nil, "", false, nil
				}
				if err != nil {
					return turnresult.Asset{}, nil, "", false, err
				}
				reusedSource := cachedSource
				if sourceURL != "" {
					eff := local.EffectiveImageSource(evCWD, sourceURL)
					if cachedSource != "" && !local.CacheSourceMatches(cachedSource, sourceURL, eff) {
						return turnresult.Asset{}, nil, "", false, nil
					}
					if store.IsRelativeImageSource(sourceURL) && evCWD != "" && cachedSource != eff {
						// Unpinned legacy relative row on the native session:
						// only reuse when every known CWD in this conversation
						// agrees (preserving the unpinned source rather than
						// fabricating a CWD-bound key), and reject both before
						// and after disk reads whenever any CWD mismatch exists
						// so late-arriving files in a new directory are never
						// shadowed by older cache.
						if !sameSingleCWD || filepath.Clean(rowCWD) != filepath.Clean(evCWD) {
							return turnresult.Asset{}, nil, "", false, nil
						}
						if reusedSource == "" {
							reusedSource = sourceURL
						}
					} else if cachedSource == "" && requireSourceMatch {
						return turnresult.Asset{}, nil, "", false, nil
					}
				}
				data, err := s.db.ResultBlob(ctx, digest)
				if errors.Is(err, turnresult.ErrNotFound) {
					return turnresult.Asset{}, nil, "", false, nil
				}
				if err != nil {
					return turnresult.Asset{}, nil, "", false, err
				}
				return asset, data, reusedSource, len(data) > 0 && turnresult.Digest(data) == digest, nil
			}
		} else if len(priorAliases) > 0 {
			aliases, evCWD := priorAliases, eventCWD
			opts.storedFallback = func(_ int, occurrenceID, sourceURL string, requireSourceMatch bool) (turnresult.Asset, []byte, string, bool, error) {
				if occurrenceID == "" {
					return turnresult.Asset{}, nil, "", false, nil
				}
				for _, alias := range aliases {
					_, asset, digest, _, cachedSource, err := s.db.ResultAssetMeta(ctx, alias, occurrenceID)
					if errors.Is(err, turnresult.ErrNotFound) || asset.Status != "ready" || digest == "" {
						continue
					}
					if err != nil {
						return turnresult.Asset{}, nil, "", false, err
					}
					reusedSource := cachedSource
					if sourceURL != "" {
						eff := local.EffectiveImageSource(evCWD, sourceURL)
						if cachedSource != "" && !local.CacheSourceMatches(cachedSource, sourceURL, eff) {
							continue
						}
						if store.IsRelativeImageSource(sourceURL) && evCWD != "" && cachedSource != eff {
							if !sameSingleCWD || filepath.Clean(rowCWD) != filepath.Clean(evCWD) {
								continue
							}
							if reusedSource == "" {
								reusedSource = sourceURL
							}
						} else if cachedSource == "" && requireSourceMatch {
							continue
						}
					}
					data, err := s.db.ResultBlob(ctx, digest)
					if errors.Is(err, turnresult.ErrNotFound) {
						continue
					}
					if err != nil {
						return turnresult.Asset{}, nil, "", false, err
					}
					if len(data) > 0 && turnresult.Digest(data) == digest {
						return asset, data, reusedSource, true, nil
					}
				}
				return turnresult.Asset{}, nil, "", false, nil
			}
		}
		_, eventRetryProbes, err := materializeImages(ctx, s.db, c.ID, c.Ref, policyFor(eventCWD), source, &entry.Event, opts)
		if err != nil {
			return c, t, err
		}
		for _, p := range eventRetryProbes {
			if _, ok := seenRetry[p.path]; ok {
				continue
			}
			seenRetry[p.path] = struct{}{}
			retryProbes = append(retryProbes, p)
		}
	}
	changed, err := s.db.PublishConversation(ctx, c.ID, c.Ref, nativePosition, events)
	if err != nil {
		return c, t, err
	}
	if c.Ref.NativeID != "" && len(c.Managed) > 0 && c.Managed[0].ID == c.ID && c.Managed[0].ResumedFrom == "" && !c.Managed[0].Created.IsZero() {
		if err = s.db.RecordConversationRoot(ctx, c.Ref, c.ID, c.Managed[0].Created); err != nil {
			return c, t, err
		}
	}
	s.proofs[c.ID] = reclaimProof{tip: nativePosition.Tip, matches: matchedWorkerEvents(events)}
	if forkPointsReady {
		s.seen[c.ID] = key
	} else {
		// A temporarily unavailable native file must be retried even when
		// collection and the worker logs have not changed since this read.
		delete(s.seen, c.ID)
	}
	s.seenNextChain[c.ID] = nextNano
	s.reconciled[c.ID] = time.Now()
	if len(retryProbes) > 0 {
		s.missingProbes[c.ID] = retryProbes
	} else {
		delete(s.missingProbes, c.ID)
	}
	// The durable accepted this view. Publish after the transaction, so a
	// follower woken here reads at least this state. A reconcile that found
	// nothing new skips the notice: it would only wake the loop that ran it.
	if changed {
		s.notifyConversation(c)
	}
	return c, t, nil
}

func nativeObservationIdentity(e store.Event) (string, error) {
	return nativeSourceKey(e.Offset, e.Index, e.Event)
}
