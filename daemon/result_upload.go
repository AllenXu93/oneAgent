//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/pkg/turnreview"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

// The attachment row goes to the sink before the transcript refers to it.
// Native file position stays the same on replay, and reconciled turn links
// can later attach it to a managed result.
func (d *daemon) uploadResultImages(ctx context.Context, sink store.Sink, row store.Session, events []store.Event, srcGen int64) (bool, bool, error) {
	assets, ok := sink.(store.TurnResultSink)
	if !ok || len(events) == 0 {
		return false, false, nil
	}
	containsImage := false
	for _, item := range events {
		ev := item.Event
		ev.Type = engine.NormalizeType(ev.Type)
		if _, images := engine.MessageParts(ev.MediaText()); len(images) > 0 {
			containsImage = true
			break
		}
	}
	if !containsImage {
		return false, false, nil
	}
	first, last := events[0].Offset, events[0].Offset
	for _, event := range events[1:] {
		first, last = min(first, event.Offset), max(last, event.Offset)
	}
	links, err := d.db.MediaLinks(ctx, row.Ref, first, last)
	if err != nil {
		return false, false, err
	}
	key := row.Engine + ":" + row.NativeID
	policy := newResultImagePolicy(row.CWD, d.root, d.cfg)
	convCWDs := map[string]string{}
	convCWD := func(conv, runID string) string {
		cacheKey := conv + "\x00" + runID
		if cwd, ok := convCWDs[cacheKey]; ok {
			return cwd
		}
		cwd := ""
		if d.sessions != nil {
			if runID != "" {
				if ms, err := d.sessions.Get(ctx, runID); err == nil {
					cwd = ms.CWD
				}
			} else if conv != "" {
				if c, err := resolveConversation(ctx, d.sessions, d.db, conv); err == nil && len(c.Managed) > 0 {
					// Only report a conversation-level CWD when every managed run
					// in the conversation ran in the same working directory.
					common := ""
					ambiguous := false
					for _, run := range c.Managed {
						if run.CWD == "" {
							ambiguous = true
							break
						}
						clean := filepath.Clean(run.CWD)
						if common == "" {
							common = clean
						} else if common != clean {
							ambiguous = true
							break
						}
					}
					if !ambiguous {
						cwd = common
					}
				}
			}
		}
		convCWDs[cacheKey] = cwd
		return cwd
	}
	mixedCWD := false
	if d.sessions != nil && row.CWD != "" {
		cleanRowCWD := filepath.Clean(row.CWD)
		for _, lookupKey := range []string{row.ManagedID, key} {
			if lookupKey == "" {
				continue
			}
			if c, cerr := resolveConversation(ctx, d.sessions, d.db, lookupKey); cerr == nil && len(c.Managed) > 0 {
				for _, run := range c.Managed {
					if run.CWD != "" && filepath.Clean(run.CWD) != cleanRowCWD {
						mixedCWD = true
						break
					}
				}
				break
			}
		}
	}
	sentMissing := false
	hadOldReplica := false
	for i := range events {
		e := &events[i]
		mediaEvent := e.Event
		mediaEvent.Type = engine.NormalizeType(mediaEvent.Type)
		if link, ok := links[[2]int64{e.Offset, int64(e.Index)}]; ok {
			mediaEvent.TurnID = link.TurnID
		}
		_, nativeImgs := engine.MessageParts(mediaEvent.MediaText())
		exactSource, _ := nativeSourceKey(e.Offset, e.Index, e.Event)
		opts := imageMaterializeOptions{
			guardNativeGen:         srcGen >= 0 && row.NativeID != "",
			nativeGen:              srcGen,
			rejectUnpinnedRelative: mixedCWD,
			storedFallback: func(imageIndex int, occurrenceID, sourceURL string, requireSourceMatch bool) (turnresult.Asset, []byte, string, bool, error) {
				return d.db.StoredNativeImageAsset(ctx, row.Ref, row.ManagedID, row.CWD, exactSource, nativeImgs, imageIndex, occurrenceID, sourceURL, requireSourceMatch, convCWD)
			},
		}
		images, _, err := materializeImages(ctx, d.db, key, row.Ref, policy, nativeImageIdentity(e.Offset, e.Index, mediaEvent), &mediaEvent, opts)
		if err != nil {
			return false, false, err
		}
		for _, image := range images {
			if srcGen >= 0 && row.NativeID != "" {
				curGen, curOwner, excluded, pendingDelete, gerr := d.db.NativeUploadState(ctx, row.Ref)
				if gerr != nil {
					return sentMissing, hadOldReplica, gerr
				}
				if excluded || curOwner != "" || pendingDelete || curGen != srcGen {
					return sentMissing, hadOldReplica, local.ErrConversationChanged
				}
			}
			_, image, data, err := d.db.ResultAsset(ctx, key, image.ID, true)
			if err != nil {
				return false, false, err
			}
			if image.Status != "ready" {
				sentMissing = true
			}
			var imgRev int64
			if mediaEvent.TurnID != "" {
				imgRev, err = d.db.NextResultSummaryRevision(ctx, row.Ref.String(), mediaEvent.TurnID)
				if err != nil {
					return false, false, err
				}
			}
			if err = assets.PutTurnImage(ctx, store.TurnImage{
				Ref:              row.Ref,
				TurnID:           mediaEvent.TurnID,
				Asset:            image,
				Data:             data,
				SourceGeneration: max(srcGen, 0),
				SourceCWD:        d.assetSourceCWD(ctx, key, image.ID, row.CWD, !mixedCWD),
				SummaryRevision:  imgRev,
			}); err != nil {
				var staleRev *store.StaleSummaryRevisionError
				if errors.As(err, &staleRev) && mediaEvent.TurnID != "" {
					_ = d.db.RebaseResultSummaryRevision(ctx, row.Ref.String(), mediaEvent.TurnID, staleRev.CurrentRevision)
					return sentMissing, hadOldReplica, local.ErrConversationChanged
				}
				if errors.Is(err, store.ErrTurnResultsUnavailable) {
					return sentMissing, true, err
				}
				return false, false, err
			}
			if !sinkSupportsImageRepair(sink) || !sinkSupportsSummaryRevision(sink) {
				hadOldReplica = true
			}
		}
		e.Event.Parts = mediaEvent.Parts
	}
	return sentMissing, hadOldReplica, nil
}

func (d *daemon) assetSourceCWD(ctx context.Context, sessionKey, assetID, fallbackCWD string, allowFallback bool) string {
	if _, _, _, _, storedSource, err := d.db.ResultAssetMeta(ctx, sessionKey, assetID); err == nil && storedSource != "" {
		if pinnedCWD, _, ok := local.RelativeSourceCWD(storedSource); ok && pinnedCWD != "" {
			return pinnedCWD
		}
		if !store.IsRelativeImageSource(storedSource) {
			return ""
		}
		if !allowFallback {
			return ""
		}
	} else if !allowFallback {
		return ""
	}
	return fallbackCWD
}

func sinkSupportsImageRepair(sink any) bool {
	if cap, ok := sink.(store.ImageRepairCapable); ok {
		return cap.SupportsCorruptImageRepair()
	}
	return true
}

func sinkSupportsSummaryRevision(sink any) bool {
	if cap, ok := sink.(store.SummaryRevisionCapable); ok {
		return cap.SupportsSummaryRevision()
	}
	return true
}

// Only the upload loop touches these timers. Live events and each backfill
// queue have independent delivery paths, even on the same gateway.
type resultRetry struct {
	delay time.Duration
	next  time.Time
}

func (r *resultRetry) unavailable(now time.Time) {
	r.delay = min(max(2*r.delay, uploadRetry), 15*time.Minute)
	r.next = now.Add(r.delay)
}

func (d *daemon) uploadTurnSummaries(ctx context.Context, sink store.Sink) error {
	resultSink, ok := sink.(store.TurnResultSink)
	if !ok {
		return nil
	}
	if d.bus != nil && time.Now().Before(d.summaryRetry.next) {
		return nil
	}
	if err := d.db.BackfillResultSummaries(ctx); err != nil {
		return err
	}
	if err := d.db.SyncWorkspaceImageBackfill(ctx, workspacePolicyFingerprint(d.root, d.cfg), sinkSupportsImageRepair(sink)); err != nil {
		return err
	}
	var failures []error
	if err := d.requeueReadyMissingSummaries(ctx); err != nil {
		if ctx.Err() != nil {
			return err
		}
		failures = append(failures, err)
	}
	pending, err := d.db.PendingResultSummaries(ctx)
	if err != nil {
		return err
	}
	q := resultQueries{d.sessions, d.db, d.resultConversations()}
	var retry bool
	for _, item := range pending {
		if err := ctx.Err(); err != nil {
			return err
		}
		done, hadOldReplica, err := d.uploadTurnSummary(ctx, q, resultSink, item.Session, item.Turn)
		if errors.Is(err, store.ErrTurnResultsUnavailable) {
			retry = true
			break
		}
		retry = retry || hadOldReplica
		if done && err == nil && !hadOldReplica {
			err = d.db.ResultSummaryUploaded(ctx, item)
		}
		if err != nil {
			failures = append(failures, err)
		}
	}
	if retry {
		d.summaryRetry.unavailable(time.Now())
	} else {
		d.summaryRetry = resultRetry{}
	}
	return errors.Join(failures...)
}

func (d *daemon) uploadTurnSummary(ctx context.Context, q resultQueries, sink store.TurnResultSink, key, turn string) (bool, bool, error) {
	clearMissing := func(canonicalKey string) {
		_ = d.db.MarkResultSummaryMissingImages(ctx, key, turn, false, 0)
		if canonicalKey != "" && canonicalKey != key {
			_ = d.db.MarkResultSummaryMissingImages(ctx, canonicalKey, turn, false, 0)
		}
		d.recordMissingSummaryProbes(ctx, key, canonicalKey, turn, 0, 0, nil, nil, nil)
	}
	c, err := q.resolve(ctx, key)
	if errors.Is(err, session.ErrNotFound) || errors.Is(err, turnresult.ErrNotFound) {
		clearMissing("")
		return true, false, nil
	}
	if err != nil {
		return false, false, err
	}
	ref := c.Ref
	ref.Machine = d.cfg.Machine
	sourceCWD := ""
	if ref.NativeID == "" {
		if len(c.Managed) == 0 || d.cfg.Excluded(c.Managed[0].CWD) {
			clearMissing(c.ID)
			return true, false, nil
		}
		sourceCWD = c.Managed[0].CWD
		ref = store.ManagedCompletionRef(d.cfg.Machine, c.Managed[0].Engine, c.Managed[0].ID)
	} else {
		row, err := d.db.GetSession(ctx, ref)
		if errors.Is(err, local.ErrSessionNotCollected) {
			// GetSession filters excluded=0; inspect NativeUploadState and
			// linked managed CWD so excluded or owned-elsewhere sessions do not
			// remain stuck waiting for collection forever.
			if _, owner, excluded, _, uerr := d.db.NativeUploadState(ctx, ref); uerr == nil && (excluded || owner != "") {
				if excluded {
					clearMissing(c.ID)
				}
				return true, false, nil
			}
			if len(c.Managed) > 0 && d.cfg.Excluded(c.Managed[len(c.Managed)-1].CWD) {
				clearMissing(c.ID)
				return true, false, nil
			}
			// Completion metadata can arrive before the collector has the
			// native file. Wait for the row before publishing its results.
			return false, false, nil
		}
		if err != nil {
			return false, false, err
		}
		if d.cfg.Excluded(row.CWD) {
			clearMissing(c.ID)
			return true, false, nil
		}
		if row.Owner != "" {
			return true, false, nil
		}
		sourceCWD = row.CWD
	}
	var preSnapshotProbes map[string]missingFileProbe
	var preWorkerProbes []missingFileProbe
	var snapProbes map[string]missingFileProbe
	var summary turnresult.Reply
	hadOldReplica := false
	for attempt := range 2 {
		preSnapshotProbes = nil
		if paths, _, _, _, perr := d.missingSummaryState(ctx, c.ID, turn); perr == nil && len(paths) > 0 {
			preSnapshotProbes = make(map[string]missingFileProbe, len(paths))
			for _, p := range paths {
				preSnapshotProbes[p] = probeMissingFile(p)
			}
		}
		preWorkerProbes = probeFiles(d.workerEventPaths(c))
		var srcGen int64
		if c.Ref.NativeID != "" {
			stable := false
			for range 2 {
				g1, owner1, excl1, pend1, gerr := d.db.NativeUploadState(ctx, c.Ref)
				if errors.Is(gerr, local.ErrConversationChanged) {
					return false, false, nil
				}
				if gerr != nil {
					return false, false, gerr
				}
				if excl1 {
					clearMissing(c.ID)
					return true, false, nil
				}
				if owner1 != "" {
					return true, false, nil
				}
				if pend1 {
					return false, false, nil
				}
				cSnap, _, serr := q.conversations.snapshot(ctx, key, true)
				if serr != nil {
					return false, false, serr
				}
				if cSnap.Ref != c.Ref {
					return false, false, nil
				}
				c = cSnap
				g2, owner2, excl2, pend2, gerr := d.db.NativeUploadState(ctx, c.Ref)
				if errors.Is(gerr, local.ErrConversationChanged) {
					return false, false, nil
				}
				if gerr != nil {
					return false, false, gerr
				}
				if excl2 {
					clearMissing(c.ID)
					return true, false, nil
				}
				if owner2 != "" {
					return true, false, nil
				}
				if pend2 {
					return false, false, nil
				}
				if g1 == g2 {
					srcGen, stable = g2, true
					break
				}
			}
			if !stable {
				return false, false, nil
			}
		} else {
			cSnap, _, serr := q.conversations.snapshot(ctx, key, true)
			if serr != nil {
				return false, false, serr
			}
			if cSnap.Ref != c.Ref {
				return false, false, nil
			}
			c = cSnap
		}
		// Capture the pre-read file probes produced by snapshot BEFORE any network
		// upload runs, so a late file created while PutTurnImage/PutTurnSummaryAt
		// is in flight is never recorded as the baseline for a missing summary.
		snapProbes = q.conversations.missingProbesFor(c.ID)
		checkNativeGen := func() (bool, error) {
			if c.Ref.NativeID == "" {
				return true, nil
			}
			curGen, curOwner, excluded, pendingDelete, gerr := d.db.NativeUploadState(ctx, c.Ref)
			if errors.Is(gerr, local.ErrConversationChanged) {
				return false, nil
			}
			if gerr != nil {
				return false, gerr
			}
			return !excluded && curOwner == "" && !pendingDelete && curGen == srcGen, nil
		}
		singleCWD := sourceCWD != ""
		if singleCWD {
			cleanBase := filepath.Clean(sourceCWD)
			for _, run := range c.Managed {
				if run.CWD != "" && filepath.Clean(run.CWD) != cleanBase {
					singleCWD = false
					break
				}
			}
		}
		summary, err = q.summary(ctx, c, turn, turnreview.Query{})
		if err != nil {
			return false, false, err
		}
		if ok, gerr := checkNativeGen(); gerr != nil || !ok {
			return false, false, gerr
		}
		summaryRev, err := d.db.NextResultSummaryRevision(ctx, ref.String(), turn)
		if err != nil {
			return false, false, err
		}
		summary.Revision = summaryRev
		hadOldReplica = false
		rebased := false
		for _, a := range summary.Images {
			if ok, gerr := checkNativeGen(); gerr != nil || !ok {
				return false, hadOldReplica, gerr
			}
			_, item, data, err := d.db.ResultAsset(ctx, c.ID, a.ID, true)
			if err != nil {
				return false, false, err
			}
			if !strings.HasPrefix(item.ID, "img_") {
				continue
			}
			if err = sink.PutTurnImage(ctx, store.TurnImage{
				Ref:              ref,
				TurnID:           turn,
				Asset:            item,
				Data:             data,
				SourceGeneration: max(srcGen, 0),
				SourceCWD:        d.assetSourceCWD(ctx, c.ID, a.ID, sourceCWD, singleCWD),
				SummaryRevision:  summaryRev,
			}); err != nil {
				var stale *store.StaleGenerationError
				if errors.As(err, &stale) && c.Ref.NativeID != "" {
					_, _ = d.db.RebaseGeneration(ctx, local.Key{Engine: c.Ref.Engine, NativeID: c.Ref.NativeID}, srcGen, stale.CurrentGeneration, stale.Owner, stale.OwnerKnown)
					return false, false, err
				}
				var staleRev *store.StaleSummaryRevisionError
				if errors.As(err, &staleRev) {
					_ = d.db.RebaseResultSummaryRevision(ctx, ref.String(), turn, staleRev.CurrentRevision)
					if attempt == 0 {
						rebased = true
						break
					}
					return false, false, err
				}
				return false, false, err
			}
			if !sinkSupportsImageRepair(sink) || !sinkSupportsSummaryRevision(sink) {
				hadOldReplica = true
			}
		}
		if rebased {
			continue
		}
		if ok, gerr := checkNativeGen(); gerr != nil || !ok {
			return false, hadOldReplica, gerr
		}
		if fs, ok := sink.(store.FencedSummarySink); ok {
			err = fs.PutTurnSummaryAt(ctx, ref, turn, summary, max(srcGen, 0))
		} else {
			err = sink.PutTurnSummary(ctx, ref, turn, summary)
		}
		if err != nil {
			var stale *store.StaleGenerationError
			if errors.As(err, &stale) && c.Ref.NativeID != "" {
				_, _ = d.db.RebaseGeneration(ctx, local.Key{Engine: c.Ref.Engine, NativeID: c.Ref.NativeID}, srcGen, stale.CurrentGeneration, stale.Owner, stale.OwnerKnown)
				return false, false, err
			}
			var staleRev *store.StaleSummaryRevisionError
			if errors.As(err, &staleRev) {
				_ = d.db.RebaseResultSummaryRevision(ctx, ref.String(), turn, staleRev.CurrentRevision)
				if attempt == 0 {
					continue
				}
				return false, false, err
			}
			return false, false, err
		}
		if !sinkSupportsSummaryRevision(sink) {
			hadOldReplica = true
		}
		break
	}
	missingCount := 0
	for _, a := range summary.Images {
		if a.Status != "ready" {
			missingCount++
		}
	}
	hasMissing := missingCount > 0
	imageSig := int64(0)
	if hasMissing {
		imageSig = local.TurnSummaryImagesSignature(summary.Images)
	}
	if err = d.db.MarkResultSummaryMissingImages(ctx, c.ID, turn, hasMissing, imageSig); err != nil {
		return false, false, err
	}
	if key != c.ID {
		_ = d.db.MarkResultSummaryMissingImages(ctx, key, turn, false, 0)
	}
	d.recordMissingSummaryProbes(ctx, key, c.ID, turn, missingCount, imageSig, snapProbes, preSnapshotProbes, preWorkerProbes)
	if hadOldReplica {
		return false, true, nil
	}
	return summary.Review.Summary.Status != turnreview.StatusPending, false, nil
}

func missingSourcePath(storedSource string) string {
	if storedSource == "" {
		return ""
	}
	if pinnedCWD, relSource, ok := local.RelativeSourceCWD(storedSource); ok {
		u, err := url.Parse(relSource)
		if err != nil || relSource == "" || (u.Scheme != "" && (u.Scheme != "file" || u.Host != "")) || u.Host != "" {
			return ""
		}
		if filepath.IsAbs(u.Path) || !filepath.IsLocal(u.Path) {
			return ""
		}
		cleanRel := filepath.Clean(u.Path)
		if pinnedCWD == "" || !filepath.IsLocal(cleanRel) {
			return ""
		}
		return filepath.Join(pinnedCWD, cleanRel)
	}
	u, err := url.Parse(storedSource)
	if err != nil || (u.Scheme != "" && (u.Scheme != "file" || u.Host != "")) || u.Host != "" {
		return ""
	}
	if !filepath.IsAbs(u.Path) {
		return ""
	}
	return filepath.Clean(u.Path)
}

type summaryMissingBaseline struct {
	images       []missingFileProbe
	missingCount int
	imageSig     int64
	workers      []missingFileProbe
}

func (d *daemon) workerEventPaths(c session.Conversation) []string {
	if d.root == "" || len(c.Managed) == 0 {
		return nil
	}
	paths := make([]string, 0, len(c.Managed))
	for _, run := range c.Managed {
		if run.ID == "" {
			continue
		}
		paths = append(paths, filepath.Join(d.root, run.ID, "events.jsonl"))
	}
	return paths
}

func probeFiles(paths []string) []missingFileProbe {
	if len(paths) == 0 {
		return nil
	}
	probes := make([]missingFileProbe, 0, len(paths))
	for _, p := range paths {
		probes = append(probes, probeMissingFile(p))
	}
	return probes
}

func probesEqual(a, b []missingFileProbe) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (d *daemon) missingSummaryState(ctx context.Context, sessionKey, turn string) ([]string, int, int64, bool, error) {
	sources, missingCount, imageSig, hasEvents, err := d.db.ResultTurnMissingState(ctx, sessionKey, turn)
	if err != nil || len(sources) == 0 {
		return nil, missingCount, imageSig, hasEvents, err
	}
	seen := map[string]struct{}{}
	paths := make([]string, 0, len(sources))
	for _, src := range sources {
		p := missingSourcePath(src)
		if p == "" {
			continue
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		paths = append(paths, p)
	}
	return paths, missingCount, imageSig, hasEvents, nil
}

func (d *daemon) recordMissingSummaryProbes(ctx context.Context, rawKey, canonicalKey, turn string, missingCount int, imageSig int64, snapProbes, preSnapshotProbes map[string]missingFileProbe, preWorkerProbes []missingFileProbe) {
	hasMissing := missingCount > 0
	var baseline summaryMissingBaseline
	if hasMissing && canonicalKey != "" {
		baseline.missingCount = missingCount
		baseline.imageSig = imageSig
		baseline.workers = preWorkerProbes
		if paths, _, _, _, err := d.missingSummaryState(ctx, canonicalKey, turn); err == nil {
			baseline.images = make([]missingFileProbe, 0, len(paths))
			for _, p := range paths {
				if sp, ok := snapProbes[p]; ok {
					baseline.images = append(baseline.images, sp)
				} else if pp, ok := preSnapshotProbes[p]; ok {
					baseline.images = append(baseline.images, pp)
				} else {
					// Conservative baseline: treat unknown pre-upload paths as
					// absent so a file that appeared during upload triggers retry.
					baseline.images = append(baseline.images, missingFileProbe{path: p})
				}
			}
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !hasMissing {
		if canonicalKey != "" {
			delete(d.summaryMissingProbes, canonicalKey+"\x00"+turn)
		}
		if rawKey != "" && rawKey != canonicalKey {
			delete(d.summaryMissingProbes, rawKey+"\x00"+turn)
		}
		return
	}
	if d.summaryMissingProbes == nil {
		d.summaryMissingProbes = map[string]summaryMissingBaseline{}
	}
	if canonicalKey != "" {
		d.summaryMissingProbes[canonicalKey+"\x00"+turn] = baseline
	}
	if rawKey != "" && rawKey != canonicalKey {
		delete(d.summaryMissingProbes, rawKey+"\x00"+turn)
	}
}

func (d *daemon) requeueReadyMissingSummaries(ctx context.Context) error {
	missing, err := d.db.MissingImageSummaries(ctx)
	if err != nil || len(missing) == 0 {
		return err
	}
	var conv *Conversations
	var failures []error
	pruneMissing := func(rawKey, canonicalKey, turn string) {
		_ = d.db.MarkResultSummaryMissingImages(ctx, rawKey, turn, false, 0)
		if canonicalKey != "" && canonicalKey != rawKey {
			_ = d.db.MarkResultSummaryMissingImages(ctx, canonicalKey, turn, false, 0)
		}
		d.recordMissingSummaryProbes(ctx, rawKey, canonicalKey, turn, 0, 0, nil, nil, nil)
	}
	// MissingImageSummaries is ordered by session and turn. Resume by key
	// because entries may have appeared or disappeared between passes.
	start := 0
	for start < len(missing) && (missing[start].Session < d.nextMissing.Session ||
		missing[start].Session == d.nextMissing.Session && missing[start].Turn < d.nextMissing.Turn) {
		start++
	}
	d.nextMissing = local.ResultPending{}
	for i := range missing {
		item := missing[(start+i)%len(missing)]
		if i > 0 && i%8 == 0 && len(d.uploadWake) > 0 {
			d.nextMissing = item
			break
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		lookupKey := item.Session
		var workerPaths []string
		nativeCollected := false
		if d.sessions != nil {
			c, cerr := resolveConversation(ctx, d.sessions, d.db, item.Session)
			if errors.Is(cerr, session.ErrNotFound) || errors.Is(cerr, turnresult.ErrNotFound) {
				pruneMissing(item.Session, "", item.Turn)
				continue
			}
			if cerr != nil {
				if ctx.Err() != nil {
					return cerr
				}
				failures = append(failures, cerr)
				continue
			}
			lookupKey = c.ID
			workerPaths = d.workerEventPaths(c)
			if c.Ref.NativeID == "" {
				if len(c.Managed) == 0 || d.cfg.Excluded(c.Managed[0].CWD) {
					pruneMissing(item.Session, c.ID, item.Turn)
					continue
				}
			} else {
				discard := false
				ownedElsewhere := false
				if _, owner, excluded, _, uerr := d.db.NativeUploadState(ctx, c.Ref); uerr == nil {
					if excluded {
						discard = true
					} else if owner != "" {
						ownedElsewhere = true
					}
				}
				if !discard && !ownedElsewhere {
					if row, rerr := d.db.GetSession(ctx, c.Ref); rerr == nil {
						nativeCollected = true
						if d.cfg.Excluded(row.CWD) {
							discard = true
						} else if row.Owner != "" {
							ownedElsewhere = true
						}
					} else if errors.Is(rerr, local.ErrSessionNotCollected) {
						if len(c.Managed) == 0 || d.cfg.Excluded(c.Managed[len(c.Managed)-1].CWD) {
							discard = true
						}
					}
				}
				if discard {
					pruneMissing(item.Session, c.ID, item.Turn)
					continue
				}
				if ownedElsewhere {
					// Ownership takeover is reversible via SetOwner(""); keep
					// summary-missing intact so recovery resumes on handback.
					continue
				}
			}
		}
		pk := lookupKey + "\x00" + item.Turn
		d.mu.Lock()
		prev, known := d.summaryMissingProbes[pk]
		if !known && lookupKey != item.Session {
			prev, known = d.summaryMissingProbes[item.Session+"\x00"+item.Turn]
		}
		d.mu.Unlock()

		workerProbes := probeFiles(workerPaths)
		workersChanged := known && !probesEqual(workerProbes, prev.workers)

		paths, missingCount, imageSig, hasEvents, perr := d.missingSummaryState(ctx, lookupKey, item.Turn)
		if perr != nil {
			if ctx.Err() != nil {
				return perr
			}
			failures = append(failures, perr)
			continue
		}
		snapshotOK := false
		if len(workerPaths) > 0 && (workersChanged || !known) {
			if conv == nil {
				conv = d.resultConversations()
			}
			if cSnap, _, serr := conv.snapshot(ctx, item.Session, true); serr != nil {
				if ctx.Err() != nil {
					return serr
				}
				if errors.Is(serr, session.ErrNotFound) || errors.Is(serr, turnresult.ErrNotFound) {
					pruneMissing(item.Session, lookupKey, item.Turn)
					continue
				}
				if !errors.Is(serr, local.ErrSessionNotCollected) {
					// Isolate corrupt worker logs so other healthy sessions'
					// summaries still reconcile and upload.
					failures = append(failures, serr)
					continue
				}
			} else {
				snapshotOK = true
				if cSnap.ID != "" {
					lookupKey = cSnap.ID
					pk = lookupKey + "\x00" + item.Turn
				}
				paths, missingCount, imageSig, hasEvents, perr = d.missingSummaryState(ctx, lookupKey, item.Turn)
				if perr != nil {
					if ctx.Err() != nil {
						return perr
					}
					failures = append(failures, perr)
					continue
				}
			}
		}

		var prevImgByPath map[string]missingFileProbe
		if known && len(prev.images) > 0 {
			prevImgByPath = make(map[string]missingFileProbe, len(prev.images))
			for _, p := range prev.images {
				prevImgByPath[p.path] = p
			}
		}
		shouldQueue := false
		if !hasEvents && (snapshotOK || (len(workerPaths) == 0 && nativeCollected)) {
			// The turn no longer exists in this conversation (for example a
			// resumed run directory containing the turn was deleted while the
			// first run remains); queue an empty summary upload to clear both
			// gateway and outbox.
			shouldQueue = true
		}
		if hasEvents && missingCount == 0 {
			shouldQueue = true
		}
		if hasEvents && (imageSig != item.Stamp || (known && prev.imageSig != 0 && imageSig != prev.imageSig)) {
			shouldQueue = true
		}
		if known && hasEvents && missingCount != prev.missingCount {
			shouldQueue = true
		}
		nextImages := make([]missingFileProbe, 0, len(paths))
		curPathSet := make(map[string]struct{}, len(paths))
		for _, p := range paths {
			curPathSet[p] = struct{}{}
			cur := probeMissingFile(p)
			nextImages = append(nextImages, cur)
			if old, ok := prevImgByPath[p]; ok {
				if cur != old {
					shouldQueue = true
				}
			} else if cur.exists && cur.mode.IsRegular() && cur.size > 0 {
				shouldQueue = true
			}
		}
		if known {
			for _, old := range prev.images {
				if _, ok := curPathSet[old.path]; !ok {
					shouldQueue = true
					break
				}
			}
		}
		if shouldQueue {
			if err := d.db.QueueResultSummary(ctx, item.Session, item.Turn); err != nil {
				if ctx.Err() != nil {
					return err
				}
				failures = append(failures, err)
				continue
			}
		}
		nextBaseline := summaryMissingBaseline{
			images:       nextImages,
			missingCount: missingCount,
			imageSig:     imageSig,
			workers:      workerProbes,
		}
		if !shouldQueue && (!known || workersChanged || !probesEqual(nextImages, prev.images) || missingCount != prev.missingCount || imageSig != prev.imageSig) {
			d.mu.Lock()
			if d.summaryMissingProbes == nil {
				d.summaryMissingProbes = map[string]summaryMissingBaseline{}
			}
			d.summaryMissingProbes[pk] = nextBaseline
			d.mu.Unlock()
		}
	}
	return errors.Join(failures...)
}

func (d *daemon) uploadEarlierImages(ctx context.Context, sink store.Sink) error {
	if _, ok := sink.(store.TurnResultSink); !ok {
		return nil
	}
	if d.bus != nil && time.Now().Before(d.imageRetry.next) {
		return nil
	}
	if err := d.db.BackfillResultImages(ctx); err != nil {
		return err
	}
	if err := d.db.SyncWorkspaceImageBackfill(ctx, workspacePolicyFingerprint(d.root, d.cfg), sinkSupportsImageRepair(sink)); err != nil {
		return err
	}
	for range 4 {
		ref, cursor, gen, ok, err := d.db.ResultImageBackfill(ctx)
		if err != nil || !ok {
			if err == nil {
				d.imageRetry = resultRetry{}
			}
			return err
		}
		row, rowGen, err := d.db.GetSessionWithGen(ctx, ref)
		if err != nil || row.Owner != "" {
			if err = d.db.AdvanceResultImageBackfill(ctx, ref, cursor, gen, true); err != nil {
				return err
			}
			continue
		}
		curGen, curOwner, excluded, pendingDelete, err := d.db.NativeUploadState(ctx, ref)
		if err != nil {
			if errors.Is(err, local.ErrConversationChanged) {
				return nil
			}
			return err
		}
		if excluded || curOwner != "" {
			if err = d.db.AdvanceResultImageBackfill(ctx, ref, cursor, gen, true); err != nil {
				return err
			}
			continue
		}
		if pendingDelete || curGen != rowGen {
			return nil
		}
		events, next, srcGen, eventCWD, err := d.db.ResultImageHistoryWithGen(ctx, ref, cursor)
		if err != nil {
			return err
		}
		curGen, curOwner, excluded, pendingDelete, err = d.db.NativeUploadState(ctx, ref)
		if err != nil {
			if errors.Is(err, local.ErrConversationChanged) {
				return nil
			}
			return err
		}
		if excluded || curOwner != "" {
			if err = d.db.AdvanceResultImageBackfill(ctx, ref, cursor, gen, true); err != nil {
				return err
			}
			continue
		}
		if pendingDelete || curGen != rowGen {
			return nil
		}
		if len(events) == 0 {
			if err = d.db.AdvanceResultImageBackfill(ctx, ref, cursor, gen, true); err != nil {
				return err
			}
			continue
		}
		if srcGen != rowGen || (eventCWD != "" && eventCWD != row.CWD) {
			return nil
		}
		row.Machine = d.cfg.Machine
		d.managedRow(ctx, &row)
		_, hadOldReplica, err := d.uploadResultImages(ctx, sink, row, events, srcGen)
		if err != nil {
			var stale *store.StaleGenerationError
			if errors.As(err, &stale) {
				_, _ = d.db.RebaseGeneration(ctx, local.Key{Engine: ref.Engine, NativeID: ref.NativeID}, srcGen, stale.CurrentGeneration, stale.Owner, stale.OwnerKnown)
				return nil
			}
			if errors.Is(err, store.ErrTurnResultsUnavailable) {
				d.imageRetry.unavailable(time.Now())
				return nil
			}
			if errors.Is(err, local.ErrConversationChanged) {
				return nil
			}
			return err
		}
		changed := false
		for _, e := range events {
			if len(e.Event.Parts) > 0 {
				changed = true
				break
			}
		}
		if changed {
			curGen, curOwner, excluded, pendingDelete, gerr := d.db.NativeUploadState(ctx, ref)
			if gerr != nil {
				if errors.Is(gerr, local.ErrConversationChanged) {
					return nil
				}
				return gerr
			}
			if excluded || curOwner != "" || pendingDelete || curGen != srcGen {
				return nil
			}
			row.SourceGeneration = max(srcGen, 0)
			if err = sink.WriteBatch(ctx, row, events); err != nil {
				var stale *store.StaleGenerationError
				if errors.As(err, &stale) {
					_, _ = d.db.RebaseGeneration(ctx, local.Key{Engine: ref.Engine, NativeID: ref.NativeID}, srcGen, stale.CurrentGeneration, stale.Owner, stale.OwnerKnown)
					return nil
				}
				return err
			}
		}
		if hadOldReplica {
			// At least one PutTurnImage in this batch hit an older gateway
			// replica that does not advertise full image-repair and
			// summary-revision support; leave the backfill cursor intact so a
			// later push retries against an upgraded replica.
			d.imageRetry.unavailable(time.Now())
			return nil
		}
		d.imageRetry = resultRetry{}
		if err = d.db.AdvanceResultImageBackfill(ctx, ref, next, gen, len(events) < 24); err != nil {
			return err
		}
	}
	return nil
}
