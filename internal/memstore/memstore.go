// Package memstore is a store.Store in memory, for tests that have no Postgres. It
// follows store/postgres in what a caller can see: events are deduplicated by file
// position, cursors are event IDs, and a claimed command is never claimed again.
package memstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/store"
)

type event struct {
	id               int64
	ref              store.Ref
	offset           int64
	index            int
	sourceGeneration int64
	event            engine.Event
}

// position is where an event sits in its session's file.
type position struct {
	ref    store.Ref
	offset int64
	index  int
}

type command struct {
	machine, output, failure string
	payload                  []byte
	claimed, done            bool
}

// workspaceGroup is one server-side workspace, with the machine workspaces
// that belong to it.
type workspaceGroup struct {
	id, name, repo string
	members        []store.WorkspaceRef
}

// Store is safe for concurrent use.
type Store struct {
	mu                        sync.Mutex
	seen                      map[string]time.Time
	sessions                  map[store.Ref]store.Session
	reads                     map[store.Ref]time.Time
	machines                  map[string]store.MachineInfo
	events                    []event
	seenAt                    map[position]bool
	commands                  []*command
	resultImages              map[resultImageKey]store.TurnImage
	resultImageBoundCWD       map[resultImageKey]string
	resultImageStaged         map[resultImageStageKey]store.TurnImage
	resultImagePruned         map[resultImagePruneKey]prunedTurnImage
	resultImageCandidates     map[resultImagePruneKey]map[int64]map[string]prunedTurnImageCandidate
	resultSummaries           map[resultImageKey]resultSummary
	resultSummaryTurnsByAsset map[resultImageKey]map[string]struct{}
	resultUploads             map[resultUploadKey]resultUpload
	requests                  map[string]int64
	genFloor                  map[store.Ref]int64
	flags                     map[string]store.SessionFlags

	groups   map[string]*workspaceGroup // by server ID
	keyGroup map[string]string          // machine workspace key → server ID
}

// New returns an empty store.
func New() *Store {
	return &Store{
		seen: map[string]time.Time{}, sessions: map[store.Ref]store.Session{}, reads: map[store.Ref]time.Time{}, machines: map[string]store.MachineInfo{}, seenAt: map[position]bool{},
		groups: map[string]*workspaceGroup{}, keyGroup: map[string]string{},
		resultImages: map[resultImageKey]store.TurnImage{}, resultImageBoundCWD: map[resultImageKey]string{}, resultImageStaged: map[resultImageStageKey]store.TurnImage{}, resultImagePruned: map[resultImagePruneKey]prunedTurnImage{}, resultImageCandidates: map[resultImagePruneKey]map[int64]map[string]prunedTurnImageCandidate{}, resultSummaries: map[resultImageKey]resultSummary{}, resultSummaryTurnsByAsset: map[resultImageKey]map[string]struct{}{}, resultUploads: map[resultUploadKey]resultUpload{}, requests: map[string]int64{}, genFloor: map[store.Ref]int64{},
	}
}

func (s *Store) Close() {}

func (s *Store) Heartbeat(_ context.Context, machine string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen[machine] = time.Now()
	return nil
}

func (s *Store) Online(_ context.Context, machine string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.seen[machine]
	return ok && time.Since(at) < store.OfflineAfter, nil
}

func (s *Store) Machines(context.Context) ([]store.MachineStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]store.MachineStatus, 0, len(s.seen))
	for machine, at := range s.seen {
		out = append(out, store.MachineStatus{
			Machine:  machine,
			LastSeen: at.UTC(),
			Online:   time.Since(at) < store.OfflineAfter,
		})
	}
	slices.SortFunc(out, func(a, b store.MachineStatus) int {
		return b.LastSeen.Compare(a.LastSeen)
	})
	return out, nil
}

func (s *Store) WriteBatch(ctx context.Context, row store.Session, events []store.Event) error {
	_, err := s.WriteBatchWithRevision(ctx, row, events)
	return err
}

func (s *Store) WriteBatchWithRevision(_ context.Context, row store.Session, events []store.Event) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	remoteGen := s.genFloor[row.Ref]
	oldSessGen, hadSess := int64(0), false
	oldOwner, oldCWD := "", ""
	if old, ok := s.sessions[row.Ref]; ok {
		oldSessGen, hadSess, oldOwner, oldCWD = old.SourceGeneration, true, old.Owner, old.CWD
		if old.SourceGeneration > remoteGen {
			remoteGen = old.SourceGeneration
		}
	}
	if row.SourceGeneration < remoteGen {
		return false, &store.StaleGenerationError{CurrentGeneration: remoteGen, Owner: oldOwner, OwnerKnown: hadSess}
	}
	row.Address = row.Ref.String()
	if old, ok := s.sessions[row.Ref]; ok {
		if row.CWD == "" && old.CWD != "" {
			row.CWD = old.CWD
		}
		if row.Title == "" || !row.TitleSynced && old.Title != "" && old.Title != old.CWD {
			row.Title = old.Title
		}
		if !row.TitleSynced && row.CustomTitle == "" {
			row.CustomTitle = old.CustomTitle
		}
		if row.Activity.IsZero() {
			row.Activity = old.Activity
		}
		if old.Started != nil {
			row.Started = old.Started
		}
		if old.Updated.After(row.Updated) {
			row.Updated = old.Updated
		}
	}
	row.TitleSynced = false
	s.sessions[row.Ref] = row
	s.registerWorkspaceLocked(row.Machine, row.WorkspaceID, row.Workspace, row.CWD)
	revised := hadSess && oldOwner != row.Owner
	cleanRowCWD := ""
	if row.CWD != "" {
		cleanRowCWD = filepath.Clean(row.CWD)
	}
	cwdChanged := hadSess && oldCWD != "" && cleanRowCWD != "" && filepath.Clean(oldCWD) != cleanRowCWD
	var images store.CWDImageChanges
	if cleanRowCWD != "" {
		cleanOldCWD := ""
		if cwdChanged {
			cleanOldCWD = filepath.Clean(oldCWD)
		}
		parkDeletedStaged := func(sk resultImageStageKey, staged store.TurnImage, sameGenFallback bool) {
			if len(staged.Data) == 0 {
				return
			}
			dg := turnresult.Digest(staged.Data)
			ownerPublished := false
			if staged.TurnID != "" {
				if ownerSum, ok := s.resultSummaries[resultImageKey{row.Ref, staged.TurnID}]; ok {
					for _, a := range ownerSum.reply.Images {
						if a.ID == sk.id && a.Status == "ready" && (a.Version == dg || (a.Version == "" && ownerSum.sourceGeneration >= staged.SourceGeneration)) {
							ownerPublished = true
							break
						}
					}
				}
			}
			parkedTurns := map[string]bool{}
			for tid := range s.resultSummaryTurnsByAsset[resultImageKey{row.Ref, sk.id}] {
				sum, ok := s.resultSummaries[resultImageKey{row.Ref, tid}]
				if !ok {
					continue
				}
				hasExact, hasLegacy := false, false
				for _, a := range sum.reply.Images {
					if a.ID == sk.id && a.Status == "ready" {
						if a.Version == dg {
							hasExact = true
							break
						}
						if a.Version == "" {
							hasLegacy = true
						}
					}
				}
				if !hasExact {
					if !hasLegacy || sum.sourceGeneration < staged.SourceGeneration {
						continue
					}
					if tid != staged.TurnID {
						if staged.TurnID != "" && !ownerPublished {
							continue
						}
						if s.hasCandidateUpToGenLocked(row.Ref, tid, sk.id, sum.sourceGeneration) {
							continue
						}
					}
				}
				parked := staged
				var parkRev int64
				if sum.sourceGeneration == staged.SourceGeneration {
					parkRev = sum.summaryRevision
				}
				if tid == staged.TurnID && staged.SummaryRevision > parkRev {
					parkRev = staged.SummaryRevision
				}
				parked.SummaryRevision = parkRev
				s.parkTurnImageCandidateLocked(row.Ref, tid, sk.id, parked, sk.boundCWD, cleanRowCWD)
				parkedTurns[tid] = true
			}
			if staged.TurnID != "" && !parkedTurns[staged.TurnID] && (len(parkedTurns) > 0 || sameGenFallback) {
				s.parkTurnImageCandidateLocked(row.Ref, staged.TurnID, sk.id, staged, sk.boundCWD, cleanRowCWD)
			} else if staged.TurnID == "" && len(parkedTurns) == 0 {
				s.storeCandidateLocked(resultImagePruneKey{row.Ref, "", sk.id}, staged.SourceGeneration, staged, sk.boundCWD, cleanRowCWD)
			}
		}
		for sk, staged := range s.resultImageStaged {
			if sk.ref != row.Ref {
				continue
			}
			if sk.boundCWD == cleanRowCWD && staged.SourceGeneration == row.SourceGeneration {
				ik := resultImageKey{row.Ref, sk.id}
				prev, ok := s.resultImages[ik]
				crossTurnRev := ok && staged.TurnID != "" && ((staged.TurnID != prev.TurnID && staged.SummaryRevision > 0) || prev.TurnID == "")
				promoted := false
				if !ok || staged.SourceGeneration > prev.SourceGeneration ||
					(staged.SourceGeneration == prev.SourceGeneration && (staged.SummaryRevision >= prev.SummaryRevision || crossTurnRev)) {
					if ok && len(prev.Data) > 0 {
						newDigest := ""
						if len(staged.Data) > 0 {
							newDigest = turnresult.Digest(staged.Data)
						}
						s.parkDisplacedTurnImageLocked(row.Ref, staged.TurnID, prev, sk.id, newDigest, s.resultImageBoundCWD[ik], cleanRowCWD)
					}
					if ok && staged.SourceGeneration == prev.SourceGeneration {
						if staged.TurnID == "" && (len(prev.Data) == 0 || turnresult.Digest(prev.Data) == turnresult.Digest(staged.Data)) {
							staged.TurnID = prev.TurnID
							if prev.TurnID != "" {
								staged.SummaryRevision = prev.SummaryRevision
							}
						}
						if !crossTurnRev && staged.SummaryRevision < prev.SummaryRevision {
							staged.SummaryRevision = prev.SummaryRevision
						}
					}
					s.resultImages[ik] = staged
					s.resultImageBoundCWD[ik] = cleanRowCWD
					promoted = true
				}
				if !promoted {
					parkDeletedStaged(sk, staged, true)
				}
				delete(s.resultImageStaged, sk)
				continue
			}
			if staged.SourceGeneration < row.SourceGeneration || (cleanOldCWD != "" && sk.boundCWD == cleanOldCWD && staged.SourceGeneration <= row.SourceGeneration) {
				parkDeletedStaged(sk, staged, staged.SourceGeneration == row.SourceGeneration)
				delete(s.resultImageStaged, sk)
			}
		}
	}
	effectiveIncoming, touchedPos := store.EffectiveImageEvents(events, row.SourceGeneration,
		func(offset int64, index int) (engine.Event, int64, bool) {
			if s.seenAt[position{row.Ref, offset, index}] {
				for i := range s.events {
					old := &s.events[i]
					if old.ref == row.Ref && old.offset == offset && old.index == index {
						return old.event, old.sourceGeneration, true
					}
				}
			}
			return engine.Event{}, 0, false
		}, nil)
	firstNonEmptyCWD := (!hadSess || oldCWD == "") && cleanRowCWD != ""
	var mismatchedBoundIDs map[string]bool
	if !cwdChanged && cleanRowCWD != "" {
		if firstNonEmptyCWD {
			for ik, bound := range s.resultImageBoundCWD {
				if ik.ref != row.Ref || bound == "" || bound == cleanRowCWD {
					continue
				}
				img, ok := s.resultImages[ik]
				if !ok || img.SourceGeneration > row.SourceGeneration {
					continue
				}
				if len(img.Data) > 0 || img.Asset.Status == "ready" {
					if mismatchedBoundIDs == nil {
						mismatchedBoundIDs = map[string]bool{}
					}
					mismatchedBoundIDs[ik.id] = true
				}
			}
		} else if len(effectiveIncoming) > 0 {
			for _, ev := range effectiveIncoming {
				for attID := range store.RelativeImageAttachmentIDs(ev) {
					ik := resultImageKey{row.Ref, attID}
					bound := s.resultImageBoundCWD[ik]
					if bound == "" || bound == cleanRowCWD {
						continue
					}
					img, ok := s.resultImages[ik]
					if !ok || img.SourceGeneration > row.SourceGeneration {
						continue
					}
					if len(img.Data) > 0 || img.Asset.Status == "ready" {
						if mismatchedBoundIDs == nil {
							mismatchedBoundIDs = map[string]bool{}
						}
						mismatchedBoundIDs[attID] = true
					}
				}
			}
		}
	}
	if cwdChanged || len(mismatchedBoundIDs) > 0 {
		cutoffGen := row.SourceGeneration
		if !cwdChanged || row.SourceGeneration == oldSessGen {
			cutoffGen = row.SourceGeneration + 1
		}
		images.Fresh = map[string]store.TurnImage{}
		isFreshForNewCWD := func(attID string) (store.TurnImage, bool) {
			if !cwdChanged {
				return store.TurnImage{}, false
			}
			ik := resultImageKey{row.Ref, attID}
			img, ok := s.resultImages[ik]
			if !ok || img.SourceGeneration != row.SourceGeneration || img.Asset.Status != "ready" || len(img.Data) == 0 {
				return store.TurnImage{}, false
			}
			bound := s.resultImageBoundCWD[ik]
			if bound != "" && bound != cleanRowCWD {
				return store.TurnImage{}, false
			}
			if _, verr := turnresult.ImageType(img.Data); verr != nil {
				return store.TurnImage{}, false
			}
			return store.TurnImage{
				Asset:           img.Asset,
				TurnID:          img.TurnID,
				SummaryRevision: img.SummaryRevision,
				SourceCWD:       bound,
			}, true
		}
		wipeStaleRelImage := func(attID string) {
			ik := resultImageKey{row.Ref, attID}
			if img, ok := s.resultImages[ik]; !ok {
				s.resultImages[ik] = store.TurnImage{
					Ref:              row.Ref,
					Asset:            turnresult.Asset{ID: attID, Status: "missing"},
					SourceGeneration: row.SourceGeneration,
				}
				s.resultImageBoundCWD[ik] = cleanRowCWD
			} else if img.SourceGeneration <= row.SourceGeneration {
				if row.SourceGeneration > img.SourceGeneration {
					img.SummaryRevision = 0
				}
				img.Data = nil
				img.Asset.Status = "missing"
				img.Asset.Version = ""
				img.Asset.MIME = ""
				img.Asset.Size = 0
				img.SourceGeneration = row.SourceGeneration
				s.resultImages[ik] = img
				s.resultImageBoundCWD[ik] = cleanRowCWD
			}
		}
		if cwdChanged || firstNonEmptyCWD {
			for i := range s.events {
				ev := &s.events[i]
				if ev.ref != row.Ref || ev.sourceGeneration >= cutoffGen || len(ev.event.Parts) == 0 {
					continue
				}
				if touchedPos([2]int64{ev.offset, int64(ev.index)}) {
					continue
				}
				relIDs := store.RelativeImageAttachmentIDs(ev.event)
				images.RecordNonRelative(ev.event, relIDs)
				if len(relIDs) == 0 {
					continue
				}
				var updatedParts []engine.MessagePart
				for idx, p := range ev.event.Parts {
					if p.Type == "image" && relIDs[p.AttachmentID] {
						if !cwdChanged && !mismatchedBoundIDs[p.AttachmentID] {
							continue
						}
						if fresh, ok := isFreshForNewCWD(p.AttachmentID); ok {
							images.Fresh[p.AttachmentID] = fresh
							if p.Status != "ready" {
								if updatedParts == nil {
									updatedParts = append([]engine.MessagePart(nil), ev.event.Parts...)
								}
								updatedParts[idx].Status = "ready"
							}
							continue
						}
						images.Invalidate(p.AttachmentID, ev.event.TurnID)
						if p.Status != "missing" {
							if updatedParts == nil {
								updatedParts = append([]engine.MessagePart(nil), ev.event.Parts...)
							}
							updatedParts[idx].Status = "missing"
						}
					}
				}
				if updatedParts != nil {
					ev.event.Parts = updatedParts
					revised = true
				}
			}
		}
		// Also invalidate any relative image referenced by accepted incoming
		// events whose stored blob is still bound to an earlier CWD (for example
		// when the prior stored event had no Parts yet).
		for _, ev := range effectiveIncoming {
			relIDs := store.RelativeImageAttachmentIDs(ev)
			images.RecordNonRelative(ev, relIDs)
			for attID := range relIDs {
				if !cwdChanged && !mismatchedBoundIDs[attID] {
					continue
				}
				if _, ok := images.Fresh[attID]; ok {
					continue
				}
				if fresh, ok := isFreshForNewCWD(attID); ok {
					images.Fresh[attID] = fresh
					continue
				}
				images.Invalidate(attID, ev.TurnID)
			}
		}
		if len(images.Unassigned) > 0 && !(cwdChanged || firstNonEmptyCWD) {
			for i := range s.events {
				ev := &s.events[i]
				if ev.ref != row.Ref || ev.event.TurnID == "" || len(ev.event.Parts) == 0 {
					continue
				}
				if touchedPos([2]int64{ev.offset, int64(ev.index)}) {
					continue
				}
				images.RecordNonRelative(ev.event, store.RelativeImageAttachmentIDs(ev.event))
			}
		}
		type oldRelImg struct {
			img      store.TurnImage
			boundCWD string
		}
		oldDowngradedImgs := map[string]oldRelImg{}
		for attID := range images.Missing {
			ik := resultImageKey{row.Ref, attID}
			if img, ok := s.resultImages[ik]; ok && img.SourceGeneration <= row.SourceGeneration && len(img.Data) > 0 {
				cp := img
				cp.Data = append([]byte(nil), img.Data...)
				oldDowngradedImgs[attID] = oldRelImg{img: cp, boundCWD: s.resultImageBoundCWD[ik]}
			}
		}
		if len(images.Missing) > 0 || len(images.Fresh) > 0 {
			assetSummaryTurns := map[string]int{}
			for sk, sum := range s.resultSummaries {
				if sk.ref != row.Ref || len(sum.reply.Images) == 0 {
					continue
				}
				seenAsset := map[string]struct{}{}
				for _, a := range sum.reply.Images {
					if a.ID == "" {
						continue
					}
					if _, dup := seenAsset[a.ID]; !dup {
						seenAsset[a.ID] = struct{}{}
						assetSummaryTurns[a.ID]++
					}
				}
			}
			for sk, sum := range s.resultSummaries {
				if sk.ref != row.Ref || sum.sourceGeneration >= cutoffGen || len(sum.reply.Images) == 0 {
					continue
				}
				var nextImgs []turnresult.Asset
				for j, a := range sum.reply.Images {
					updated := images.SummaryAsset(a, sk.id, oldDowngradedImgs[a.ID].img.TurnID, sum.summaryRevision, assetSummaryTurns[a.ID])
					if a != updated {
						if nextImgs == nil {
							nextImgs = slices.Clone(sum.reply.Images)
						}
						nextImgs[j] = updated
					}
				}
				if nextImgs != nil {
					sum.reply.Images = nextImgs
					s.setResultSummaryLocked(sk.ref, sk.id, sum)
				}
			}
		}
		for attID, oi := range oldDowngradedImgs {
			oldDigest := turnresult.Digest(oi.img.Data)
			ownerPublished := false
			if oi.img.TurnID != "" {
				if ownerSum, ok := s.resultSummaries[resultImageKey{row.Ref, oi.img.TurnID}]; ok {
					for _, a := range ownerSum.reply.Images {
						if a.ID == attID && a.Status == "ready" && (a.Version == oldDigest || (a.Version == "" && oi.img.SourceGeneration <= ownerSum.sourceGeneration)) {
							ownerPublished = true
							break
						}
					}
				}
			}
			for tid := range s.resultSummaryTurnsByAsset[resultImageKey{row.Ref, attID}] {
				sum, ok := s.resultSummaries[resultImageKey{row.Ref, tid}]
				if !ok {
					continue
				}
				hasExact, hasLegacy := false, false
				for _, a := range sum.reply.Images {
					if a.ID == attID && a.Status == "ready" {
						if a.Version == oldDigest {
							hasExact = true
							break
						}
						if a.Version == "" {
							hasLegacy = true
						}
					}
				}
				if !hasExact {
					if !hasLegacy || oi.img.SourceGeneration > sum.sourceGeneration {
						continue
					}
					if oi.img.TurnID != tid {
						if oi.img.TurnID != "" && !ownerPublished {
							continue
						}
						if s.hasCandidateUpToGenLocked(row.Ref, tid, attID, sum.sourceGeneration) {
							continue
						}
					}
				}
				parked := oi.img
				var parkRev int64
				if sum.sourceGeneration == oi.img.SourceGeneration {
					parkRev = sum.summaryRevision
				}
				if tid == oi.img.TurnID && oi.img.SummaryRevision > parkRev {
					parkRev = oi.img.SummaryRevision
				}
				parked.SummaryRevision = parkRev
				s.parkTurnImageCandidateLocked(row.Ref, tid, attID, parked, oi.boundCWD, cleanRowCWD)
			}
		}
		for attID := range images.Missing {
			wipeStaleRelImage(attID)
		}
	}
	hasReady := func(id string) bool {
		img, ok := s.resultImages[resultImageKey{row.Ref, id}]
		if !ok || img.Asset.Status != "ready" || len(img.Data) == 0 {
			return false
		}
		_, err := turnresult.ImageType(img.Data)
		return err == nil
	}
	var acceptedBindIDs map[string]bool
	recordBindParts := func(ev engine.Event, parts, incoming []engine.MessagePart) {
		if cleanRowCWD == "" || len(parts) == 0 || !store.ValidEventImageParts(ev, parts) {
			return
		}
		for idx, p := range parts {
			if p.Type == "image" && p.AttachmentID != "" && p.Status == "ready" && !images.Missing[p.AttachmentID] {
				if incoming != nil && (idx >= len(incoming) || incoming[idx] != p) {
					continue
				}
				if acceptedBindIDs == nil {
					acceptedBindIDs = map[string]bool{}
				}
				acceptedBindIDs[p.AttachmentID] = true
			}
		}
	}
	for _, e := range events {
		if len(images.Missing) > 0 && len(e.Event.Parts) > 0 {
			e.Event.Parts = store.DowngradeRelativeImageParts(e.Event, e.Event.Parts, images.Missing)
		}
		key := position{row.Ref, e.Offset, e.Index}
		if !s.seenAt[key] {
			if len(e.Event.Parts) > 0 {
				revised = true
			}
			recordBindParts(e.Event, e.Event.Parts, nil)
			s.seenAt[key] = true
			s.events = append(s.events, event{id: int64(len(s.events) + 1), ref: row.Ref, offset: e.Offset, index: e.Index, sourceGeneration: row.SourceGeneration, event: e.Event})
			continue
		}
		for i := range s.events {
			old := &s.events[i]
			if old.ref != row.Ref || old.offset != e.Offset || old.index != e.Index {
				continue
			}
			eventHigherGen := row.SourceGeneration > old.sourceGeneration
			sameContent := store.SameEventContent(old.event, e.Event)
			if sameContent {
				merged := store.MergeEventPartsAtGen(old.event.Parts, e.Event.Parts, old.event, true, eventHigherGen, hasReady)
				merged = images.MergedParts(old.event, merged)
				if len(e.Event.Parts) > 0 {
					recordBindParts(old.event, merged, e.Event.Parts)
				}
				if eventHigherGen {
					old.sourceGeneration = row.SourceGeneration
					for _, p := range merged {
						if p.Type == "image" && p.AttachmentID != "" && p.Status == "ready" {
							ik := resultImageKey{row.Ref, p.AttachmentID}
							if img, ok := s.resultImages[ik]; ok && img.SourceGeneration < row.SourceGeneration {
								img.SourceGeneration = row.SourceGeneration
								img.SummaryRevision = 0
								s.resultImages[ik] = img
							}
						}
					}
				}
				if !reflect.DeepEqual(old.event.Parts, merged) {
					old.event.Parts = merged
					revised = true
				}
				break
			}
			if !eventHigherGen {
				// Never overwrite existing event content within the same generation.
				break
			}
			// Strictly higher generation updating this offset: preserve
			// gateway-only ready images per attachment when their reference is
			// unchanged (for example a TurnID revision or editing a sibling
			// image URL), and discard or downgrade modified/removed images.
			nextEv := e.Event
			preservable := store.PreservableImageAttachmentIDs(old.event, nextEv)
			preservedReadyIDs := map[string]bool{}
			if len(preservable) > 0 {
				nextEv.Parts = store.MergeEventParts(old.event.Parts, nextEv.Parts, true, func(id string) bool {
					return preservable[id] && hasReady(id)
				})
				for _, p := range nextEv.Parts {
					if p.Type == "image" && p.AttachmentID != "" && p.Status == "ready" && preservable[p.AttachmentID] {
						preservedReadyIDs[p.AttachmentID] = true
						ik := resultImageKey{row.Ref, p.AttachmentID}
						if img, ok := s.resultImages[ik]; ok && img.SourceGeneration < row.SourceGeneration {
							img.SourceGeneration = row.SourceGeneration
							img.SummaryRevision = 0
							if nextEv.TurnID != "" {
								img.TurnID = nextEv.TurnID
							}
							s.resultImages[ik] = img
						}
					}
				}
			}
			incomingMissing := map[string]bool{}
			for _, p := range nextEv.Parts {
				if p.Type == "image" && p.AttachmentID != "" && p.Status != "ready" {
					incomingMissing[p.AttachmentID] = true
				}
			}
			for _, op := range old.event.Parts {
				if op.Type != "image" || op.AttachmentID == "" || preservedReadyIDs[op.AttachmentID] {
					continue
				}
				ik := resultImageKey{row.Ref, op.AttachmentID}
				img, ok := s.resultImages[ik]
				if !ok || img.SourceGeneration >= row.SourceGeneration {
					continue
				}
				protectedBySummary := false
				for sumTurn := range s.resultSummaryTurnsByAsset[ik] {
					sum, hasSum := s.resultSummaries[resultImageKey{row.Ref, sumTurn}]
					if !hasSum {
						continue
					}
					if old.event.TurnID != "" && sumTurn == old.event.TurnID && sum.sourceGeneration < row.SourceGeneration {
						continue
					}
					for _, a := range sum.reply.Images {
						if a.ID == op.AttachmentID && a.Status == "ready" {
							protectedBySummary = true
							break
						}
					}
					if protectedBySummary {
						break
					}
				}
				if protectedBySummary {
					continue
				}
				if incomingMissing[op.AttachmentID] {
					img.Data = nil
					img.Asset.Status = "missing"
					img.Asset.Version = ""
					img.Asset.MIME = ""
					img.Asset.Size = 0
					img.SourceGeneration = row.SourceGeneration
					img.SummaryRevision = 0
					s.resultImages[ik] = img
				} else {
					delete(s.resultImages, ik)
				}
			}
			old.event = nextEv
			old.sourceGeneration = row.SourceGeneration
			recordBindParts(nextEv, nextEv.Parts, nil)
			revised = true
			break
		}
	}
	if cleanRowCWD != "" {
		bindIDs := map[string]bool{}
		for id := range images.Fresh {
			bindIDs[id] = true
		}
		for id := range acceptedBindIDs {
			bindIDs[id] = true
		}
		for id := range bindIDs {
			ik := resultImageKey{row.Ref, id}
			if img, ok := s.resultImages[ik]; ok && img.SourceGeneration <= row.SourceGeneration && img.Asset.Status == "ready" && len(img.Data) > 0 && s.resultImageBoundCWD[ik] == "" {
				s.resultImageBoundCWD[ik] = cleanRowCWD
			}
		}
	}
	return revised, nil
}

func (s *Store) DeleteSession(_ context.Context, ref store.Ref) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.genFloor, ref)
	delete(s.sessions, ref)
	for key := range s.resultImages {
		if key.ref == ref {
			delete(s.resultImages, key)
			delete(s.resultImageBoundCWD, key)
		}
	}
	for sk := range s.resultImageStaged {
		if sk.ref == ref {
			delete(s.resultImageStaged, sk)
		}
	}
	for pk := range s.resultImagePruned {
		if pk.ref == ref {
			delete(s.resultImagePruned, pk)
		}
	}
	for pk := range s.resultImageCandidates {
		if pk.ref == ref {
			delete(s.resultImageCandidates, pk)
		}
	}
	for key := range s.resultSummaries {
		if key.ref == ref {
			s.deleteResultSummaryLocked(key.ref, key.id)
		}
	}
	for i := range s.events {
		if s.events[i].ref == ref {
			delete(s.seenAt, position{ref, s.events[i].offset, s.events[i].index})
			s.events[i].ref = store.Ref{}
		}
	}
	return nil
}

func (s *Store) DeleteSessionBefore(_ context.Context, ref store.Ref, beforeGeneration int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	floor := s.genFloor[ref]
	sess, hasSess := s.sessions[ref]
	remoteGen := floor
	if hasSess && sess.SourceGeneration > remoteGen {
		remoteGen = sess.SourceGeneration
	}
	if beforeGeneration <= 0 {
		for key, img := range s.resultImages {
			if key.ref == ref && img.SourceGeneration > remoteGen {
				remoteGen = img.SourceGeneration
			}
		}
		for sk, img := range s.resultImageStaged {
			if sk.ref == ref && img.SourceGeneration > remoteGen {
				remoteGen = img.SourceGeneration
			}
		}
		for pk, entry := range s.resultImagePruned {
			if pk.ref == ref && entry.gen > remoteGen {
				remoteGen = entry.gen
			}
		}
		for pk, byGen := range s.resultImageCandidates {
			if pk.ref != ref {
				continue
			}
			for g := range byGen {
				if g > remoteGen {
					remoteGen = g
				}
			}
		}
		for key, sum := range s.resultSummaries {
			if key.ref == ref && sum.sourceGeneration > remoteGen {
				remoteGen = sum.sourceGeneration
			}
		}
		if remoteGen > 0 {
			return &store.StaleGenerationError{CurrentGeneration: remoteGen, Owner: sess.Owner, OwnerKnown: hasSess}
		}
		delete(s.sessions, ref)
		for key := range s.resultImages {
			if key.ref == ref {
				delete(s.resultImages, key)
				delete(s.resultImageBoundCWD, key)
			}
		}
		for sk := range s.resultImageStaged {
			if sk.ref == ref {
				delete(s.resultImageStaged, sk)
			}
		}
		for pk := range s.resultImagePruned {
			if pk.ref == ref {
				delete(s.resultImagePruned, pk)
			}
		}
		for pk := range s.resultImageCandidates {
			if pk.ref == ref {
				delete(s.resultImageCandidates, pk)
			}
		}
		for key := range s.resultSummaries {
			if key.ref == ref {
				s.deleteResultSummaryLocked(key.ref, key.id)
			}
		}
		for i := range s.events {
			if s.events[i].ref == ref {
				delete(s.seenAt, position{ref, s.events[i].offset, s.events[i].index})
				s.events[i].ref = store.Ref{}
			}
		}
		return nil
	}
	if beforeGeneration < floor || (hasSess && sess.SourceGeneration >= beforeGeneration) {
		return &store.StaleGenerationError{CurrentGeneration: remoteGen, Owner: sess.Owner, OwnerKnown: hasSess}
	}
	if beforeGeneration > s.genFloor[ref] {
		s.genFloor[ref] = beforeGeneration
	}
	for key, img := range s.resultImages {
		if key.ref == ref && img.SourceGeneration < beforeGeneration {
			delete(s.resultImages, key)
			delete(s.resultImageBoundCWD, key)
		}
	}
	for sk, img := range s.resultImageStaged {
		if sk.ref == ref && img.SourceGeneration < beforeGeneration {
			delete(s.resultImageStaged, sk)
		}
	}
	for pk, entry := range s.resultImagePruned {
		if pk.ref == ref && entry.gen < beforeGeneration {
			delete(s.resultImagePruned, pk)
		}
	}
	for pk, byGen := range s.resultImageCandidates {
		if pk.ref != ref {
			continue
		}
		for g := range byGen {
			if g < beforeGeneration {
				delete(byGen, g)
			}
		}
		if len(byGen) == 0 {
			delete(s.resultImageCandidates, pk)
		}
	}
	for key, sum := range s.resultSummaries {
		if key.ref == ref && sum.sourceGeneration < beforeGeneration {
			s.deleteResultSummaryLocked(key.ref, key.id)
		}
	}
	delete(s.sessions, ref)
	for i := range s.events {
		if s.events[i].ref == ref {
			delete(s.seenAt, position{ref, s.events[i].offset, s.events[i].index})
			s.events[i].ref = store.Ref{}
		}
	}
	return nil
}

func (s *Store) TakeoverSessionBefore(_ context.Context, ref store.Ref, beforeGeneration int64, owner string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	floor := s.genFloor[ref]
	sess, hasSess := s.sessions[ref]
	remoteGen := floor
	if hasSess && sess.SourceGeneration > remoteGen {
		remoteGen = sess.SourceGeneration
	}
	if beforeGeneration <= 0 {
		for key, img := range s.resultImages {
			if key.ref == ref && img.SourceGeneration > remoteGen {
				remoteGen = img.SourceGeneration
			}
		}
		for key, sum := range s.resultSummaries {
			if key.ref == ref && sum.sourceGeneration > remoteGen {
				remoteGen = sum.sourceGeneration
			}
		}
		if remoteGen > 0 {
			return &store.StaleGenerationError{CurrentGeneration: remoteGen, Owner: sess.Owner, OwnerKnown: hasSess}
		}
		if hasSess {
			sess.Owner = owner
			s.sessions[ref] = sess
		}
		return nil
	}
	if beforeGeneration < floor || (hasSess && sess.SourceGeneration >= beforeGeneration) {
		return &store.StaleGenerationError{CurrentGeneration: remoteGen, Owner: sess.Owner, OwnerKnown: hasSess}
	}
	if beforeGeneration > s.genFloor[ref] {
		s.genFloor[ref] = beforeGeneration
	}
	if hasSess {
		sess.Owner = owner
		sess.SourceGeneration = beforeGeneration
		s.sessions[ref] = sess
	}
	return nil
}

func (s *Store) isOwnedLocked(ref store.Ref) bool {
	sess, ok := s.sessions[ref]
	return ok && sess.Owner != ""
}

func (s *Store) WriteMachine(_ context.Context, machine string, info store.MachineInfo) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	info.Updated = time.Now().UTC()
	s.machines[machine] = info
	for _, w := range info.Workspaces {
		s.registerWorkspaceLocked(machine, w.Key, w.Name, w.Path)
	}
	return nil
}

// registerWorkspaceLocked records one machine workspace in a server workspace.
// Two machines naming the same key share one server workspace; a key that was
// merged into another group keeps that group.
func (s *Store) registerWorkspaceLocked(machine, key, name, path string) {
	if machine == "" || key == "" {
		return
	}
	id, ok := s.keyGroup[key]
	if !ok {
		id = store.WorkspaceIDFor(key)
		s.keyGroup[key] = id
	}
	g, ok := s.groups[id]
	if !ok {
		if name == "" {
			name = key
		}
		g = &workspaceGroup{id: id, name: name, repo: store.WorkspaceRepo(key)}
		s.groups[id] = g
	}
	for i := range g.members {
		if g.members[i].Machine == machine && g.members[i].Key == key {
			g.members[i].Name, g.members[i].Path = firstText(name, g.members[i].Name), firstText(path, g.members[i].Path)
			return
		}
	}
	g.members = append(g.members, store.WorkspaceRef{Machine: machine, Key: key, Name: name, Path: path})
}

func firstText(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func (s *Store) ReadMachine(_ context.Context, machine string) (store.MachineInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	info, ok := s.machines[machine]
	if !ok {
		return info, fmt.Errorf("no information for machine %s", machine)
	}
	return info, nil
}

func (s *Store) WorkspaceGroups(context.Context) ([]store.WorkspaceGroup, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]store.WorkspaceGroup, 0, len(s.groups))
	for _, g := range s.groups {
		out = append(out, g.snapshot())
	}
	slices.SortFunc(out, func(a, b store.WorkspaceGroup) int {
		if a.Name != b.Name {
			return strings.Compare(a.Name, b.Name)
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

func (s *Store) MergeWorkspaces(_ context.Context, ids []string, name string) (store.WorkspaceGroup, error) {
	ids = distinct(ids)
	// One ID with a name renames that workspace instead of merging: the
	// desktop's "new multi-machine workspace".
	if len(ids) == 0 || (len(ids) == 1 && strings.TrimSpace(name) == "") {
		return store.WorkspaceGroup{}, errors.New("merge needs two workspaces, or a name for one")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	target, ok := s.groups[ids[0]]
	if !ok {
		return store.WorkspaceGroup{}, fmt.Errorf("workspace %s not found", ids[0])
	}
	for _, id := range ids[1:] {
		source, ok := s.groups[id]
		if !ok {
			return store.WorkspaceGroup{}, fmt.Errorf("workspace %s not found", id)
		}
		if source.repo != target.repo {
			return store.WorkspaceGroup{}, fmt.Errorf("workspace %s has git address %q, %s has %q", id, source.repo, target.id, target.repo)
		}
	}
	for _, id := range ids[1:] {
		source := s.groups[id]
		for _, member := range source.members {
			if !hasMember(target.members, member.Machine, member.Key) {
				target.members = append(target.members, member)
			}
			s.keyGroup[member.Key] = target.id
		}
		delete(s.groups, id)
	}
	if name != "" {
		target.name = name
	}
	return target.snapshot(), nil
}

// snapshot copies a group so a caller cannot change the store's own slice.
func (g *workspaceGroup) snapshot() store.WorkspaceGroup {
	members := slices.Clone(g.members)
	slices.SortFunc(members, func(a, b store.WorkspaceRef) int {
		if a.Machine != b.Machine {
			return strings.Compare(a.Machine, b.Machine)
		}
		return strings.Compare(a.Key, b.Key)
	})
	return store.WorkspaceGroup{ID: g.id, Name: g.name, Repo: g.repo, Members: members}
}

func hasMember(members []store.WorkspaceRef, machine, key string) bool {
	for _, member := range members {
		if member.Machine == machine && member.Key == key {
			return true
		}
	}
	return false
}

// distinct keeps the first occurrence of each non-empty ID.
func distinct(ids []string) []string {
	out := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// withStatus fills the status of a session nobody manages, like store/postgres.
func withStatus(row store.Session) store.Session {
	row.Status = store.NormalizeStatus(row.Status)
	if row.Status == "" {
		row.Status = store.CollectedStatus(row.State, row.Updated, time.Now())
	}
	if row.Status == store.StatusIncomplete && row.IncompleteReason == "" {
		row.IncompleteReason = store.CollectedReason(row.State, row.Updated, time.Now())
	}
	if !row.Activity.IsZero() {
		row.Updated, row.Activity = row.Activity, time.Time{}
	}
	if row.CustomTitle != "" {
		row.OriginalTitle, row.Title = row.Title, row.CustomTitle
	}
	return row
}

func (s *Store) ListSessions(_ context.Context, machine string, limit int) ([]store.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []store.Session{}
	for _, row := range s.sessions {
		if machine == "" || row.Machine == machine {
			out = append(out, withStatus(row))
		}
	}
	slices.SortFunc(out, func(a, b store.Session) int { return b.Updated.Compare(a.Updated) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) QuerySessions(ctx context.Context, q store.SessionQuery) ([]store.Session, int, error) {
	rows, err := s.ListSessions(ctx, q.Machine, 0)
	if err != nil {
		return nil, 0, err
	}
	rows = slices.DeleteFunc(rows, func(row store.Session) bool {
		return (q.Active && !row.IsActive()) || (q.ParentThreadID == "" && q.Archived != row.Archived) ||
			(q.ParentThreadID != "" && row.ParentThreadID != q.ParentThreadID) || (q.Managed && row.ManagedID == "") ||
			(q.Engine != "" && row.Engine != q.Engine) || !store.UnderDir(row.CWD, q.CWD) ||
			(q.Workspace != "" && row.Workspace != q.Workspace) ||
			(q.WorkspaceID != "" && row.WorkspaceID != q.WorkspaceID) ||
			(len(q.Machines) != 0 && !slices.Contains(q.Machines, row.Machine)) || !q.MatchesMetadata(row)
	})
	total := len(rows)
	if q.After != nil || q.Query != "" {
		slices.SortFunc(rows, func(a, b store.Session) int {
			if cmp := b.Updated.Compare(a.Updated); cmp != 0 {
				return cmp
			}
			return strings.Compare(a.Ref.String(), b.Ref.String())
		})
		rows = slices.DeleteFunc(rows, func(row store.Session) bool { return !q.After.Includes(row) })
	}
	if q.Limit > 0 && len(rows) > q.Limit {
		rows = rows[:q.Limit]
	}
	return rows, total, nil
}

func (s *Store) GetSession(_ context.Context, ref store.Ref) (store.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.sessions[ref]
	if !ok {
		return row, fmt.Errorf("no session %s", ref)
	}
	return withStatus(row), nil
}

func (s *Store) ReadMarks(_ context.Context, refs []store.Ref) (map[string]time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]time.Time, len(refs))
	for _, ref := range refs {
		if at, ok := s.reads[ref]; ok {
			out[ref.String()] = at
		}
	}
	return out, nil
}

func (s *Store) MarkRead(_ context.Context, ref store.Ref, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if at.After(s.reads[ref]) {
		s.reads[ref] = at
	}
	return nil
}

func (s *Store) EventCursorExists(_ context.Context, ref store.Ref, cursor int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.isOwnedLocked(ref) {
		return false, nil
	}
	return cursor > 0 && cursor <= int64(len(s.events)) && s.events[cursor-1].ref == ref, nil
}

func (s *Store) indexTranscript(ref store.Ref) []store.TranscriptRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.isOwnedLocked(ref) {
		return nil
	}
	var records []store.TranscriptRecord
	for _, e := range s.events {
		if e.ref == ref {
			records = append(records, store.TranscriptRecord{Cursor: e.id, Offset: e.offset, Index: e.index, Event: e.event})
		}
	}
	store.IndexTranscriptRecords(ref, records)
	return records
}

func (s *Store) ReadEvents(_ context.Context, ref store.Ref, after int64, tail int) ([]engine.Event, int64, error) {
	events, next := store.TranscriptRecordsAfter(s.indexTranscript(ref), after, tail)
	return events, next, nil
}

func (s *Store) ReadEventWindow(_ context.Context, ref store.Ref, before int64, tail int) (store.Transcript, error) {
	return store.TranscriptRecordWindow(s.indexTranscript(ref), before, tail)
}

func (s *Store) Enqueue(_ context.Context, machine string, payload any) (int64, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := payload.(store.Command); ok && c.RequestKey != "" {
		key := machine + "\x00" + c.RequestKey
		if id, exists := s.requests[key]; exists {
			previous := s.commands[id-1].payload
			if !bytes.Equal(data, previous) {
				if c.RequestDigest == "" {
					return 0, store.ErrRequestConflict
				}
				var first store.Command
				if err := json.Unmarshal(previous, &first); err != nil {
					return 0, err
				}
				if first.RequestDigest == "" {
					// Requests already recorded before digests only support an exact replay.
					c.RequestDigest = ""
					legacy, err := json.Marshal(c)
					if err != nil {
						return 0, err
					}
					if !bytes.Equal(previous, legacy) {
						return 0, store.ErrRequestConflict
					}
				} else if first.RequestDigest != c.RequestDigest || !reflect.DeepEqual(sendContent(first), sendContent(c)) {
					return 0, store.ErrRequestConflict
				}
			}
			return id, nil
		}
		s.requests[key] = int64(len(s.commands) + 1)
	}
	s.commands = append(s.commands, &command{machine: machine, payload: data})
	return int64(len(s.commands)), nil
}

func (s *Store) Claim(_ context.Context, machine string) (int64, []byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, c := range s.commands {
		if c.machine == machine && !c.claimed {
			c.claimed = true
			return int64(i + 1), c.payload, nil
		}
	}
	return 0, nil, nil
}

func (s *Store) Finish(_ context.Context, id int64, output, failure string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.commands[id-1]
	c.output, c.failure, c.done = output, failure, true
	return nil
}

func (s *Store) Result(_ context.Context, id int64) (string, string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.commands[id-1]
	return c.output, c.failure, c.done, nil
}

// SearchSessions finds sessions whose title, message text or tool output contains
// the query, newest first.
func (s *Store) SearchSessions(_ context.Context, opts store.SearchOptions) ([]store.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	query := strings.ToLower(opts.Query)
	matched := map[store.Ref]bool{}
	for _, event := range s.events {
		if s.isOwnedLocked(event.ref) {
			continue
		}
		if strings.Contains(strings.ToLower(event.event.Text), query) ||
			strings.Contains(strings.ToLower(event.event.Output), query) {
			matched[event.ref] = true
		}
	}
	out := []store.Session{}
	for ref, row := range s.sessions {
		if opts.Machine != "" && row.Machine != opts.Machine {
			continue
		}
		if opts.Engine != "" && row.Engine != opts.Engine {
			continue
		}
		if opts.CWD != "" && !store.UnderDir(row.CWD, opts.CWD) {
			continue
		}
		if !matched[ref] && !strings.Contains(strings.ToLower(row.Title), query) {
			continue
		}
		out = append(out, withStatus(row))
	}
	slices.SortFunc(out, func(a, b store.Session) int { return b.Updated.Compare(a.Updated) })
	if opts.Limit > 0 && len(out) > opts.Limit {
		out = out[:opts.Limit]
	}
	return out, nil
}

// sendContent keeps caller data while removing routing details that can change
// when the same native conversation is adopted or its daemon is updated.
func sendContent(c store.Command) store.Command {
	if c.Prompt != "" {
		c.Text = c.Prompt
	}
	c.Kind, c.ID, c.CWD, c.Resume, c.Prompt, c.TurnID = "", "", "", "", "", ""
	c.Queue, c.Version = false, 0
	if len(c.Images) == 0 {
		c.Images = nil
	}
	if len(c.AttachmentIDs) == 0 {
		c.AttachmentIDs = nil
	}
	return c
}

func (s *Store) CommandReceipt(_ context.Context, ref store.Ref, key string) (store.SendReceipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.requests[ref.Machine+"\x00"+key]; ok {
		c := s.commands[id-1]
		var command store.Command
		if err := json.Unmarshal(c.payload, &command); err != nil {
			return store.SendReceipt{}, err
		}
		if command.MatchesReceipt(ref) {
			return store.CommandSendReceipt(c.output, c.failure, c.done), nil
		}
	}
	return store.SendReceipt{State: store.SendUnknown}, nil
}

func (s *Store) SessionFlags(_ context.Context, refs []store.Ref) (map[string]store.SessionFlags, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]store.SessionFlags{}
	for _, ref := range refs {
		if flags, ok := s.flags[ref.String()]; ok {
			out[ref.String()] = flags
		}
	}
	return out, nil
}

func (s *Store) SetSessionFlags(_ context.Context, changes map[string]store.SessionFlags) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.flags == nil {
		s.flags = map[string]store.SessionFlags{}
	}
	for key, change := range changes {
		old := s.flags[key]
		if change.Pin.At > old.Pin.At {
			old.Pin = change.Pin
		}
		if change.Follow.At > old.Follow.At {
			old.Follow = change.Follow
		}
		s.flags[key] = old
	}
	return nil
}

func (s *Store) SearchMessages(ctx context.Context, q store.MessageQuery) (store.MessagePage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var page store.MessagePage
	match := q.Matcher()
	for i := len(s.events) - 1; i >= 0; i-- {
		if err := ctx.Err(); err != nil {
			return page, err
		}
		e := s.events[i]
		if e.id >= q.UpperBound() || q.Machine != "" && e.ref.Machine != q.Machine || q.Engine != "" && e.ref.Engine != q.Engine || len(q.Machines) > 0 && !slices.Contains(q.Machines, e.ref.Machine) {
			continue
		}
		row, ok := s.sessions[e.ref]
		if !ok || s.isOwnedLocked(e.ref) {
			continue
		}
		match(&page, store.MessageMatch{ID: e.id, Session: withStatus(row), Role: e.event.Type, Time: e.event.Time}, e.event.Text)
		if len(page.Hits) > q.Limit {
			page.Hits = page.Hits[:q.Limit]
			page.Next = page.Hits[q.Limit-1].ID
			break
		}
	}
	return page, nil
}

func (s *Store) ReadTurnWindow(_ context.Context, ref store.Ref, before int64, tail int) (store.Transcript, error) {
	return store.TranscriptTurnWindow(s.indexTranscript(ref), before, tail)
}
