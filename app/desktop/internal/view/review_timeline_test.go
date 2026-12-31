package view

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/egoist/mygo/ui"
)

type timelineSource struct {
	*fakeReviewSource
	timeline []daemonapi.ReviewEvent
	reads    int
}

func (f *timelineSource) Review(ctx context.Context, p daemonapi.ReviewAction) (daemonapi.ReviewResult, error) {
	if p.Action == "loop-status" && p.Key == f.rows[0].Key {
		f.reads++
		return daemonapi.ReviewResult{Timeline: f.timeline}, nil
	}
	return f.fakeReviewSource.Review(ctx, p)
}

func TestReviewTimeline(t *testing.T) {
	f := &timelineSource{fakeReviewSource: &fakeReviewSource{fakeSource: newFakeSource(t)}}
	main, peer := &f.rows[0], &f.rows[1]
	main.ManagedID, peer.ManagedID = "main", "peer"
	main.ReviewStatus, peer.ReviewStatus = "自动评审 · 修复中", "自动评审 · 修复中"
	main.ReviewRevision = "loop/3"
	now := time.Now()
	f.timeline = []daemonapi.ReviewEvent{
		{At: now, Kind: "review", ManagedID: "peer", TurnID: "r3"},
		{At: now, Kind: "changes", ManagedID: "peer", TurnID: "r3", Reply: true},
		{At: now, Kind: "fix", ManagedID: "main", TurnID: "t1"},
	}
	for i := 1; i <= 25; i++ {
		id := fmt.Sprintf("r%d", i)
		answer := "answer " + id
		if i == 3 {
			answer += "\n\n" + strings.Repeat("long review paragraph\n\n", 45)
		}
		f.events[peer.Key] = append(f.events[peer.Key], engine.Event{Time: now, Turn: i, TurnID: id, Type: engine.TypeUser, Text: "prompt " + id},
			engine.Event{Time: now, Turn: i, TurnID: id, Type: engine.TypeAssistant, Text: answer})
	}
	app := New(f)
	tt := ui.NewTester(app.View, 1200, 850)
	tt.Frame()
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("click %q: %v, %v", label, err, tt.Texts())
		}
		tt.Frame()
		tt.Frame()
	}
	if f.reads != 0 || tt.HasText("开始评审") {
		t.Fatal("collapsed timeline read eagerly")
	}
	click("展开过程")
	if f.reads != 1 || !tt.HasText("开始修复") {
		t.Fatal(tt.Texts())
	}
	f.timeline = append(f.timeline, daemonapi.ReviewEvent{At: now, Kind: "ready", ManagedID: "main", TurnID: "t1", Reply: true})
	main.ReviewRevision = "loop/4"
	app.setSessions(f.rows)
	app.setSessions(f.rows)
	tt.Frame()
	if f.reads != 2 || !tt.HasText("修复完成") {
		t.Fatalf("refresh count %d, %v", f.reads, tt.Texts())
	}
	app.draft = "keep my draft"
	for _, label := range []string{"开始评审", "提出修改意见"} {
		click(label)
		want := "prompt r3"
		if label == "提出修改意见" {
			want = "answer r3"
		}
		if r, ok := tt.Find(want); !ok || r.H <= 0 || r.Y < 0 || r.Y > 90 || app.selected != peer.Key {
			t.Fatalf("target %q not visible (%v, %v) in %s", want, r, ok, app.selected)
		}
		click("返回评审过程")
		if app.selected != main.Key || app.draft != "keep my draft" || !tt.HasText("收起过程") {
			t.Fatal("did not restore original session and draft")
		}
	}
	click("开始修复")
	if app.selected != main.Key || app.completions.target.Session != "" {
		t.Fatal("failed to navigate in source")
	}
	peer.Active = false
	peer.Status = "completed"
	f.timeline = append(f.timeline, daemonapi.ReviewEvent{At: now, Kind: "recheck", ManagedID: "peer", TurnID: "r4"}, daemonapi.ReviewEvent{At: now, Kind: "pass", ManagedID: "peer", TurnID: "missing", Reply: true})
	main.ReviewRevision = "loop/6"
	app.setSessions(f.rows)
	tt.Frame()
	click("开始复验")
	if r, ok := tt.Find("prompt r4"); !ok || r.H <= 0 || app.selected != peer.Key {
		t.Fatal("failed to jump to second review turn")
	}
	click("返回评审过程")
	click("复验通过")
	if app.completions.target.Session != "" || tt.HasText("正在等待目标轮次同步…") {
		t.Fatal("missing historic turn should not leave a pending jump")
	}
	click("返回评审过程")
	click("收起过程")
	if tt.HasText("开始评审") {
		t.Fatal("timeline still expanded")
	}
}

func TestReviewTimelineScroll(t *testing.T) {
	f := &timelineSource{fakeReviewSource: &fakeReviewSource{fakeSource: newFakeSource(t)}}
	main := &f.rows[0]
	main.ManagedID, main.ReviewStatus, main.ReviewRevision = "main", "自动评审 · 修复中", "loop/12"
	for range 12 {
		f.timeline = append(f.timeline, daemonapi.ReviewEvent{At: time.Now(), Kind: "fix", ManagedID: "main", TurnID: "t1"})
	}
	app := New(f)
	tt := ui.NewTester(app.View, 1200, 800)
	tt.Frame()
	if err := tt.Click("展开过程"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	scroll := &app.reviews.timeline.scroll
	if scroll.MaxY <= 0 || scroll.Y != scroll.MaxY {
		t.Fatalf("newest round hidden: %v of %v", scroll.Y, scroll.MaxY)
	}
	scroll.Y = 20
	main.ReviewRevision = "loop/13"
	f.timeline = append(f.timeline, daemonapi.ReviewEvent{At: time.Now(), Kind: "ready", ManagedID: "main", TurnID: "t1", Reply: true})
	app.setSessions(f.rows)
	tt.Frame()
	if y := app.reviews.timeline.scroll.Y; y != 20 {
		t.Fatalf("lost reading position on refresh: %v", y)
	}
}
