//go:build darwin || linux

package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

type retryResultSink struct {
	store.Sink
	images, summaries    int
	imageErr, summaryErr error
}

func (s *retryResultSink) PutTurnImage(context.Context, store.TurnImage) error {
	s.images++
	return s.imageErr
}

func (s *retryResultSink) PutTurnSummary(context.Context, store.Ref, string, turnresult.Reply) error {
	s.summaries++
	return s.summaryErr
}

func TestResultRetryLeavesLiveMessagesAlone(t *testing.T) {
	d := newMachine(t, nil, "mac").d
	d.bus = newBus()
	ctx := t.Context()
	backend := memstore.New()
	sink := &retryResultSink{Sink: backend}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	commit := func(id, text string) {
		t.Helper()
		check(d.db.Commit(ctx, local.Key{Engine: "codex", NativeID: id}, local.Step{
			Path: id, Meta: engine.SessionMeta{CWD: d.root}, Complete: true, Size: 1, Offset: 1,
			Events: []store.Event{{Event: engine.Event{Type: engine.TypeUser, Text: text, TurnID: "turn_000000000000000000000001"}}},
		}))
	}
	commit("old", "![image](missing.png)")
	commit("summary", "summary")
	check(d.push(ctx, sink))
	check(d.db.BumpResultImageBackfill(ctx, store.Ref{Engine: "codex", NativeID: "old"}))
	check(d.db.QueueResultSummary(ctx, "codex:summary", "turn_000000000000000000000001"))
	sink.images, sink.summaries = 0, 0
	sink.imageErr, sink.summaryErr = store.ErrTurnResultsUnavailable, store.ErrTurnResultsUnavailable
	check(d.push(ctx, sink))
	if sink.images != 1 || sink.summaries != 1 {
		t.Fatalf("initial attempts: image %d summary %d", sink.images, sink.summaries)
	}
	commit("live", "new message")
	for range 3 {
		check(d.push(ctx, sink))
	}
	events, _, err := backend.ReadEvents(ctx, store.Ref{Machine: "mac", Engine: "codex", NativeID: "live"}, 0, 0)
	check(err)
	if len(events) != 1 || events[0].Text != "new message" {
		t.Fatalf("live message not delivered: %+v", events)
	}
	if sink.images != 1 || sink.summaries != 1 {
		t.Fatalf("unrelated wakes retried image %d summary %d", sink.images, sink.summaries)
	}

	// Only the summary retry is due. A recovered endpoint can drain independently.
	sink.summaryErr = nil
	d.summaryRetry.next = time.Time{}
	check(d.push(ctx, sink))
	pending, err := d.db.PendingResultSummaries(ctx)
	check(err)
	if len(pending) != 0 || sink.summaries != 2 || sink.images != 1 || d.summaryRetry.delay != 0 {
		t.Fatalf("summary recovery: pending %v, summary=%d image=%d", pending, sink.summaries, sink.images)
	}
	_, _, _, ok, err := d.db.ResultImageBackfill(ctx)
	check(err)
	if !ok {
		t.Fatal("lost unconfirmed image")
	}
	sink.imageErr = nil
	d.imageRetry.next = time.Time{}
	check(d.push(ctx, sink))
	_, _, _, ok, err = d.db.ResultImageBackfill(ctx)
	check(err)
	if ok || sink.images != 2 || d.imageRetry.delay != 0 {
		t.Fatalf("image recovery pending=%v attempts=%d", ok, sink.images)
	}
}

func TestResultRetryDelay(t *testing.T) {
	var retry resultRetry
	now := time.Now()
	for _, seconds := range []int{30, 60, 120, 240, 480, 900, 900} {
		retry.unavailable(now)
		if got := retry.next.Sub(now); got != time.Duration(seconds)*time.Second {
			t.Fatalf("retry delay %s, want %ds", got, seconds)
		}
		now = retry.next
	}
}

type retryLinkSink struct {
	store.Sink
	attempts, completions int
	err                   error
}

func (s *retryLinkSink) WriteCompletion(context.Context, store.TurnCompletion) error {
	s.completions++
	return nil
}

func (s *retryLinkSink) LinkCompletionEvents(context.Context, store.CompletionLinks) error {
	s.attempts++
	return s.err
}

func TestResultRetryCompletionLinks(t *testing.T) {
	d := newMachine(t, nil, "mac").d
	d.bus = newBus()
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ref := store.Ref{Machine: "mac", Engine: "codex", NativeID: "linked"}
	const turn = "turn_000000000000000000000001"
	event := engine.Event{Type: engine.TypeAssistant, Text: "reply", TurnID: turn, Turn: 1}
	check(d.db.Commit(ctx, local.Key{Engine: ref.Engine, NativeID: ref.NativeID}, local.Step{
		Path: "linked", Meta: engine.SessionMeta{CWD: d.root}, Complete: true, Offset: 100, Size: 100,
		Events: []store.Event{{Offset: 100, Event: event}},
	}))
	tip, err := d.db.CollectedPosition(ctx, ref)
	check(err)
	save := func(id string) {
		check(d.db.SaveCompletion(ctx, store.TurnCompletion{Session: "conv", Machine: "mac", TurnID: id, FinishedAt: time.Now(), Status: "completed"}, ref.String()))
	}
	save(turn)
	_, err = d.db.PublishConversation(ctx, "conv", ref, tip, []local.ConversationEvent{{
		Sources: []string{"w/conv/1", "n/100/0/a"}, Event: event,
		NativeLink: &store.CompletionLink{Offset: 100, TurnID: turn, Turn: 1},
	}})
	check(err)
	sink := &retryLinkSink{Sink: memstore.New(), err: store.ErrNotificationsUnavailable}
	check(d.push(ctx, sink))
	save("turn_000000000000000000000002")
	check(d.push(ctx, sink))
	if sink.attempts != 1 || sink.completions != 2 {
		t.Fatalf("attempts=%d completions=%d", sink.attempts, sink.completions)
	}
	sink.err = nil
	d.bus = nil // a one-shot sync can probe immediately
	check(d.push(ctx, sink))
	check(d.push(ctx, sink))
	if sink.attempts != 2 {
		t.Fatalf("after recovery attempts=%d", sink.attempts)
	}
}
