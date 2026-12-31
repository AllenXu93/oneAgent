package view

import (
	"context"
	"github.com/egoist/mygo/ui"
	"testing"
)

type suggestionSource struct {
	*fakeSource
	calls int
	turn  string
}

func (s *suggestionSource) PromptSuggestion(_ context.Context, key, turn string) (string, error) {
	s.calls++
	s.turn = turn
	return "继续跑测试", nil
}

func TestComposerPromptSuggestion(t *testing.T) {
	for _, action := range []string{"tab", "escape", "type", "stale", "switch"} {
		t.Run(action, func(t *testing.T) {
			f := newFakeSource(t)
			f.rows[1].Active = false
			f.rows[1].Status = "completed"
			f.rows[0].Status, f.rows[0].Active = "completed", false
			src := &suggestionSource{fakeSource: f}
			a := New(src)
			w := ui.NewTester(a.View, 1200, 800)
			focusComposer(t, a, w)
			a.followSuggestion(a.selected, "t1")
			if src.calls != 0 {
				t.Fatal("requested when disabled")
			}
			a.display.Behavior.PromptSuggestions = true
			a.followSuggestion(a.selected, "t1")
			w.Frame()
			if got := a.visibleSuggestion(); got != "继续跑测试" || a.draft != "" {
				t.Fatalf("got %q, draft %q, key %q, calls %d", got, a.draft, a.selected, src.calls)
			}
			want := ""
			switch action {
			case "tab":
				w.Key(0, ui.KeyTab)
				want = "继续跑测试"
			case "escape":
				w.Key(0, ui.KeyEscape)
			case "type":
				w.Type("my input")
				want = "my input"
			case "switch":
				a.setSelected(f.rows[1].Key)
			case "stale":
				a.followSuggestion(a.selected, "older")
				w.Key(0, ui.KeyTab)
			}
			w.Frame()
			w.Frame()
			if a.draft != want || a.visibleSuggestion() != "" || (action != "stale" && a.suggestion != nil) || len(a.sending) > 0 {
				t.Fatalf("draft %q suggestion %+v", a.draft, a.suggestion)
			}
		})
	}
}

func TestPromptSuggestionAfterSend(t *testing.T) {
	f := newFakeSource(t)
	f.rows[0].Status, f.rows[0].Active = "completed", false
	src := &suggestionSource{fakeSource: f}
	a := New(src)
	a.display.Behavior.PromptSuggestions = true
	if a.wantSuggestion(f.rows[0], "/compact") {
		t.Fatal("slash command eligible")
	}
	child := f.rows[0]
	child.ParentThreadID = "parent"
	if a.wantSuggestion(child, "hello") {
		t.Fatal("child eligible")
	}
	a.send("hello")
	a.watching.Wait()
	a.drainMain()
	if src.calls != 1 || src.turn != "t2" {
		t.Fatalf("got %d subscriptions, turn %q", src.calls, src.turn)
	}
}
