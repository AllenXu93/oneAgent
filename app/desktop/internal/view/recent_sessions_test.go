package view

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
)

type recentSource struct {
	*fakeSource
	keys       []string
	duringRead func()
}

func (s *recentSource) ReadWindow(_ context.Context, key string, tail int) (source.ConversationWindow, error) {
	if tail != firstConversationPage {
		panic("expected only the first page")
	}
	s.keys = append(s.keys, key)
	if f := s.duringRead; f != nil {
		s.duringRead = nil
		f()
	}
	return source.ConversationWindow{Events: []engine.Event{{Type: engine.TypeUser, Text: key, TurnID: "t"}}}, nil
}

func (s *recentSource) FollowWindow(context.Context, string, int, func(source.ConversationWindow)) error {
	panic("prefetch must not subscribe")
}

func TestRecentSessionsFromFeed(t *testing.T) {
	src := &recentSource{fakeSource: newFakeSource(t)}
	a := NewDeferred(src)
	a.startRecentSessions()
	now := time.Now()
	var rows []model.Session
	for i := 0; i < 11; i++ {
		rows = append(rows, model.Session{Key: fmt.Sprintf("s%d", i), Updated: now.Add(-time.Duration(i) * time.Hour), Pinned: i == 10, Unread: true})
	}
	rows = append(rows, model.Session{Key: "archive", Updated: now, Archived: true}, model.Session{Key: "old", Updated: now.Add(-12 * time.Hour)})
	push := func() {
		a.applyFeed(context.Background(), source.SessionsUpdate{Rows: slices.Clone(rows)})
	}
	push()
	push()
	if len(a.details) != 10 || len(src.keys) != 10 || a.details["s9"] == nil || a.details["s10"] != nil || len(a.readAt) != 0 {
		t.Fatalf("cache=%d read=%v acknowledged=%v", len(a.details), src.keys, a.readAt)
	}
	rows[10].Updated = now.Add(time.Second)
	push()
	if len(a.details) != 10 || a.details["s9"] != nil || a.details["s10"] == nil || len(src.keys) != 11 {
		t.Fatal(src.keys)
	}
	a.recent.next["s0"] = now.Add(time.Minute)
	rows[0].Updated = now.Add(2 * time.Second)
	push()
	if len(src.keys) != 11 {
		t.Fatal("rapid push was not coalesced")
	}
	a.recent.next["s0"] = now
	push()
	if len(src.keys) != 12 || !a.details["s0"].LoadedThrough.Equal(rows[0].Updated) {
		t.Fatal("changed row not refreshed")
	}
	d := a.details["s10"]
	a.openSession("s10")
	if a.detail != d || a.detailLoading || len(a.detail.Turns) == 0 {
		t.Fatal("open did not reuse the prefetched body")
	}
	a.warmRecent(now.Add(12*time.Hour + 2*time.Second))
	if len(a.details) != 1 || a.detail != d || len(a.recent.rows) != 0 {
		t.Fatal("expiry must preserve the open pane only")
	}
	a.openSession("s0")
	if len(a.details) != 0 || a.detail != nil {
		t.Fatal("reused expired body")
	}
}

func TestRecentSessionsRejectLateRead(t *testing.T) {
	for _, action := range []string{"remove", "switch", "gateway", "newer"} {
		t.Run(action, func(t *testing.T) {
			src := &recentSource{fakeSource: newFakeSource(t)}
			a := NewDeferred(src)
			a.startRecentSessions()
			s := model.Session{Key: "r:test", Remote: true, Updated: time.Now()}
			src.duringRead = func() {
				switch action {
				case "remove":
					a.setSessions(nil)
				case "switch":
					a.openSession(s.Key)
					a.applyEvents(s, []engine.Event{{Type: engine.TypeUser, Text: "live"}})
				case "gateway":
					a.clearRemoteDetails()
				case "newer":
					s.Updated = s.Updated.Add(time.Second)
					a.setSessions([]model.Session{s})
				}
			}
			a.setSessions([]model.Session{s})
			if action == "switch" {
				if a.detail == nil || a.details[s.Key] != a.detail {
					t.Fatal("replaced live view")
				}
			} else if a.details[s.Key] != nil {
				t.Fatal("accepted stale response")
			}
		})
	}
}
