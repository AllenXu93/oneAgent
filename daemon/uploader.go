//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

const (
	// uploadBatch is how many events go to the Sink at once.
	uploadBatch = 200
	// beatEvery keeps the machine online during an upload that takes long.
	beatEvery = 15 * time.Second
)

// upload sends what the local store holds that the Sink does not have yet. A failure,
// including one in opening the Sink, drops the Sink and waits longer before the next
// try. Nothing is lost: the local store only moves its upload marks after the Sink
// has taken the data.
func (d *daemon) upload(ctx context.Context) error {
	sink, err := d.connect(ctx)
	if sink == nil || err != nil {
		return err
	}
	err = d.push(ctx, sink)
	var refused sessionsRefused
	if err != nil && !errors.As(err, &refused) {
		if ctx.Err() == nil {
			d.drop(true)
		}
		return err
	}
	d.mu.Lock()
	d.wait = 0
	d.mu.Unlock()
	return err
}

// sessionsRefused means the Sink is healthy but refused some sessions. They are retried
// on the next pass, and the Sink stays open for everything else.
type sessionsRefused struct{ error }

// connect returns the open Sink, opening it if needed. It returns neither a Sink nor an
// error while waiting out a failure.
func (d *daemon) connect(ctx context.Context) (store.Sink, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sink != nil {
		return d.sink, nil
	}
	if time.Now().Before(d.retryAt) {
		return nil, nil
	}
	sink, err := d.open(ctx)
	if err == nil && d.cfg.Remote.AcceptCommands {
		if _, ok := sink.(store.CommandSource); !ok {
			closeSink(sink)
			err = errors.New("accept_commands needs a backend that can queue commands")
		}
	}
	if err != nil {
		d.fail()
		return nil, err
	}
	d.sink, d.lastBeat = sink, time.Time{}
	return sink, nil
}

// fail sets the time of the next try. The caller holds d.mu.
func (d *daemon) fail() {
	d.wait = min(max(d.wait*2, d.retryMin), d.retryMax)
	d.retryAt = time.Now().Add(d.wait)
}

// drop closes the Sink. After a failure the next upload opens it again, later than the
// last time; without one the daemon is ending.
func (d *daemon) drop(failed bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sink == nil {
		return
	}
	closeSink(d.sink)
	d.sink = nil
	if failed {
		d.fail()
	}
}

func closeSink(sink store.Sink) {
	switch c := sink.(type) {
	case interface{ Close() }:
		c.Close()
	case io.Closer:
		_ = c.Close()
	}
}

// beat tells the Sink this machine is online, at most every beatEvery.
func (d *daemon) beat(ctx context.Context, sink store.Sink) error {
	if time.Since(d.lastBeat) < beatEvery {
		return nil
	}
	if err := sink.Heartbeat(ctx, d.cfg.Machine); err != nil {
		return err
	}
	d.lastBeat = time.Now()
	return nil
}

// push runs one upload pass. Deletes go first, so that a replaced or excluded session
// is cleared before its new content arrives.
func (d *daemon) push(ctx context.Context, sink store.Sink) error {
	d.lastBeat = time.Time{}
	if err := d.beat(ctx, sink); err != nil {
		return err
	}
	outbox, err := d.db.Outbox(ctx)
	if err != nil {
		return err
	}
	for _, del := range outbox {
		if err = sink.DeleteSession(ctx, store.Ref{Machine: d.cfg.Machine, Engine: del.Engine, NativeID: del.NativeID}); err != nil {
			return err
		}
		if err = d.db.Deleted(ctx, del); err != nil {
			return err
		}
	}
	dirty, err := d.db.Dirty(ctx)
	if err != nil {
		return err
	}
	// One session the Sink refuses must not hold back the others. If the Sink itself is
	// gone, the heartbeat fails too and the pass ends.
	var rejected []error
	for _, item := range dirty {
		if err = d.pushSession(ctx, sink, item); err != nil {
			if ctx.Err() != nil {
				return err
			}
			if beatErr := sink.Heartbeat(ctx, d.cfg.Machine); beatErr != nil {
				return errors.Join(err, beatErr)
			}
			rejected = append(rejected, fmt.Errorf("%s/%s: %w", item.Key.Engine, item.Key.NativeID, err))
		}
	}
	info, text, err := d.db.PendingInfo(ctx)
	if err != nil {
		return err
	}
	if text != "" {
		if err = sink.WriteMachine(ctx, d.cfg.Machine, info); err != nil {
			return err
		}
		if err = d.db.InfoUploaded(ctx, text); err != nil {
			return err
		}
	}
	if cs, ok := sink.(store.CompletionSink); ok {
		if err := d.db.UploadCompletions(ctx, cs); err != nil && !errors.Is(err, store.ErrNotificationsUnavailable) {
			rejected = append(rejected, err)
		}
	}
	if cs, ok := sink.(store.CompletionLinkSink); ok {
		if err := d.db.UploadCompletionLinks(ctx, cs); err != nil && !errors.Is(err, store.ErrNotificationsUnavailable) {
			rejected = append(rejected, err)
		}
	}
	if err = d.uploadEarlierImages(ctx, sink); err != nil && ctx.Err() == nil {
		rejected = append(rejected, err)
	}
	if err = d.uploadTurnSummaries(ctx, sink); err != nil && ctx.Err() == nil {
		rejected = append(rejected, err)
	}
	if len(rejected) > 0 {
		return sessionsRefused{errors.Join(rejected...)}
	}
	return nil
}

// managedRow puts what a session oneagent runs asks for into the row a Sink
// reads. The collected model is the name the CLI's file last reported, and a
// gateway or router can resolve an alias to a different name on every call:
// uploading that would make a phone or window see the model change by itself.
func (d *daemon) managedRow(ctx context.Context, row *store.Session) {
	if row.ManagedID == "" {
		return
	}
	s, err := d.sessions.Get(ctx, row.ManagedID)
	if err != nil {
		return
	}
	if s.Name != "" {
		row.CustomTitle = s.Name
	}
	if row.Title == "" {
		row.Title = s.Title
	}
	if s.Model != "" {
		row.Model = s.Model
	}
	if s.Effort != "" {
		row.Effort = s.Effort
	}
}

// pushSession sends a session's row with its new events, a batch at a time. A session
// with an owner sends its row alone: its content is kept elsewhere.
func (d *daemon) pushSession(ctx context.Context, sink store.Sink, item local.Dirty) error {
	item.Row.TitleSynced = true
	d.managedRow(ctx, &item.Row)
	if at, ok := nativeActivityAfterFailure(ctx, d.db, d.sessions, []store.Session{item.Row})[item.Key]; ok {
		// The native conversation resumed. Let the gateway infer its current
		// status from the file state and activity instead of the old run.
		item.Row.Updated, item.Row.Status, item.Row.IncompleteReason = at, "", ""
	}
	uploaded := item.Uploaded
	for {
		var events []store.Event
		last := uploaded
		if item.Row.Owner == "" {
			var err error
			if events, last, err = d.db.EventsAfter(ctx, item.Key, uploaded, uploadBatch); err != nil {
				return err
			}
		}
		if err := d.uploadResultImages(ctx, sink, item.Row, events); err != nil && !errors.Is(err, store.ErrTurnResultsUnavailable) {
			return err
		}
		if err := sink.WriteBatch(ctx, item.Row, events); err != nil {
			return err
		}
		more := len(events) == uploadBatch
		if err := d.db.Uploaded(ctx, item, last, !more); err != nil {
			return err
		}
		if !more {
			return nil
		}
		uploaded = last
		if err := d.beat(ctx, sink); err != nil {
			return err
		}
	}
}
