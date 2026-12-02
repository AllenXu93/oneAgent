//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"strings"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
	"github.com/AllenXu93/oneAgent/turnresult"
	"github.com/AllenXu93/oneAgent/turnreview"
)

// The attachment row goes to the sink before the transcript refers to it.
// Native file position stays the same on replay, and reconciled turn links
// can later attach it to a managed result.
func (d *daemon) uploadResultImages(ctx context.Context, sink store.Sink, row store.Session, events []store.Event) error {
	assets, ok := sink.(store.TurnResultSink)
	if !ok || len(events) == 0 {
		return nil
	}
	containsImage := false
	for _, item := range events {
		if _, images := engine.MessageParts(item.Event.MediaText()); len(images) > 0 {
			containsImage = true
			break
		}
	}
	if !containsImage {
		return nil
	}
	first, last := events[0].Offset, events[0].Offset
	for _, event := range events[1:] {
		first, last = min(first, event.Offset), max(last, event.Offset)
	}
	links, err := d.db.MediaLinks(ctx, row.Ref, first, last)
	if err != nil {
		return err
	}
	key := row.Engine + ":" + row.NativeID
	for i := range events {
		e := &events[i]
		mediaEvent := e.Event
		if link, ok := links[[2]int64{e.Offset, int64(e.Index)}]; ok {
			mediaEvent.TurnID = link.TurnID
		}
		images, err := materializeImages(ctx, d.db, row.Ref, key, row.CWD, nativeImageIdentity(e.Offset, e.Index, mediaEvent), &mediaEvent)
		if err != nil {
			return err
		}
		for _, image := range images {
			_, image, data, err := d.db.ResultAsset(ctx, key, image.ID, true)
			if err != nil {
				return err
			}
			if err = assets.PutTurnImage(ctx, store.TurnImage{Ref: row.Ref, TurnID: mediaEvent.TurnID, Asset: image, Data: data}); err != nil {
				return err
			}
		}
		e.Event.Parts = mediaEvent.Parts
	}
	return nil
}

func (d *daemon) uploadTurnSummaries(ctx context.Context, sink store.Sink) error {
	resultSink, ok := sink.(store.TurnResultSink)
	if !ok {
		return nil
	}
	if err := d.db.BackfillResultSummaries(ctx); err != nil {
		return err
	}
	pending, err := d.db.PendingResultSummaries(ctx)
	if err != nil {
		return err
	}
	q := resultQueries{d.sessions, d.db, d.resultConversations()}
	var failures []error
	for _, item := range pending {
		done, err := d.uploadTurnSummary(ctx, q, resultSink, item.Session, item.Turn)
		if errors.Is(err, store.ErrTurnResultsUnavailable) {
			return nil
		}
		if done && err == nil {
			err = d.db.ResultSummaryUploaded(ctx, item)
		}
		if err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (d *daemon) uploadTurnSummary(ctx context.Context, q resultQueries, sink store.TurnResultSink, key, turn string) (bool, error) {
	c, err := q.resolve(ctx, key)
	if errors.Is(err, session.ErrNotFound) || errors.Is(err, turnresult.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	ref := c.Ref
	ref.Machine = d.cfg.Machine
	if ref.NativeID == "" {
		if len(c.Managed) == 0 || d.cfg.Excluded(c.Managed[0].CWD) {
			return true, nil
		}
		ref = store.ManagedCompletionRef(d.cfg.Machine, c.Managed[0].Engine, c.Managed[0].ID)
	} else {
		row, err := d.db.GetSession(ctx, ref)
		if errors.Is(err, local.ErrSessionNotCollected) {
			// Completion metadata can arrive before the collector has the
			// native file. Wait for the row before publishing its results.
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if row.Owner != "" || d.cfg.Excluded(row.CWD) {
			return true, nil
		}
	}
	if _, _, err = q.conversations.snapshot(ctx, c.ID, true); err != nil {
		return false, err
	}
	summary, err := q.summary(ctx, c, turn, turnreview.Query{})
	if err != nil {
		return false, err
	}
	for _, a := range summary.Images {
		_, item, data, err := d.db.ResultAsset(ctx, c.ID, a.ID, true)
		if err != nil {
			return false, err
		}
		if !strings.HasPrefix(item.ID, "img_") {
			continue
		}
		if err = sink.PutTurnImage(ctx, store.TurnImage{Ref: ref, TurnID: turn, Asset: item, Data: data}); err != nil {
			return false, err
		}
	}
	if err = sink.PutTurnSummary(ctx, ref, turn, summary); err != nil {
		return false, err
	}
	return summary.Review.Summary.Status != turnreview.StatusPending, nil
}

func (d *daemon) uploadEarlierImages(ctx context.Context, sink store.Sink) error {
	if _, ok := sink.(store.TurnResultSink); !ok {
		return nil
	}
	if err := d.db.BackfillResultImages(ctx); err != nil {
		return err
	}
	for range 4 {
		ref, cursor, ok, err := d.db.ResultImageBackfill(ctx)
		if err != nil || !ok {
			return err
		}
		row, err := d.db.GetSession(ctx, ref)
		if err != nil || row.Owner != "" {
			if err = d.db.AdvanceResultImageBackfill(ctx, ref, cursor, true); err != nil {
				return err
			}
			continue
		}
		events, next, err := d.db.ResultImageHistory(ctx, ref, cursor)
		if err != nil {
			return err
		}
		if len(events) == 0 {
			if err = d.db.AdvanceResultImageBackfill(ctx, ref, cursor, true); err != nil {
				return err
			}
			continue
		}
		row.Machine = d.cfg.Machine
		d.managedRow(ctx, &row)
		if err = d.uploadResultImages(ctx, sink, row, events); err != nil {
			if errors.Is(err, store.ErrTurnResultsUnavailable) {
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
			if err = sink.WriteBatch(ctx, row, events); err != nil {
				return err
			}
		}
		if err = d.db.AdvanceResultImageBackfill(ctx, ref, next, len(events) < 24); err != nil {
			return err
		}
	}
	return nil
}
