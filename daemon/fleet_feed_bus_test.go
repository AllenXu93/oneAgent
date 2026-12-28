//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"testing"
	"time"
)

func localBuiltAt(f *Fleet) time.Time {
	f.localMu.Lock()
	defer f.localMu.Unlock()
	return f.localAt
}

// A transcript notice wakes windows following that conversation, but the list
// feed keeps its cached build: the rows did not change. A list notice rebuilds
// them.
func TestFollowListLocalIgnoresTranscriptOnlyNotices(t *testing.T) {
	f, _ := newTestFleet(t, nil)
	f.bus = newBus()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	first := make(chan struct{}, 1)
	go func() {
		_ = f.FollowList(ctx, FleetSourceLocal, func(FleetFeedMessage) error {
			select {
			case first <- struct{}{}:
			default:
			}
			return nil
		})
	}()
	select {
	case <-first:
	case <-ctx.Done():
		t.Fatal("本地 feed 没有发送首帧")
	}
	built := localBuiltAt(f)
	if built.IsZero() {
		t.Fatal("the first frame did not build the rows")
	}

	f.bus.PublishConversation("bbbbbbbbbbbbbbbbbbbbbbbb")
	time.Sleep(feedListMerge + 100*time.Millisecond)
	if got := localBuiltAt(f); !got.Equal(built) {
		t.Fatalf("a transcript notice rebuilt the rows: %v -> %v", built, got)
	}

	f.bus.PublishList()
	waitFor(t, ctx, "列表重建", func() bool {
		at := localBuiltAt(f)
		return !at.IsZero() && at.After(built)
	})
}

func TestLocalFeedRecoversWithFullSnapshot(t *testing.T) {
	f, _ := newTestFleet(t, nil)
	f.bus = newBus()
	f.localAt = time.Now()
	f.localErr = errors.New("temporary read failure")
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	count := 0
	done := errors.New("snapshot received")
	err := f.FollowList(ctx, FleetSourceLocal, func(msg FleetFeedMessage) error {
		count++
		if count == 1 {
			if msg.Error == "" || msg.Full {
				t.Fatal("first read must report the error without clearing rows")
			}
			return nil
		}
		if !msg.Full || msg.Error != "" {
			t.Fatalf("expected a fresh snapshot, got %+v", msg)
		}
		return done
	})
	if err != done {
		t.Fatalf("feed did not recover: %v", err)
	}
}
