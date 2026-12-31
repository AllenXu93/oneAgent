package memstore

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/store"
)

type resultImageKey struct {
	ref store.Ref
	id  string
}
type resultImageStageKey struct {
	ref      store.Ref
	id       string
	boundCWD string
}
type resultImagePruneKey struct {
	ref    store.Ref
	turnID string
	id     string
}
type prunedTurnImageCandidate struct {
	item      store.TurnImage
	boundCWD  string
	boundCWDs map[string]bool
	rev       int64
}
type prunedTurnImage struct {
	gen           int64
	rev           int64
	prunedDigests map[string]bool
}
type resultSummary struct {
	reply            turnresult.Reply
	sourceGeneration int64
	summaryRevision  int64
}
type resultUploadKey struct{ machine, owner, id string }
type resultUpload struct {
	content turnresult.Content
	expires time.Time
}

func (s *Store) PutTurnImage(_ context.Context, item store.TurnImage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	remoteGen := s.genFloor[item.Ref]
	owner := ""
	sessCWD := ""
	hasSess := false
	sessGen := int64(0)
	if sess, ok := s.sessions[item.Ref]; ok {
		owner, sessCWD, hasSess, sessGen = sess.Owner, sess.CWD, true, sess.SourceGeneration
		if sess.SourceGeneration > remoteGen {
			remoteGen = sess.SourceGeneration
		}
	}
	key := resultImageKey{item.Ref, item.Asset.ID}
	old, hasOld := s.resultImages[key]
	if hasOld && old.SourceGeneration > remoteGen {
		remoteGen = old.SourceGeneration
	}
	for sk, staged := range s.resultImageStaged {
		if sk.ref == item.Ref && sk.id == item.Asset.ID && staged.SourceGeneration > remoteGen {
			remoteGen = staged.SourceGeneration
		}
	}
	for sk, sum := range s.resultSummaries {
		if sk.ref == item.Ref && sum.sourceGeneration > remoteGen {
			remoteGen = sum.sourceGeneration
		}
	}
	if item.SourceGeneration < remoteGen {
		return &store.StaleGenerationError{CurrentGeneration: remoteGen, Owner: owner, OwnerKnown: hasSess}
	}
	if hasSess && owner != "" && item.SourceGeneration <= sessGen {
		return &store.StaleGenerationError{CurrentGeneration: remoteGen, Owner: owner, OwnerKnown: true}
	}
	origSummaryRev := item.SummaryRevision
	tombstoneAuthorized := false
	zeroRevChecked := false
	zeroRevMatched := false
	zeroRevTurn := ""
	var zeroRevRev int64
	lookupZeroRevSummary := func() (bool, string, int64) {
		if zeroRevChecked {
			return zeroRevMatched, zeroRevTurn, zeroRevRev
		}
		zeroRevChecked = true
		if origSummaryRev != 0 || len(item.Data) == 0 {
			return false, "", 0
		}
		dg := turnresult.Digest(item.Data)
		matched := false
		bestTurn := ""
		var bestRev int64
		checkAuth := func(tid string) {
			curSum, ok := s.resultSummaries[resultImageKey{item.Ref, tid}]
			if !ok || curSum.sourceGeneration != item.SourceGeneration {
				return
			}
			for _, a := range curSum.reply.Images {
				if a.ID == item.Asset.ID && a.Status == "ready" && a.Version == dg {
					if !matched || curSum.summaryRevision > bestRev || (curSum.summaryRevision == bestRev && tid > bestTurn) {
						matched, bestTurn, bestRev = true, tid, curSum.summaryRevision
					}
					return
				}
			}
		}
		if item.TurnID != "" {
			checkAuth(item.TurnID)
		} else {
			for tid := range s.resultSummaryTurnsByAsset[resultImageKey{item.Ref, item.Asset.ID}] {
				checkAuth(tid)
			}
		}
		if matched {
			zeroRevMatched = true
			zeroRevTurn = bestTurn
			zeroRevRev = bestRev
			return true, bestTurn, bestRev
		}
		return false, "", 0
	}
	if origSummaryRev == 0 && item.TurnID == "" && len(item.Data) > 0 {
		if matched, authTurn, authRev := lookupZeroRevSummary(); matched {
			if authTurn != "" {
				item.TurnID = authTurn
			}
			if authRev > 0 {
				item.SummaryRevision = authRev
			}
		}
	}
	boundCWD := ""
	if item.SourceCWD != "" {
		boundCWD = filepath.Clean(item.SourceCWD)
	}
	cleanSessCWD := ""
	if hasSess && sessCWD != "" {
		cleanSessCWD = filepath.Clean(sessCWD)
	}
	blockedByTurnSum := false
	if item.TurnID != "" && origSummaryRev == 0 {
		if curSum, ok := s.resultSummaries[resultImageKey{item.Ref, item.TurnID}]; ok && curSum.sourceGeneration == item.SourceGeneration && curSum.summaryRevision > 0 {
			blockedByTurnSum = true
		}
	}
	if item.TurnID != "" && item.SummaryRevision > 0 && origSummaryRev > 0 {
		if hasOld && old.SourceGeneration == item.SourceGeneration && old.TurnID == item.TurnID && old.SummaryRevision > item.SummaryRevision {
			return &store.StaleSummaryRevisionError{CurrentRevision: old.SummaryRevision}
		}
		if curSum, ok := s.resultSummaries[resultImageKey{item.Ref, item.TurnID}]; ok && curSum.sourceGeneration == item.SourceGeneration && curSum.summaryRevision > item.SummaryRevision {
			return &store.StaleSummaryRevisionError{CurrentRevision: curSum.summaryRevision}
		}
	} else if origSummaryRev == 0 && item.SummaryRevision == 0 {
		blockedByExisting := hasOld && old.SourceGeneration == item.SourceGeneration && old.SummaryRevision > 0
		if blockedByExisting || blockedByTurnSum {
			matched, authTurn, authRev := lookupZeroRevSummary()
			if matched && authRev > 0 {
				item.SummaryRevision = authRev
				if item.TurnID == "" && authTurn != "" {
					item.TurnID = authTurn
				}
			} else if matched && blockedByExisting && authTurn != "" && old.TurnID == "" {
				if item.TurnID == "" {
					item.TurnID = authTurn
				}
			} else if matched && blockedByExisting && authTurn != "" && old.TurnID != "" && authTurn != old.TurnID {
				s.parkTurnImageCandidateLocked(item.Ref, authTurn, item.Asset.ID, item, boundCWD, cleanSessCWD)
				return nil
			} else if blockedByExisting && !blockedByTurnSum && item.TurnID != "" && old.TurnID != item.TurnID && len(item.Data) > 0 {
				if entry, ok := s.resultImagePruned[resultImagePruneKey{item.Ref, item.TurnID, item.Asset.ID}]; ok && (entry.gen > item.SourceGeneration || (entry.gen == item.SourceGeneration && entry.rev > 0)) {
					return nil
				}
				s.parkTurnImageCandidateLocked(item.Ref, item.TurnID, item.Asset.ID, item, boundCWD, cleanSessCWD)
				return nil
			} else {
				return nil
			}
		}
	}
	prunedGen := int64(-1)
	prunedRev := int64(0)
	if item.TurnID != "" {
		if entry, ok := s.resultImagePruned[resultImagePruneKey{item.Ref, item.TurnID, item.Asset.ID}]; ok {
			prunedGen = entry.gen
			if entry.gen == item.SourceGeneration {
				prunedRev = entry.rev
			}
		}
	} else {
		for pk, entry := range s.resultImagePruned {
			if pk.ref == item.Ref && pk.id == item.Asset.ID && entry.gen >= prunedGen {
				if entry.gen > prunedGen {
					prunedGen = entry.gen
				}
				if entry.gen == item.SourceGeneration && entry.rev > prunedRev {
					prunedRev = entry.rev
				}
			}
		}
	}
	if prunedGen >= item.SourceGeneration {
		if origSummaryRev > 0 && item.SummaryRevision > 0 && prunedGen == item.SourceGeneration && prunedRev >= item.SummaryRevision {
			return &store.StaleSummaryRevisionError{CurrentRevision: prunedRev}
		}
		if prunedGen == item.SourceGeneration && len(item.Data) > 0 {
			digest := turnresult.Digest(item.Data)
			authorized := false
			if origSummaryRev == 0 {
				matched, authTurn, authRev := lookupZeroRevSummary()
				authorized = matched
				if authorized {
					if item.SummaryRevision == 0 && authRev > 0 {
						item.SummaryRevision = authRev
					}
					if item.TurnID == "" && authTurn != "" {
						item.TurnID = authTurn
					}
				}
			} else {
				authTurn := ""
				var authRev int64
				checkSummary := func(turnID string) {
					sum, ok := s.resultSummaries[resultImageKey{item.Ref, turnID}]
					if !ok || sum.sourceGeneration != item.SourceGeneration {
						return
					}
					for _, a := range sum.reply.Images {
						if a.ID == item.Asset.ID && a.Status == "ready" && a.Version == digest {
							if !authorized || sum.summaryRevision > authRev || (sum.summaryRevision == authRev && turnID > authTurn) {
								authorized, authTurn, authRev = true, turnID, sum.summaryRevision
							}
							return
						}
					}
				}
				if item.TurnID != "" {
					checkSummary(item.TurnID)
				} else {
					for sumTurn := range s.resultSummaryTurnsByAsset[resultImageKey{item.Ref, item.Asset.ID}] {
						checkSummary(sumTurn)
					}
				}
				if authorized && item.TurnID == "" && authTurn != "" {
					item.TurnID = authTurn
					item.SummaryRevision = authRev
					tombstoneAuthorized = true
				}
			}
			if !authorized {
				if item.TurnID != "" {
					pk := resultImagePruneKey{item.Ref, item.TurnID, item.Asset.ID}
					if entry, ok := s.resultImagePruned[pk]; ok && entry.gen == item.SourceGeneration {
						s.storeCandidateLocked(pk, item.SourceGeneration, item, boundCWD, cleanSessCWD)
					}
				} else {
					parked := item
					parked.SummaryRevision = 0
					for pk, entry := range s.resultImagePruned {
						if pk.ref == item.Ref && pk.id == item.Asset.ID && entry.gen == item.SourceGeneration {
							s.storeCandidateLocked(pk, item.SourceGeneration, parked, boundCWD, cleanSessCWD)
						}
					}
				}
				return nil
			}
		} else {
			return nil
		}
	}
	existingBoundCWD := s.resultImageBoundCWD[key]
	existingValidChecked := false
	hasExistingValidBlob := false
	checkExistingValidBlob := func() bool {
		if existingValidChecked {
			return hasExistingValidBlob
		}
		existingValidChecked = true
		if !hasOld || len(old.Data) == 0 {
			return false
		}
		if _, validErr := turnresult.ImageType(old.Data); validErr == nil {
			hasExistingValidBlob = true
		}
		return hasExistingValidBlob
	}
	checkActiveSlot := func() bool {
		if !hasOld {
			return false
		}
		if len(old.Data) == 0 {
			return existingBoundCWD != ""
		}
		return checkExistingValidBlob()
	}
	if len(item.Data) > 0 {
		shouldStage := false
		if boundCWD != "" && cleanSessCWD != "" && boundCWD != cleanSessCWD {
			if item.SourceGeneration > sessGen {
				shouldStage = true
			} else if hasOld && existingBoundCWD != boundCWD {
				shouldStage = checkActiveSlot()
			}
		}
		if shouldStage {
			sk := resultImageStageKey{item.Ref, item.Asset.ID, boundCWD}
			if prev, ok := s.resultImageStaged[sk]; ok {
				if item.SourceGeneration < prev.SourceGeneration {
					return nil
				}
				if item.SourceGeneration == prev.SourceGeneration {
					if item.SummaryRevision == 0 && prev.SummaryRevision > 0 {
						matched, authTurn, authRev := lookupZeroRevSummary()
						if matched && authRev > 0 {
							item.SummaryRevision = authRev
							if item.TurnID == "" && authTurn != "" {
								item.TurnID = authTurn
							}
						} else if matched && authTurn != "" && prev.TurnID == "" {
							if item.TurnID == "" {
								item.TurnID = authTurn
							}
						} else if matched && authTurn != "" && prev.TurnID != "" && authTurn != prev.TurnID {
							s.parkTurnImageCandidateLocked(item.Ref, authTurn, item.Asset.ID, item, boundCWD, cleanSessCWD)
							return nil
						} else if !blockedByTurnSum && item.TurnID != "" && prev.TurnID != item.TurnID && !(prunedGen == item.SourceGeneration && prunedRev > 0) {
							s.parkTurnImageCandidateLocked(item.Ref, item.TurnID, item.Asset.ID, item, boundCWD, cleanSessCWD)
							return nil
						} else {
							return nil
						}
					}
					sameTurn := item.TurnID == prev.TurnID
					if origSummaryRev == 0 && !sameTurn && prev.TurnID != "" && item.TurnID != "" &&
						(item.SummaryRevision < prev.SummaryRevision || (prev.SummaryRevision > 0 && item.SummaryRevision == prev.SummaryRevision && item.TurnID < prev.TurnID)) {
						if zeroRevMatched {
							s.parkTurnImageCandidateLocked(item.Ref, item.TurnID, item.Asset.ID, item, boundCWD, cleanSessCWD)
						}
						return nil
					}
					if item.SummaryRevision < prev.SummaryRevision {
						if origSummaryRev == 0 {
							if !(prev.TurnID == "" && item.TurnID != "" && zeroRevMatched) {
								return nil
							}
						} else if tombstoneAuthorized {
							if sameTurn {
								return nil
							}
							if item.SummaryRevision == 0 && prev.TurnID != "" {
								s.parkTurnImageCandidateLocked(item.Ref, item.TurnID, item.Asset.ID, item, boundCWD, cleanSessCWD)
								return nil
							}
						} else if item.SummaryRevision > 0 {
							if sameTurn || item.TurnID == "" {
								return &store.StaleSummaryRevisionError{CurrentRevision: prev.SummaryRevision}
							}
						} else {
							return nil
						}
					}
					if item.TurnID == "" && (len(prev.Data) == 0 || turnresult.Digest(prev.Data) == turnresult.Digest(item.Data)) {
						item.TurnID = prev.TurnID
						if prev.TurnID != "" {
							item.SummaryRevision = prev.SummaryRevision
						}
					}
				}
				if prev.SourceGeneration <= item.SourceGeneration && len(prev.Data) > 0 {
					s.parkDisplacedTurnImageLocked(item.Ref, item.TurnID, prev, item.Asset.ID, turnresult.Digest(item.Data), boundCWD, cleanSessCWD)
				}
			}
			s.resultImageStaged[sk] = item
			return nil
		}
		if hasOld && item.SourceGeneration == old.SourceGeneration {
			sameTurn := item.TurnID == old.TurnID
			if origSummaryRev == 0 && !sameTurn && old.TurnID != "" && item.TurnID != "" &&
				(item.SummaryRevision < old.SummaryRevision || (old.SummaryRevision > 0 && item.SummaryRevision == old.SummaryRevision && item.TurnID < old.TurnID)) {
				if zeroRevMatched {
					s.parkTurnImageCandidateLocked(item.Ref, item.TurnID, item.Asset.ID, item, boundCWD, cleanSessCWD)
				}
				return nil
			}
			if item.SummaryRevision < old.SummaryRevision {
				if origSummaryRev == 0 {
					if !(old.TurnID == "" && item.TurnID != "" && zeroRevMatched) {
						return nil
					}
				} else if tombstoneAuthorized {
					if sameTurn {
						return nil
					}
					if item.SummaryRevision == 0 && old.TurnID != "" {
						s.parkTurnImageCandidateLocked(item.Ref, item.TurnID, item.Asset.ID, item, boundCWD, cleanSessCWD)
						return nil
					}
				} else if item.SummaryRevision > 0 {
					if sameTurn || item.TurnID == "" {
						return &store.StaleSummaryRevisionError{CurrentRevision: old.SummaryRevision}
					}
				} else {
					return nil
				}
			}
			if item.TurnID == "" && (len(old.Data) == 0 || turnresult.Digest(old.Data) == turnresult.Digest(item.Data)) {
				item.TurnID = old.TurnID
				if old.TurnID != "" {
					item.SummaryRevision = old.SummaryRevision
				}
			}
		}
		if hasOld && old.SourceGeneration <= item.SourceGeneration && len(old.Data) > 0 {
			s.parkDisplacedTurnImageLocked(item.Ref, item.TurnID, old, item.Asset.ID, turnresult.Digest(item.Data), existingBoundCWD, cleanSessCWD)
		}
		if boundCWD != "" {
			s.resultImageBoundCWD[key] = boundCWD
			sk := resultImageStageKey{item.Ref, item.Asset.ID, boundCWD}
			if prev, ok := s.resultImageStaged[sk]; ok && (prev.SourceGeneration < item.SourceGeneration ||
				(prev.SourceGeneration == item.SourceGeneration && (item.SummaryRevision == 0 || prev.SummaryRevision <= item.SummaryRevision || (item.TurnID != "" && prev.TurnID != item.TurnID)))) {
				if len(prev.Data) > 0 {
					s.parkDisplacedTurnImageLocked(item.Ref, item.TurnID, prev, item.Asset.ID, turnresult.Digest(item.Data), boundCWD, cleanSessCWD)
				}
				delete(s.resultImageStaged, sk)
			}
		} else if hasOld && item.SourceGeneration == old.SourceGeneration && len(old.Data) > 0 && turnresult.Digest(old.Data) == turnresult.Digest(item.Data) && existingBoundCWD != "" {
			// Retrying the exact same bytes at the same generation without SourceCWD preserves the existing CWD binding.
		} else {
			delete(s.resultImageBoundCWD, key)
		}
		s.resultImages[key] = item
		return nil
	}
	if boundCWD != "" && cleanSessCWD != "" && boundCWD != cleanSessCWD && hasOld && existingBoundCWD != boundCWD && checkActiveSlot() {
		return nil
	}
	if hasOld {
		if checkExistingValidBlob() {
			// Preserve already-stored valid ready bytes (leaving
			// old.SourceGeneration unchanged so a subsequent higher-gen
			// WriteBatch replacing the event with different content can
			// identify and downgrade this stale attachment).
			if item.SourceGeneration == old.SourceGeneration && item.TurnID != "" && old.TurnID == "" {
				old.TurnID = item.TurnID
				s.resultImages[key] = old
			}
			return nil
		}
		if item.SourceGeneration == old.SourceGeneration && item.TurnID == "" {
			item.TurnID = old.TurnID
		}
	}
	if boundCWD != "" {
		s.resultImageBoundCWD[key] = boundCWD
	} else if hasOld && item.SourceGeneration == old.SourceGeneration && existingBoundCWD != "" {
		// Preserve existing same-gen CWD binding (such as a dirB missing
		// tombstone) when a legacy missing retry omits SourceCWD.
	} else {
		delete(s.resultImageBoundCWD, key)
	}
	s.resultImages[key] = item
	return nil
}

func (s *Store) GetTurnImage(_ context.Context, ref store.Ref, id string) (store.TurnImage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.isOwnedLocked(ref) {
		return store.TurnImage{}, turnresult.ErrNotFound
	}
	item, ok := s.resultImages[resultImageKey{ref, id}]
	if !ok {
		return item, turnresult.ErrNotFound
	}
	return item, nil
}

func (s *Store) PutTurnSummary(ctx context.Context, ref store.Ref, turn string, reply turnresult.Reply) error {
	return s.PutTurnSummaryAt(ctx, ref, turn, reply, 0)
}

func (s *Store) PutTurnSummaryAt(_ context.Context, ref store.Ref, turn string, reply turnresult.Reply, sourceGeneration int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	remoteGen := s.genFloor[ref]
	owner := ""
	sessCWD := ""
	hasSess := false
	sessGen := int64(0)
	if sess, ok := s.sessions[ref]; ok {
		owner, sessCWD, hasSess, sessGen = sess.Owner, sess.CWD, true, sess.SourceGeneration
		if sess.SourceGeneration > remoteGen {
			remoteGen = sess.SourceGeneration
		}
	}
	key := resultImageKey{ref, turn}
	if old, ok := s.resultSummaries[key]; ok && old.sourceGeneration > remoteGen {
		remoteGen = old.sourceGeneration
	}
	if sourceGeneration < remoteGen {
		return &store.StaleGenerationError{CurrentGeneration: remoteGen, Owner: owner, OwnerKnown: hasSess}
	}
	if hasSess && owner != "" && sourceGeneration <= sessGen {
		return &store.StaleGenerationError{CurrentGeneration: remoteGen, Owner: owner, OwnerKnown: true}
	}
	old, hadOld := s.resultSummaries[key]
	summaryRev := reply.Revision
	reply.Revision = 0
	if hadOld && old.sourceGeneration == sourceGeneration && old.summaryRevision > 0 && summaryRev < old.summaryRevision {
		return &store.StaleSummaryRevisionError{CurrentRevision: old.summaryRevision}
	}
	if hadOld && sourceGeneration >= old.sourceGeneration {
		reply = store.MergeSummaryImages(old.reply, reply, func(id string) bool {
			img, ok := s.resultImages[resultImageKey{ref, id}]
			if !ok || img.Asset.Status != "ready" || len(img.Data) == 0 {
				return false
			}
			_, err := turnresult.ImageType(img.Data)
			return err == nil
		})
		reply.Revision = 0
	}
	nextRev := summaryRev
	if hadOld && sourceGeneration == old.sourceGeneration && old.summaryRevision > nextRev {
		nextRev = old.summaryRevision
	}
	s.setResultSummaryLocked(ref, turn, resultSummary{reply: reply, sourceGeneration: sourceGeneration, summaryRevision: nextRev})
	finalByID := make(map[string]turnresult.Asset, len(reply.Images))
	for _, img := range reply.Images {
		if img.ID != "" {
			if prev, seen := finalByID[img.ID]; !seen || (prev.Status != "ready" && img.Status == "ready") {
				finalByID[img.ID] = img
			}
		}
	}
	cleanSessCWD := ""
	if hasSess && sessCWD != "" {
		cleanSessCWD = filepath.Clean(sessCWD)
	}
	// Drop strictly older-generation tombstones/candidates now that this turn
	// summary has advanced past them. Keep same-generation tombstones active so
	// late same-gen replays of older pruned versions cannot overwrite a newly
	// restored version, and never discard parked candidates on missing/empty
	// summaries so a delayed missing summary cannot drop a newer candidate.
	if sourceGeneration > 0 {
		for pk, entry := range s.resultImagePruned {
			if pk.ref == ref && pk.turnID == turn && entry.gen < sourceGeneration {
				if _, present := finalByID[pk.id]; present {
					delete(s.resultImagePruned, pk)
				}
			}
		}
		for pk, byGen := range s.resultImageCandidates {
			if pk.ref == ref && pk.turnID == turn {
				for g, cands := range byGen {
					if g < sourceGeneration {
						for dg := range cands {
							if !s.anyTurnSummaryReferencesReadyDigestLocked(ref, pk.id, dg) {
								delete(cands, dg)
							}
						}
						if len(cands) == 0 {
							delete(byGen, g)
						}
					}
				}
				if len(byGen) == 0 {
					delete(s.resultImageCandidates, pk)
				}
			}
		}
	}
	for id, img := range finalByID {
		if img.Status != "ready" {
			continue
		}
		if img.Version != "" {
			ik := resultImageKey{ref, id}
			if cur, ok := s.resultImages[ik]; ok && cur.TurnID == "" && cur.SourceGeneration == sourceGeneration && len(cur.Data) > 0 && turnresult.Digest(cur.Data) == img.Version {
				cur.TurnID = turn
				cur.SummaryRevision = summaryRev
				s.resultImages[ik] = cur
			}
			for sk, staged := range s.resultImageStaged {
				if sk.ref == ref && sk.id == id && staged.TurnID == "" && staged.SourceGeneration == sourceGeneration && len(staged.Data) > 0 && turnresult.Digest(staged.Data) == img.Version {
					staged.TurnID = turn
					staged.SummaryRevision = summaryRev
					s.resultImageStaged[sk] = staged
				}
			}
			// Claim any unattributed (turn_id=="") candidate matching this turn's
			// ready summary digest so it promotes cleanly and no longer looks
			// unattributed to other turns' removal checks (adopting this turn's
			// summary_revision rather than any unattributed revision).
			emptyPK := resultImagePruneKey{ref, "", id}
			if emptyCands := s.resultImageCandidates[emptyPK][sourceGeneration]; len(emptyCands) > 0 {
				if cand, exists := emptyCands[img.Version]; exists {
					claimed := cand.item
					claimed.TurnID = turn
					claimed.SourceGeneration = sourceGeneration
					claimed.SummaryRevision = summaryRev
					pkTarget := resultImagePruneKey{ref, turn, id}
					s.storeCandidateLocked(pkTarget, sourceGeneration, claimed, cand.boundCWD, cleanSessCWD)
					for extraCWD := range cand.boundCWDs {
						if extraCWD != "" && extraCWD != cand.boundCWD {
							s.storeCandidateLocked(pkTarget, sourceGeneration, claimed, extraCWD, cleanSessCWD)
						}
					}
					delete(emptyCands, img.Version)
					if len(emptyCands) == 0 {
						delete(s.resultImageCandidates[emptyPK], sourceGeneration)
						if len(s.resultImageCandidates[emptyPK]) == 0 {
							delete(s.resultImageCandidates, emptyPK)
						}
					}
				}
			}
		}
		pk := resultImagePruneKey{ref, turn, id}
		cands := s.resultImageCandidates[pk][sourceGeneration]
		if len(cands) == 0 {
			continue
		}
		var chosen *prunedTurnImageCandidate
		var chosenDigest string
		if img.Version != "" {
			if cand, ok := cands[img.Version]; ok {
				chosen = &cand
				chosenDigest = img.Version
			}
		} else if len(cands) == 1 {
			for d, cand := range cands {
				c := cand
				chosen = &c
				chosenDigest = d
				break
			}
		}
		if chosen == nil || len(chosen.item.Data) == 0 {
			continue
		}
		if _, verr := turnresult.ImageType(chosen.item.Data); verr != nil {
			continue
		}
		restored := chosen.item
		restored.TurnID = turn
		restored.SourceGeneration = sourceGeneration
		restored.SummaryRevision = max(chosen.rev, summaryRev)
		allCWDs := make([]string, 0, len(chosen.boundCWDs)+1)
		for d := range chosen.boundCWDs {
			if d != "" {
				allCWDs = append(allCWDs, d)
			}
		}
		if chosen.boundCWD != "" && !slices.Contains(allCWDs, chosen.boundCWD) {
			allCWDs = append(allCWDs, chosen.boundCWD)
		}
		slices.Sort(allCWDs)
		effectiveBoundCWD := chosen.boundCWD
		if cleanSessCWD != "" && slices.Contains(allCWDs, cleanSessCWD) {
			effectiveBoundCWD = cleanSessCWD
		} else if effectiveBoundCWD == "" && len(allCWDs) > 0 {
			effectiveBoundCWD = allCWDs[0]
		}
		ik := resultImageKey{ref, id}
		prev, hasPrev := s.resultImages[ik]
		existingBoundCWD := s.resultImageBoundCWD[ik]
		shouldStage := false
		if effectiveBoundCWD != "" && cleanSessCWD != "" && effectiveBoundCWD != cleanSessCWD {
			if sourceGeneration > sessGen {
				shouldStage = true
			} else if hasPrev && existingBoundCWD != effectiveBoundCWD {
				if len(prev.Data) == 0 {
					shouldStage = existingBoundCWD != ""
				} else if _, verr := turnresult.ImageType(prev.Data); verr == nil {
					shouldStage = true
				}
			}
		}
		stageCandidate := func(targetCWD string) bool {
			sk := resultImageStageKey{ref, id, targetCWD}
			prevStaged, ok := s.resultImageStaged[sk]
			if !ok || sourceGeneration > prevStaged.SourceGeneration ||
				(sourceGeneration == prevStaged.SourceGeneration && (restored.SummaryRevision >= prevStaged.SummaryRevision ||
					(restored.TurnID != "" && prevStaged.TurnID == "") ||
					(restored.TurnID != "" && restored.TurnID != prevStaged.TurnID && restored.SummaryRevision > 0))) {
				if ok && prevStaged.SourceGeneration <= sourceGeneration && len(prevStaged.Data) > 0 {
					s.parkDisplacedTurnImageLocked(ref, turn, prevStaged, id, chosenDigest, targetCWD, cleanSessCWD)
				}
				s.resultImageStaged[sk] = restored
				return true
			}
			return false
		}
		promoted := false
		if shouldStage {
			promoted = stageCandidate(effectiveBoundCWD)
		} else if !hasPrev || sourceGeneration > prev.SourceGeneration ||
			(sourceGeneration == prev.SourceGeneration && (restored.SummaryRevision >= prev.SummaryRevision ||
				(restored.TurnID != "" && prev.TurnID == "") ||
				(restored.TurnID != "" && restored.TurnID != prev.TurnID && restored.SummaryRevision > 0))) {
			if hasPrev && prev.SourceGeneration <= sourceGeneration && len(prev.Data) > 0 {
				s.parkDisplacedTurnImageLocked(ref, turn, prev, id, chosenDigest, existingBoundCWD, cleanSessCWD)
			}
			if effectiveBoundCWD != "" {
				s.resultImageBoundCWD[ik] = effectiveBoundCWD
				sk := resultImageStageKey{ref, id, effectiveBoundCWD}
				if prevStaged, ok := s.resultImageStaged[sk]; ok && (prevStaged.SourceGeneration < sourceGeneration ||
					(prevStaged.SourceGeneration == sourceGeneration && (restored.SummaryRevision == 0 || prevStaged.SummaryRevision <= restored.SummaryRevision ||
						(restored.TurnID != "" && prevStaged.TurnID != restored.TurnID)))) {
					if len(prevStaged.Data) > 0 {
						s.parkDisplacedTurnImageLocked(ref, turn, prevStaged, id, chosenDigest, effectiveBoundCWD, cleanSessCWD)
					}
					delete(s.resultImageStaged, sk)
				}
			} else if hasPrev && sourceGeneration == prev.SourceGeneration && len(prev.Data) > 0 && turnresult.Digest(prev.Data) == chosenDigest && existingBoundCWD != "" {
			} else {
				delete(s.resultImageBoundCWD, ik)
			}
			s.resultImages[ik] = restored
			promoted = true
		}
		for _, otherCWD := range allCWDs {
			if otherCWD != "" && otherCWD != effectiveBoundCWD {
				stageCandidate(otherCWD)
			}
		}
		if promoted {
			delete(cands, chosenDigest)
			if len(cands) == 0 {
				delete(s.resultImageCandidates[pk], sourceGeneration)
				if len(s.resultImageCandidates[pk]) == 0 {
					delete(s.resultImageCandidates, pk)
				}
			}
		}
	}
	for id, img := range finalByID {
		if img.Status != "ready" || img.Version == "" {
			continue
		}
		pk := resultImagePruneKey{ref, turn, id}
		if entry, ok := s.resultImagePruned[pk]; !ok || entry.gen != sourceGeneration {
			continue
		}
		ik := resultImageKey{ref, id}
		if cur, ok := s.resultImages[ik]; ok && cur.TurnID == turn && cur.SourceGeneration <= sourceGeneration && len(cur.Data) > 0 && turnresult.Digest(cur.Data) != img.Version {
			if cur.SourceGeneration < sourceGeneration || summaryRev == 0 || cur.SummaryRevision <= summaryRev {
				s.parkDisplacedTurnImageLocked(ref, turn, cur, id, img.Version, s.resultImageBoundCWD[ik], cleanSessCWD)
				delete(s.resultImages, ik)
				delete(s.resultImageBoundCWD, ik)
			}
		}
	}
	if hadOld && len(old.reply.Images) > 0 {
		for _, prev := range old.reply.Images {
			if prev.ID == "" || prev.Status != "ready" || prev.Version == "" {
				continue
			}
			cur, ok := finalByID[prev.ID]
			if !ok || (cur.Status == "ready" && (cur.Version == "" || cur.Version == prev.Version)) {
				continue
			}
			s.retireTurnCandidatesLocked(ref, turn, prev.ID, sourceGeneration, summaryRev, map[string]bool{prev.Version: true}, false, cleanSessCWD)
			pk := resultImagePruneKey{ref, turn, prev.ID}
			if entry, ok := s.resultImagePruned[pk]; ok && entry.gen >= sourceGeneration {
				if entry.gen == sourceGeneration {
					if entry.prunedDigests == nil {
						entry.prunedDigests = map[string]bool{}
					}
					entry.prunedDigests[prev.Version] = true
					s.resultImagePruned[pk] = entry
				}
			} else {
				s.resultImagePruned[pk] = prunedTurnImage{
					gen:           sourceGeneration,
					prunedDigests: map[string]bool{prev.Version: true},
				}
			}
		}
	}
	if hadOld && len(old.reply.Images) > 0 && len(reply.Images) < turnresult.MaxAssets {
		var removedIDs []string
		seenRemoved := map[string]struct{}{}
		for _, prev := range old.reply.Images {
			if prev.ID == "" {
				continue
			}
			if _, ok := finalByID[prev.ID]; ok {
				continue
			}
			if _, dup := seenRemoved[prev.ID]; dup {
				continue
			}
			seenRemoved[prev.ID] = struct{}{}
			removedIDs = append(removedIDs, prev.ID)
		}
		if len(removedIDs) > 0 {
			referenced := map[string]struct{}{}
			for i := range s.events {
				if s.events[i].ref != ref {
					continue
				}
				for _, p := range s.events[i].event.Parts {
					if p.Type == "image" && p.AttachmentID != "" {
						referenced[p.AttachmentID] = struct{}{}
					}
				}
			}
			for _, id := range removedIDs {
				if _, inEvents := referenced[id]; inEvents {
					continue
				}
				survivorTurn := ""
				survivorVersion := ""
				var survivorGen, survivorRev int64
				for otherTurn := range s.resultSummaryTurnsByAsset[resultImageKey{ref, id}] {
					if otherTurn == turn {
						continue
					}
					otherSum, ok := s.resultSummaries[resultImageKey{ref, otherTurn}]
					if !ok {
						continue
					}
					hasReady := false
					otherVer := ""
					for _, a := range otherSum.reply.Images {
						if a.ID == id && a.Status == "ready" {
							hasReady = true
							otherVer = a.Version
							break
						}
					}
					if !hasReady {
						continue
					}
					if survivorTurn == "" ||
						otherSum.sourceGeneration > survivorGen ||
						(otherSum.sourceGeneration == survivorGen && otherSum.summaryRevision > survivorRev) ||
						(otherSum.sourceGeneration == survivorGen && otherSum.summaryRevision == survivorRev && otherTurn > survivorTurn) {
						survivorTurn = otherTurn
						survivorVersion = otherVer
						survivorGen = otherSum.sourceGeneration
						survivorRev = otherSum.summaryRevision
					}
				}
				if survivorTurn != "" {
					handoffDigests := map[string]bool{}
					handoffExistingVersions := map[string]bool{}
					handoffHadUnversionedReady := false
					for _, prev := range old.reply.Images {
						if prev.ID != id {
							continue
						}
						if prev.Version != "" {
							handoffDigests[prev.Version] = true
							handoffExistingVersions[prev.Version] = true
						} else if prev.Status == "ready" {
							handoffHadUnversionedReady = true
						}
					}
					var handoffFutures []struct {
						item     store.TurnImage
						boundCWD string
					}
					transferMaxGen := max(sourceGeneration, survivorGen)
					ik := resultImageKey{ref, id}
					if img, exists := s.resultImages[ik]; exists && (img.TurnID == turn || img.TurnID == "") {
						dg := ""
						if len(img.Data) > 0 {
							dg = turnresult.Digest(img.Data)
							explicitlySuperseded := img.TurnID == turn && img.SourceGeneration == sourceGeneration && summaryRev > 0 && img.SummaryRevision > 0 && img.SummaryRevision <= summaryRev
							isFuture := ((img.TurnID == turn || img.TurnID == "") && img.SourceGeneration > sourceGeneration) ||
								(img.TurnID == turn && img.SourceGeneration == sourceGeneration && summaryRev > 0 && img.SummaryRevision > summaryRev) ||
								(img.TurnID == turn && !explicitlySuperseded && (img.SourceGeneration > old.sourceGeneration || (!handoffHadUnversionedReady && !handoffExistingVersions[dg])))
							if isFuture {
								cp := img
								cp.Data = append([]byte(nil), img.Data...)
								handoffFutures = append(handoffFutures, struct {
									item     store.TurnImage
									boundCWD string
								}{item: cp, boundCWD: s.resultImageBoundCWD[ik]})
							}
						}
						canTransfer := (survivorVersion == "" || len(img.Data) == 0 || dg == survivorVersion)
						if canTransfer && img.SourceGeneration <= transferMaxGen && !(img.TurnID == turn && img.SourceGeneration == sourceGeneration && summaryRev > 0 && img.SummaryRevision > summaryRev) {
							img.TurnID = survivorTurn
							if img.SourceGeneration == survivorGen {
								img.SummaryRevision = survivorRev
							} else {
								img.SummaryRevision = 0
							}
							s.resultImages[ik] = img
						}
					}
					for sk, staged := range s.resultImageStaged {
						if sk.ref == ref && sk.id == id && (staged.TurnID == turn || staged.TurnID == "") {
							dg := ""
							if len(staged.Data) > 0 {
								dg = turnresult.Digest(staged.Data)
								explicitlySuperseded := staged.TurnID == turn && staged.SourceGeneration == sourceGeneration && summaryRev > 0 && staged.SummaryRevision > 0 && staged.SummaryRevision <= summaryRev
								isFuture := ((staged.TurnID == turn || staged.TurnID == "") && staged.SourceGeneration > sourceGeneration) ||
									(staged.TurnID == turn && staged.SourceGeneration == sourceGeneration && summaryRev > 0 && staged.SummaryRevision > summaryRev) ||
									(staged.TurnID == turn && !explicitlySuperseded && (staged.SourceGeneration > old.sourceGeneration || (!handoffHadUnversionedReady && !handoffExistingVersions[dg])))
								if isFuture {
									cp := staged
									cp.Data = append([]byte(nil), staged.Data...)
									handoffFutures = append(handoffFutures, struct {
										item     store.TurnImage
										boundCWD string
									}{item: cp, boundCWD: sk.boundCWD})
								}
							}
							canTransfer := (survivorVersion == "" || len(staged.Data) == 0 || dg == survivorVersion)
							if canTransfer && staged.SourceGeneration <= transferMaxGen && !(staged.TurnID == turn && staged.SourceGeneration == sourceGeneration && summaryRev > 0 && staged.SummaryRevision > summaryRev) {
								staged.TurnID = survivorTurn
								if staged.SourceGeneration == survivorGen {
									staged.SummaryRevision = survivorRev
								} else {
									staged.SummaryRevision = 0
								}
								s.resultImageStaged[sk] = staged
							}
						}
					}
					// Record a prune tombstone for the relinquishing turn so late
					// same-generation replays cannot overwrite the survivor or
					// resurrect the image after the survivor removes it too.
					pk := resultImagePruneKey{ref, turn, id}
					for _, dg := range s.retireTurnCandidatesLocked(ref, turn, id, sourceGeneration, summaryRev, handoffDigests, handoffHadUnversionedReady, cleanSessCWD) {
						handoffDigests[dg] = true
					}
					for _, hf := range handoffFutures {
						if hf.item.SourceGeneration > old.sourceGeneration && len(hf.item.Data) > 0 {
							delete(handoffDigests, turnresult.Digest(hf.item.Data))
						}
					}
					if prev, ok := s.resultImagePruned[pk]; ok && prev.gen >= sourceGeneration {
						if prev.gen == sourceGeneration {
							if prev.prunedDigests == nil {
								prev.prunedDigests = map[string]bool{}
							}
							for d := range handoffDigests {
								prev.prunedDigests[d] = true
							}
							if summaryRev > prev.rev {
								prev.rev = summaryRev
							}
							s.resultImagePruned[pk] = prev
						}
					} else {
						s.resultImagePruned[pk] = prunedTurnImage{gen: sourceGeneration, rev: summaryRev, prunedDigests: handoffDigests}
					}
					for _, hf := range handoffFutures {
						s.parkTurnImageCandidateLocked(ref, turn, id, hf.item, hf.boundCWD, cleanSessCWD)
					}
					continue
				}
				canPruneOwner := func(ownerTurn string, rowGen, rowRev int64) bool {
					if ownerTurn == turn || ownerTurn == "" {
						return true
					}
					prevOwner, ok := s.resultSummaries[resultImageKey{ref, ownerTurn}]
					if !ok {
						return false
					}
					if rowGen > prevOwner.sourceGeneration || (rowGen == prevOwner.sourceGeneration && rowRev > prevOwner.summaryRevision) {
						return false
					}
					for _, a := range prevOwner.reply.Images {
						if a.ID == id && a.Status == "ready" {
							return false
						}
					}
					return true
				}
				prunedDigests := map[string]bool{}
				existingVersions := map[string]bool{}
				existingHadUnversionedReady := false
				for _, prev := range old.reply.Images {
					if prev.ID != id {
						continue
					}
					if prev.Version != "" {
						prunedDigests[prev.Version] = true
						existingVersions[prev.Version] = true
					} else if prev.Status == "ready" {
						existingHadUnversionedReady = true
					}
				}
				for _, dg := range s.retireTurnCandidatesLocked(ref, turn, id, sourceGeneration, summaryRev, existingVersions, existingHadUnversionedReady, cleanSessCWD) {
					prunedDigests[dg] = true
				}
				// Any already-uploaded image at the same generation with a strictly
				// higher summary revision (or displaced other-turn / unattributed
				// in-flight upload before its summary arrives) is parked in
				// candidates so the matching ready summary promotes it cleanly.
				var futureCands []struct {
					turnID   string
					gen      int64
					item     store.TurnImage
					boundCWD string
				}
				ik := resultImageKey{ref, id}
				if img, exists := s.resultImages[ik]; exists && canPruneOwner(img.TurnID, img.SourceGeneration, img.SummaryRevision) && img.SourceGeneration <= sourceGeneration {
					if len(img.Data) > 0 {
						dg := turnresult.Digest(img.Data)
						explicitlySuperseded := img.TurnID == turn && img.SourceGeneration == sourceGeneration && summaryRev > 0 && img.SummaryRevision > 0 && img.SummaryRevision <= summaryRev
						isNewVersionInFlight := (img.TurnID == turn || img.TurnID == "") && !explicitlySuperseded && (img.SourceGeneration > old.sourceGeneration ||
							(!existingHadUnversionedReady && !existingVersions[dg]) ||
							(img.SourceGeneration == sourceGeneration && summaryRev > 0 && img.SummaryRevision > summaryRev))
						if img.TurnID != "" && img.TurnID != turn {
							cp := img
							cp.Data = append([]byte(nil), img.Data...)
							futureCands = append(futureCands, struct {
								turnID   string
								gen      int64
								item     store.TurnImage
								boundCWD string
							}{turnID: img.TurnID, gen: img.SourceGeneration, item: cp, boundCWD: s.resultImageBoundCWD[ik]})
						} else if isNewVersionInFlight {
							cp := img
							cp.Data = append([]byte(nil), img.Data...)
							futureCands = append(futureCands, struct {
								turnID   string
								gen      int64
								item     store.TurnImage
								boundCWD string
							}{turnID: img.TurnID, gen: img.SourceGeneration, item: cp, boundCWD: s.resultImageBoundCWD[ik]})
						} else {
							prunedDigests[dg] = true
						}
					}
					delete(s.resultImages, ik)
					delete(s.resultImageBoundCWD, ik)
				}
				for sk, staged := range s.resultImageStaged {
					if sk.ref == ref && sk.id == id && canPruneOwner(staged.TurnID, staged.SourceGeneration, staged.SummaryRevision) && staged.SourceGeneration <= sourceGeneration {
						if len(staged.Data) > 0 {
							dg := turnresult.Digest(staged.Data)
							explicitlySuperseded := staged.TurnID == turn && staged.SourceGeneration == sourceGeneration && summaryRev > 0 && staged.SummaryRevision > 0 && staged.SummaryRevision <= summaryRev
							isNewVersionInFlight := (staged.TurnID == turn || staged.TurnID == "") && !explicitlySuperseded && (staged.SourceGeneration > old.sourceGeneration ||
								(!existingHadUnversionedReady && !existingVersions[dg]) ||
								(staged.SourceGeneration == sourceGeneration && summaryRev > 0 && staged.SummaryRevision > summaryRev))
							if staged.TurnID != "" && staged.TurnID != turn {
								cp := staged
								cp.Data = append([]byte(nil), staged.Data...)
								futureCands = append(futureCands, struct {
									turnID   string
									gen      int64
									item     store.TurnImage
									boundCWD string
								}{turnID: staged.TurnID, gen: staged.SourceGeneration, item: cp, boundCWD: sk.boundCWD})
							} else if isNewVersionInFlight {
								cp := staged
								cp.Data = append([]byte(nil), staged.Data...)
								futureCands = append(futureCands, struct {
									turnID   string
									gen      int64
									item     store.TurnImage
									boundCWD string
								}{turnID: staged.TurnID, gen: staged.SourceGeneration, item: cp, boundCWD: sk.boundCWD})
							} else {
								prunedDigests[dg] = true
							}
						}
						delete(s.resultImageStaged, sk)
					}
				}
				for _, fc := range futureCands {
					if (fc.turnID == "" || fc.turnID == turn) && fc.gen > old.sourceGeneration && len(fc.item.Data) > 0 {
						delete(prunedDigests, turnresult.Digest(fc.item.Data))
					}
				}
				pk := resultImagePruneKey{ref, turn, id}
				var entry prunedTurnImage
				skipTurnPruned := false
				if prev, ok := s.resultImagePruned[pk]; ok && prev.gen >= sourceGeneration {
					if prev.gen > sourceGeneration {
						skipTurnPruned = true
					} else {
						entry = prev
						if entry.prunedDigests == nil {
							entry.prunedDigests = map[string]bool{}
						}
						for d := range prunedDigests {
							entry.prunedDigests[d] = true
						}
						if summaryRev > entry.rev {
							entry.rev = summaryRev
						}
					}
				} else {
					entry = prunedTurnImage{gen: sourceGeneration, rev: summaryRev, prunedDigests: prunedDigests}
				}
				if !skipTurnPruned {
					s.resultImagePruned[pk] = entry
				}
				for _, fc := range futureCands {
					if fc.turnID == "" {
						s.storeCandidateLocked(resultImagePruneKey{ref, "", id}, fc.gen, fc.item, fc.boundCWD, cleanSessCWD)
					} else {
						s.parkTurnImageCandidateLocked(ref, fc.turnID, id, fc.item, fc.boundCWD, cleanSessCWD)
					}
				}
			}
		}
	}
	return nil
}

func (s *Store) storeCandidateLocked(pk resultImagePruneKey, gen int64, item store.TurnImage, boundCWD, cleanSessCWD string) {
	if len(item.Data) == 0 {
		return
	}
	cp := item
	cp.Data = append([]byte(nil), item.Data...)
	dg := turnresult.Digest(cp.Data)
	if s.resultImageCandidates == nil {
		s.resultImageCandidates = map[resultImagePruneKey]map[int64]map[string]prunedTurnImageCandidate{}
	}
	byGen := s.resultImageCandidates[pk]
	if byGen == nil {
		byGen = map[int64]map[string]prunedTurnImageCandidate{}
		s.resultImageCandidates[pk] = byGen
	}
	cands := byGen[gen]
	if cands == nil {
		cands = map[string]prunedTurnImageCandidate{}
		byGen[gen] = cands
	}
	cand := cands[dg]
	cand.item = cp
	if cp.SummaryRevision > cand.rev {
		cand.rev = cp.SummaryRevision
	}
	if cand.boundCWDs == nil {
		cand.boundCWDs = map[string]bool{}
	}
	if cand.boundCWD != "" {
		cand.boundCWDs[cand.boundCWD] = true
	}
	if boundCWD != "" {
		cand.boundCWDs[boundCWD] = true
	}
	switch {
	case boundCWD != "" && cleanSessCWD != "" && boundCWD == cleanSessCWD:
		cand.boundCWD = boundCWD
	case cand.boundCWD != "" && cleanSessCWD != "" && cand.boundCWD == cleanSessCWD:
	case cand.boundCWD == "" && boundCWD != "":
		cand.boundCWD = boundCWD
	}
	cands[dg] = cand
}

func (s *Store) parkTurnImageCandidateLocked(ref store.Ref, turnID, id string, item store.TurnImage, boundCWD, cleanSessCWD string) {
	if turnID == "" || id == "" || len(item.Data) == 0 {
		return
	}
	pk := resultImagePruneKey{ref, turnID, id}
	entry, has := s.resultImagePruned[pk]
	if !has || item.SourceGeneration > entry.gen {
		s.resultImagePruned[pk] = prunedTurnImage{gen: item.SourceGeneration}
	}
	s.storeCandidateLocked(pk, item.SourceGeneration, item, boundCWD, cleanSessCWD)
}

// Prefer a surviving turn over the one being replaced, then the matching generation.
func (s *Store) readySummaryOwnerLocked(ref store.Ref, id, digest, replacingTurn string, gen int64) (string, int64, int64) {
	bestTurn := ""
	bestOther := false
	bestSameGen := false
	var bestGen, bestRev int64
	for tid := range s.resultSummaryTurnsByAsset[resultImageKey{ref, id}] {
		sum, ok := s.resultSummaries[resultImageKey{ref, tid}]
		if !ok {
			continue
		}
		matched := false
		for _, a := range sum.reply.Images {
			if a.ID == id && a.Status == "ready" && a.Version == digest {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		other := tid != replacingTurn
		sameGen := sum.sourceGeneration == gen
		if bestTurn == "" ||
			(other && !bestOther) ||
			(other == bestOther && (sameGen && !bestSameGen)) ||
			(other == bestOther && sameGen == bestSameGen && (sum.sourceGeneration > bestGen ||
				(sum.sourceGeneration == bestGen && sum.summaryRevision > bestRev) ||
				(sum.sourceGeneration == bestGen && sum.summaryRevision == bestRev && tid > bestTurn))) {
			bestTurn, bestOther, bestSameGen, bestGen, bestRev = tid, other, sameGen, sum.sourceGeneration, sum.summaryRevision
		}
	}
	return bestTurn, bestGen, bestRev
}

func (s *Store) parkDisplacedTurnImageLocked(ref store.Ref, newTurnID string, old store.TurnImage, id, newDigest, oldBoundCWD, cleanSessCWD string) {
	if len(old.Data) == 0 {
		return
	}
	oldDigest := turnresult.Digest(old.Data)
	if old.TurnID != "" && ((newTurnID != "" && old.TurnID != newTurnID) || (newTurnID == "" && oldDigest != newDigest)) {
		s.parkTurnImageCandidateLocked(ref, old.TurnID, id, old, oldBoundCWD, cleanSessCWD)
		return
	}
	if oldDigest == "" || oldDigest == newDigest {
		return
	}
	bestTurn, bestGen, bestRev := s.readySummaryOwnerLocked(ref, id, oldDigest, newTurnID, old.SourceGeneration)
	if bestTurn != "" {
		parked := old
		var parkRev int64
		if bestGen == old.SourceGeneration {
			parkRev = bestRev
		}
		if bestTurn == old.TurnID && old.SummaryRevision > parkRev {
			parkRev = old.SummaryRevision
		}
		parked.SummaryRevision = parkRev
		s.parkTurnImageCandidateLocked(ref, bestTurn, id, parked, oldBoundCWD, cleanSessCWD)
	} else if old.TurnID == "" {
		s.storeCandidateLocked(resultImagePruneKey{ref, "", id}, old.SourceGeneration, old, oldBoundCWD, cleanSessCWD)
	}
}

func (s *Store) retireTurnCandidatesLocked(ref store.Ref, turnID, id string, gen, summaryRev int64, onlyDigests map[string]bool, retireAllZeroRev bool, cleanSessCWD string) []string {
	if turnID == "" || id == "" {
		return nil
	}
	pk := resultImagePruneKey{ref, turnID, id}
	cands := s.resultImageCandidates[pk][gen]
	if len(cands) == 0 {
		return nil
	}
	var retired []string
	for dg, cand := range cands {
		matchZeroRev := cand.rev == 0 && (retireAllZeroRev || onlyDigests[dg])
		matchVersioned := summaryRev > 0 && cand.rev > 0 && cand.rev <= summaryRev
		if !matchZeroRev && !matchVersioned {
			continue
		}
		retired = append(retired, dg)
		// If another turn still references (id, ready, dg), re-home the candidate
		// under that turn before removing it from turnID.
		bestTurn, bestGen, bestRev := s.readySummaryOwnerLocked(ref, id, dg, turnID, gen)
		if bestTurn != "" && bestTurn != turnID {
			parked := cand.item
			parked.SourceGeneration = gen
			if bestGen == gen {
				parked.SummaryRevision = bestRev
			} else {
				parked.SummaryRevision = 0
			}
			s.parkTurnImageCandidateLocked(ref, bestTurn, id, parked, cand.boundCWD, cleanSessCWD)
			for extraCWD := range cand.boundCWDs {
				if extraCWD != "" && extraCWD != cand.boundCWD {
					s.parkTurnImageCandidateLocked(ref, bestTurn, id, parked, extraCWD, cleanSessCWD)
				}
			}
		}
		delete(cands, dg)
	}
	if len(cands) == 0 {
		delete(s.resultImageCandidates[pk], gen)
		if len(s.resultImageCandidates[pk]) == 0 {
			delete(s.resultImageCandidates, pk)
		}
	}
	return retired
}

func (s *Store) anyTurnSummaryReferencesReadyDigestLocked(ref store.Ref, id, digest string) bool {
	if id == "" || digest == "" {
		return false
	}
	for tid := range s.resultSummaryTurnsByAsset[resultImageKey{ref, id}] {
		sum, ok := s.resultSummaries[resultImageKey{ref, tid}]
		if !ok {
			continue
		}
		for _, a := range sum.reply.Images {
			if a.ID == id && a.Status == "ready" && a.Version == digest {
				return true
			}
		}
	}
	return false
}

func (s *Store) IsTurnImageRemoved(_ context.Context, ref store.Ref, turnID, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if turnID == "" || id == "" || s.isOwnedLocked(ref) {
		return false, nil
	}
	sum, ok := s.resultSummaries[resultImageKey{ref, turnID}]
	if !ok {
		return false, nil
	}
	if sum.reply.Review.Summary.Status == "pending" || len(sum.reply.Images) >= turnresult.MaxAssets {
		return false, nil
	}
	for _, img := range sum.reply.Images {
		if img.ID == id {
			return false, nil
		}
	}
	pk := resultImagePruneKey{ref, turnID, id}
	pruned, hasPruned := s.resultImagePruned[pk]
	if !hasPruned {
		return false, nil
	}
	prunedDigests := pruned.prunedDigests
	if pruned.gen < sum.sourceGeneration {
		prunedDigests = nil
	}
	if active, ok := s.resultImages[resultImageKey{ref, id}]; ok && (active.TurnID == turnID || active.TurnID == "") && len(active.Data) > 0 {
		if active.SourceGeneration > sum.sourceGeneration ||
			(active.SourceGeneration == sum.sourceGeneration && (active.SummaryRevision > sum.summaryRevision || (active.SummaryRevision == 0 && !prunedDigests[turnresult.Digest(active.Data)]))) {
			return false, nil
		}
	}
	for sk, staged := range s.resultImageStaged {
		if sk.ref != ref || sk.id != id || (staged.TurnID != turnID && staged.TurnID != "") || len(staged.Data) == 0 {
			continue
		}
		if staged.SourceGeneration > sum.sourceGeneration ||
			(staged.SourceGeneration == sum.sourceGeneration && (staged.SummaryRevision > sum.summaryRevision || (staged.SummaryRevision == 0 && !prunedDigests[turnresult.Digest(staged.Data)]))) {
			return false, nil
		}
	}
	for _, candKey := range []resultImagePruneKey{pk, {ref, "", id}} {
		for g, cands := range s.resultImageCandidates[candKey] {
			if g > sum.sourceGeneration && len(cands) > 0 {
				return false, nil
			}
			if g == sum.sourceGeneration {
				for dg, cand := range cands {
					if cand.rev > sum.summaryRevision || (cand.rev == 0 && !prunedDigests[dg]) {
						return false, nil
					}
				}
			}
		}
	}
	for i := range s.events {
		if s.events[i].ref != ref || s.events[i].event.TurnID != turnID {
			continue
		}
		for _, p := range s.events[i].event.Parts {
			if p.Type == "image" && p.AttachmentID == id {
				return false, nil
			}
		}
	}
	return true, nil
}

func (s *Store) GetTurnImageForTurn(_ context.Context, ref store.Ref, turn, id string) (store.TurnImage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == "" || s.isOwnedLocked(ref) {
		return store.TurnImage{}, turnresult.ErrNotFound
	}
	var sum resultSummary
	var ok bool
	if turn != "" {
		sum, ok = s.resultSummaries[resultImageKey{ref, turn}]
	} else {
		turn, sum, ok = s.latestImageSummaryLocked(ref, id)
	}
	if !ok || turn == "" {
		return store.TurnImage{}, turnresult.ErrNotFound
	}
	var expected turnresult.Asset
	found := false
	for _, a := range sum.reply.Images {
		if a.ID == id && a.Status == "ready" {
			expected = a
			found = true
			break
		}
	}
	if !found {
		return store.TurnImage{}, turnresult.ErrNotFound
	}
	var best store.TurnImage
	hasBest := false
	if expected.Version != "" {
		bestExactTurn := false
		bestExactGen := false
		bestCWD := ""
		for sk, staged := range s.resultImageStaged {
			if sk.ref != ref || sk.id != id || len(staged.Data) == 0 || turnresult.Digest(staged.Data) != expected.Version {
				continue
			}
			exactTurn := staged.TurnID == turn
			exactGen := staged.SourceGeneration == sum.sourceGeneration
			if !hasBest ||
				(exactTurn && !bestExactTurn) ||
				(exactTurn == bestExactTurn && exactGen && !bestExactGen) ||
				(exactTurn == bestExactTurn && exactGen == bestExactGen && (staged.SourceGeneration > best.SourceGeneration ||
					(staged.SourceGeneration == best.SourceGeneration && (staged.SummaryRevision > best.SummaryRevision ||
						(staged.SummaryRevision == best.SummaryRevision && sk.boundCWD < bestCWD))))) {
				best = staged
				bestExactTurn = exactTurn
				bestExactGen = exactGen
				bestCWD = sk.boundCWD
				hasBest = true
			}
		}
		if !hasBest {
			bestCandTurn := ""
			var bestCandGen, bestCandRev int64
			for pk, byGen := range s.resultImageCandidates {
				if pk.ref != ref || pk.id != id {
					continue
				}
				exactTurn := pk.turnID == turn
				for g, cands := range byGen {
					cand, exists := cands[expected.Version]
					if !exists || len(cand.item.Data) == 0 || turnresult.Digest(cand.item.Data) != expected.Version {
						continue
					}
					exactGen := g == sum.sourceGeneration
					if !hasBest ||
						(exactTurn && !bestExactTurn) ||
						(exactTurn == bestExactTurn && exactGen && !bestExactGen) ||
						(exactTurn == bestExactTurn && exactGen == bestExactGen && (g > bestCandGen ||
							(g == bestCandGen && (cand.rev > bestCandRev ||
								(cand.rev == bestCandRev && pk.turnID > bestCandTurn))))) {
						best = cand.item
						bestExactTurn = exactTurn
						bestExactGen = exactGen
						bestCandGen = g
						bestCandRev = cand.rev
						bestCandTurn = pk.turnID
						hasBest = true
					}
				}
			}
		}
	} else {
		var bestGen, bestRev int64
		bestRank := 3
		bestTie := ""
		considerLegacy := func(item store.TurnImage, gen, rev int64, rank int, tie string) {
			if len(item.Data) == 0 {
				return
			}
			if sum.summaryRevision > 0 && gen == sum.sourceGeneration && rev > sum.summaryRevision {
				return
			}
			if !hasBest ||
				gen > bestGen ||
				(gen == bestGen && rev > bestRev) ||
				(gen == bestGen && rev == bestRev && rank < bestRank) ||
				(gen == bestGen && rev == bestRev && rank == bestRank && tie < bestTie) {
				best = item
				bestGen = gen
				bestRev = rev
				bestRank = rank
				bestTie = tie
				hasBest = true
			}
		}
		if active, ok := s.resultImages[resultImageKey{ref, id}]; ok && active.Asset.Status == "ready" && len(active.Data) > 0 && active.TurnID == turn && active.SourceGeneration <= sum.sourceGeneration {
			considerLegacy(active, active.SourceGeneration, active.SummaryRevision, 0, "")
		}
		for sk, staged := range s.resultImageStaged {
			if sk.ref != ref || sk.id != id || staged.TurnID != turn || staged.SourceGeneration > sum.sourceGeneration || len(staged.Data) == 0 {
				continue
			}
			considerLegacy(staged, staged.SourceGeneration, staged.SummaryRevision, 1, sk.boundCWD)
		}
		for g, cands := range s.resultImageCandidates[resultImagePruneKey{ref, turn, id}] {
			if g > sum.sourceGeneration {
				continue
			}
			for dg, cand := range cands {
				considerLegacy(cand.item, g, cand.rev, 2, dg)
			}
		}
		if !hasBest {
			sessGen := int64(-1)
			if sess, ok := s.sessions[ref]; ok {
				sessGen = sess.SourceGeneration
			}
			if active, ok := s.resultImages[resultImageKey{ref, id}]; ok && active.Asset.Status == "ready" && len(active.Data) > 0 &&
				(active.SourceGeneration <= sum.sourceGeneration || active.SourceGeneration <= sessGen) {
				allowed := active.TurnID == turn || active.TurnID == ""
				if !allowed {
					activeDigest := turnresult.Digest(active.Data)
					if ownerSum, hasOwner := s.resultSummaries[resultImageKey{ref, active.TurnID}]; hasOwner {
						for _, a := range ownerSum.reply.Images {
							if a.ID == id && a.Status == "ready" && (a.Version == "" || a.Version == activeDigest) {
								allowed = true
								break
							}
						}
					}
				}
				if allowed {
					best = active
					hasBest = true
				}
			}
		}
	}
	if !hasBest {
		return store.TurnImage{}, turnresult.ErrNotFound
	}
	mime, verr := turnresult.ImageType(best.Data)
	if verr != nil {
		return store.TurnImage{}, turnresult.ErrNotFound
	}
	out := best
	out.Ref = ref
	out.TurnID = turn
	out.Data = append([]byte(nil), best.Data...)
	out.Asset.ID = id
	out.Asset.Status = "ready"
	if expected.Version != "" {
		out.Asset.Version = expected.Version
	} else {
		out.Asset.Version = turnresult.Digest(out.Data)
	}
	out.Asset.Size = int64(len(out.Data))
	if out.Asset.MIME == "" {
		out.Asset.MIME = mime
	}
	if out.Asset.Name == "" {
		out.Asset.Name = expected.Name
	}
	out.SourceGeneration = sum.sourceGeneration
	return out, nil
}

func (s *Store) GetTurnSummary(_ context.Context, ref store.Ref, turn string) (turnresult.Reply, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.isOwnedLocked(ref) {
		return turnresult.Reply{}, turnresult.ErrNotFound
	}
	res, ok := s.resultSummaries[resultImageKey{ref, turn}]
	if !ok {
		return turnresult.Reply{}, turnresult.ErrNotFound
	}
	return res.reply, nil
}

func (s *Store) setResultSummaryLocked(ref store.Ref, turn string, next resultSummary) {
	key := resultImageKey{ref, turn}
	if old, hadOld := s.resultSummaries[key]; hadOld {
		for _, a := range old.reply.Images {
			if a.ID == "" {
				continue
			}
			ak := resultImageKey{ref, a.ID}
			if turns := s.resultSummaryTurnsByAsset[ak]; turns != nil {
				delete(turns, turn)
				if len(turns) == 0 {
					delete(s.resultSummaryTurnsByAsset, ak)
				}
			}
		}
	}
	s.resultSummaries[key] = next
	if s.resultSummaryTurnsByAsset == nil {
		s.resultSummaryTurnsByAsset = map[resultImageKey]map[string]struct{}{}
	}
	for _, a := range next.reply.Images {
		if a.ID == "" {
			continue
		}
		ak := resultImageKey{ref, a.ID}
		turns := s.resultSummaryTurnsByAsset[ak]
		if turns == nil {
			turns = map[string]struct{}{}
			s.resultSummaryTurnsByAsset[ak] = turns
		}
		turns[turn] = struct{}{}
	}
}

func (s *Store) deleteResultSummaryLocked(ref store.Ref, turn string) {
	key := resultImageKey{ref, turn}
	old, hadOld := s.resultSummaries[key]
	if !hadOld {
		return
	}
	for _, a := range old.reply.Images {
		if a.ID == "" {
			continue
		}
		ak := resultImageKey{ref, a.ID}
		if turns := s.resultSummaryTurnsByAsset[ak]; turns != nil {
			delete(turns, turn)
			if len(turns) == 0 {
				delete(s.resultSummaryTurnsByAsset, ak)
			}
		}
	}
	delete(s.resultSummaries, key)
}

func (s *Store) LookupTurnSummaryAsset(_ context.Context, ref store.Ref, assetID string) (turnresult.Asset, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if assetID == "" || s.isOwnedLocked(ref) {
		return turnresult.Asset{}, false, nil
	}
	_, sum, ok := s.latestImageSummaryLocked(ref, assetID)
	if ok {
		for _, a := range sum.reply.Images {
			if a.ID == assetID {
				return a, true, nil
			}
		}
	}
	return turnresult.Asset{}, false, nil
}

func (s *Store) latestImageSummaryLocked(ref store.Ref, id string) (string, resultSummary, bool) {
	var best resultSummary
	var bestTurn string
	found := false
	for turn := range s.resultSummaryTurnsByAsset[resultImageKey{ref, id}] {
		sum, ok := s.resultSummaries[resultImageKey{ref, turn}]
		if !ok || !slices.ContainsFunc(sum.reply.Images, func(a turnresult.Asset) bool { return a.ID == id }) {
			continue
		}
		if !found || sum.sourceGeneration > best.sourceGeneration ||
			(sum.sourceGeneration == best.sourceGeneration && sum.summaryRevision > best.summaryRevision) ||
			(sum.sourceGeneration == best.sourceGeneration && sum.summaryRevision == best.summaryRevision && turn > bestTurn) {
			bestTurn, best, found = turn, sum, true
		}
	}
	return bestTurn, best, found
}

func (s *Store) ListTurnSummaries(_ context.Context, ref store.Ref, turns []string) ([]turnresult.Update, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.isOwnedLocked(ref) {
		return nil, nil
	}
	var out []turnresult.Update
	for k, v := range s.resultSummaries {
		if k.ref == ref && slices.Contains(turns, k.id) {
			out = append(out, turnresult.Update{TurnID: k.id, Result: v.reply})
		}
	}
	slices.SortFunc(out, func(a, b turnresult.Update) int { return strings.Compare(a.TurnID, b.TurnID) })
	return out, nil
}

func (s *Store) PutImageUpload(_ context.Context, machine, owner, id string, content turnresult.Content) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resultUploads[resultUploadKey{machine, owner, id}] = resultUpload{content, time.Now().Add(24 * time.Hour)}
	return nil
}

func (s *Store) GetImageUpload(_ context.Context, machine, owner, id string) (turnresult.Content, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	up, ok := s.resultUploads[resultUploadKey{machine, owner, id}]
	if !ok || time.Now().After(up.expires) {
		return turnresult.Content{}, turnresult.ErrNotFound
	}
	return up.content, nil
}

func (s *Store) FinishForMachine(_ context.Context, machine string, id int64, output, failure string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id < 1 || id > int64(len(s.commands)) {
		return turnresult.ErrNotFound
	}
	c := s.commands[id-1]
	if c.machine != machine || !c.claimed || c.done {
		return turnresult.ErrNotFound
	}
	c.output, c.failure, c.done = output, failure, true
	return nil
}

func (s *Store) hasCandidateUpToGenLocked(ref store.Ref, turnID, id string, maxGen int64) bool {
	for g, cands := range s.resultImageCandidates[resultImagePruneKey{ref, turnID, id}] {
		if g <= maxGen && len(cands) > 0 {
			return true
		}
	}
	return false
}

func (s *Store) ForgetTurnResult(_ context.Context, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id > 0 && id <= int64(len(s.commands)) {
		c := s.commands[id-1]
		c.output, c.failure = "", ""
	}
	return nil
}
