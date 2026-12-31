package view

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/egoist/mygo/ui"
)

type visibleReplySource struct {
	*summarySourceFake
	mu    sync.Mutex
	calls map[string]int
	turns map[string]*turnview.Turn
	fail  bool
}

func (s *visibleReplySource) ReadTurn(_ context.Context, _, key string) (*turnview.Turn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls[key]++
	if s.fail {
		return nil, errors.New("offline")
	}
	return s.turns[key], nil
}

func visibleReplyFixture(t *testing.T, n int) (*App, *visibleReplySource) {
	t.Helper()
	f := newFakeSource(t)
	f.rows = f.rows[:1]
	f.rows[0].Status = "completed"
	f.rows[0].Active = false
	s := &visibleReplySource{summarySourceFake: &summarySourceFake{fakeSource: f}, calls: map[string]int{}, turns: map[string]*turnview.Turn{}}
	a := New(s)
	feed := feedFor(t, a, a.selected)
	var rows []turnview.TurnView
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("t%d", i)
		reply := strings.Repeat("正文", 135) + "末尾" + id
		if i == n-1 {
			reply = "短回复…"
		}
		full := &model.Turn{Key: "id:" + id, ID: id, Index: i, Started: feedAt(i), Status: "completed", Blocks: []*model.Block{
			{Kind: model.BlockUser, Text: "问题" + id},
			{Kind: model.BlockThinking, Text: "隐藏的思考"},
			{Kind: model.BlockTool, Tool: &model.Tool{CallID: id, Name: "shell", Summary: "隐藏的工具"}},
			{Kind: model.BlockAssistant, Text: reply, Parts: []engine.MessagePart{{Type: "text", Text: reply}}},
		}}
		s.turns[full.Key] = full
		rows = append(rows, turnview.View(full))
	}
	a.applySummaryWindow(feed, source.SummaryWindow{Turns: rows})
	a.scrollToLast = true
	return a, s
}

func TestVisibleRepliesLoadOnScroll(t *testing.T) {
	a, s := visibleReplyFixture(t, 30)
	w := ui.NewTester(a.View, 1120, 760)
	draw := func() {
		for i := 0; i < 5; i++ {
			w.Frame()
			a.watching.Wait()
		}
	}
	draw()
	if len(s.calls) == 0 || s.calls["id:t0"] != 0 || s.calls["id:t29"] != 0 {
		t.Fatalf("initial reads %v", s.calls)
	}
	a.chat.FollowEnd = false
	a.chat.ScrollTo(0, ui.Start)
	draw()
	turn := a.detail.Turns[0]
	b := finalReply(turn)
	if turn.Open || b.Text != finalReply(s.turns[turn.Key]).Text || b.Parts[0].Text != b.Text {
		t.Fatalf("reply is folded or incomplete: open=%v text length=%d", turn.Open, len(b.Text))
	}
	if !strings.Contains(strings.Join(w.Texts(), ""), "末尾t0") {
		t.Fatal("rendered reply still ends at the 200-character preview")
	}
	if _, ok := w.Find("隐藏的思考"); ok {
		t.Fatal("thinking opened")
	}
	if _, ok := w.Find("隐藏的工具"); ok {
		t.Fatal("tool opened")
	}
	a.chat.ScrollToEnd()
	draw()
	a.chat.ScrollTo(0, ui.Start)
	draw()
	if s.calls["id:t0"] != 1 || s.calls["id:t15"] != 0 {
		t.Fatalf("repeated or offscreen reads %v", s.calls)
	}
}

func TestVisibleRepliesRetryAndExpand(t *testing.T) {
	a, s := visibleReplyFixture(t, 2)
	s.fail = true
	w := ui.NewTester(a.View, 1120, 760)
	draw := func() { w.Frame(); a.watching.Wait() }
	for i := 0; i < 6; i++ {
		draw()
	}
	if s.calls["id:t0"] != 1 || a.detail.Turns[0].Open {
		t.Fatalf("failed read repeated or opened: %v", s.calls)
	}
	click := func(label string) {
		t.Helper()
		rect, ok := w.Find(label)
		if !ok {
			t.Fatalf("missing %q", label)
		}
		w.ClickAt(rect.X+rect.W/2, rect.Y+rect.H/2)
		draw()
		draw()
	}
	if !w.HasText("重试加载完整回复") {
		t.Fatal("missing retry at the truncated reply")
	}
	s.fail = false
	click("· 全文加载失败，点击重试")
	turn := a.detail.Turns[0]
	if turn.Open || finalReply(turn).Text != finalReply(s.turns[turn.Key]).Text || len(a.conversationFeed.loadedTurns) != 0 {
		t.Fatal("retry lost the reply or retained hidden work")
	}
	click("1 个工具 · 1 段思考")
	if turn := a.detail.Turns[0]; !turn.Open || turn.Summary || len(turn.Blocks) != 4 {
		t.Fatal("explicit click did not load the steps")
	}
}

func TestVisibleRepliesRefreshAndPrepend(t *testing.T) {
	a, s := visibleReplyFixture(t, 2)
	feed := a.conversationFeed
	a.applyEarlierSummary(feed, source.SummaryWindow{Turns: []turnview.TurnView{{Key: "id:older", User: "更早"}}})
	a.applyLoadedTurn(feed, "id:t0", s.turns["id:t0"], nil)
	a.rebuildSummaryDetail(feed, nil)
	got := a.detail.Turns[1]
	if got.Open || finalReply(got).Text != finalReply(s.turns["id:t0"]).Text || feed.summaries[1].ReplyTruncated {
		t.Fatal("prepended history lost full reply")
	}
}

func TestVisibleRepliesClickWhileLoading(t *testing.T) {
	a, s := visibleReplyFixture(t, 2)
	turn := a.detail.Turns[0]
	a.loadSummaryTurn(a.selected, turn)
	turn.Open = true
	a.loadSummaryTurn(a.selected, turn)
	a.watching.Wait()
	if s.calls[turn.Key] != 1 || !a.detail.Turns[0].Open || a.detail.Turns[0].Summary {
		t.Fatal("click did not reuse the pending read")
	}
}

func TestVisibleRepliesIgnoreLateRead(t *testing.T) {
	a, s := visibleReplyFixture(t, 2)
	feed := a.conversationFeed
	a.applyWindowFrame(feed, a.selected, source.ConversationWindow{Events: []engine.Event{
		userEvent(0, 1, "t0", "问题"),
		{Time: feedAt(1), Turn: 1, TurnID: "t0", Type: engine.TypeAssistant, Text: "更新的正文"},
	}, Status: "completed"})
	a.applyLoadedTurn(feed, "id:t0", s.turns["id:t0"], nil)
	if finalReply(a.detail.Turns[0]).Text != "更新的正文" || len(feed.loadedTurns) != 0 {
		t.Fatal("stale preview read overwrote live text")
	}
}

func TestVisibleRepliesWhileDetailKeepsChanging(t *testing.T) {
	a, s := visibleReplyFixture(t, 2)
	// The live tail can change on every frame while reading an older turn.
	w := ui.NewTester(func(c *ui.Context) {
		a.rebuildSummaryDetail(a.conversationFeed, nil)
		a.View(c)
	}, 1120, 760)
	for i := 0; i < 5; i++ {
		w.Frame()
		a.watching.Wait()
	}
	if s.calls["id:t0"] != 1 || !w.HasText("末尾t0") {
		t.Fatalf("continuous detail refresh left a preview on screen, reads %v", s.calls)
	}
}

func TestVisibleRepliesAlreadyComplete(t *testing.T) {
	a, s := visibleReplyFixture(t, 2)
	full := s.turns["id:t0"]
	text := strings.Repeat("长", 3730) + "末尾"
	b := finalReply(full)
	b.Text, b.Parts[0].Text = text, text
	rows := turnview.SummarizePage([]*model.Turn{full, s.turns["id:t1"]}, true, 512<<10)
	a.applySummaryWindow(a.conversationFeed, source.SummaryWindow{Turns: rows})
	w := ui.NewTester(a.View, 1120, 760)
	w.Frame()
	a.watching.Wait()
	w.Frame()
	if !w.HasText("末尾") || w.HasText("加载完整回复") || len(s.calls) != 0 || a.detail.Turns[0].Open {
		t.Fatalf("full reply should arrive without opening the trace or re-reading the turn, calls %v", s.calls)
	}
}
