package view

import (
	"context"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/egoist/mygo/ui"
)

type btwTestSource struct {
	*fakeSource
	prompts chan string
	release chan struct{}
}

func (s *btwTestSource) AnswerAside(ctx context.Context, row model.Session, prompt string) (string, error) {
	s.prompts <- prompt
	select {
	case <-s.release:
		return "独立回答", nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func TestBTWDoesNotQueueOrInterrupt(t *testing.T) {
	src := &btwTestSource{newFakeSource(t), make(chan string, 1), make(chan struct{})}
	a := New(src)
	original := len(src.events[a.selected])
	w := ui.NewTester(a.View, 1200, 850)
	w.Frame()
	focusComposer(t, a, w)
	w.Type("/btw")
	w.Frame()
	w.Key(0, ui.KeyEnter)
	w.Frame()
	if a.draft != "/btw " {
		t.Fatalf("not ready for question %q", a.draft)
	}
	w.Type("why?")
	w.Key(0, ui.KeyEnter)
	w.Frame()
	if w.HasText("正在独立分支中回答") {
		t.Fatal("unexpected explanatory text")
	}
	if a.btw == nil || a.btw.question != "why?" || a.draft != "" || len(a.pendings(a.selected)) != 0 {
		t.Fatalf("question was not separate: %q %v", a.draft, a.btw)
	}
	waitUntil(t, a, "aside request", func() bool { return len(src.prompts) > 0 })
	if msg := <-src.prompts; msg != "why?" {
		t.Fatalf("expected just the new message: %q", msg)
	}
	a.draft = "继续主任务"
	close(src.release)
	waitUntil(t, a, "aside reply", func() bool { return !a.btw.busy })
	w.Frame()
	if !w.HasText("独立回答") || len(src.events[a.selected]) != original || len(src.cancels) > 0 || src.steers != 0 || a.draft != "继续主任务" {
		t.Fatal("aside modified the main conversation")
	}
	clickAccess(t, w, "展开或收起临时回答")
	if w.HasText("独立回答") {
		t.Fatal("answer did not collapse")
	}
	clickAccess(t, w, "关闭临时提问")
	if a.btw != nil {
		t.Fatal("answer did not close")
	}
}

func TestBTWButtonCancelAndRemote(t *testing.T) {
	src := &btwTestSource{newFakeSource(t), make(chan string, 1), make(chan struct{})}
	a := New(src)
	w := ui.NewTester(a.View, 1200, 850)
	a.draft = "/btw what changed?"
	w.Frame()
	clickAccess(t, w, "发送")
	if a.btw == nil || !a.btw.busy || a.draft != "" {
		t.Fatal("send button bypassed /btw")
	}
	clickAccess(t, w, "关闭临时提问")
	a.watching.Wait()
	a.drainMain()
	if a.btw != nil || len(a.pendings(a.selected)) != 0 {
		t.Fatal("late reply or queued turn")
	}
	a.detail.Session.Remote = true
	if a.sendWith("/btw no local copy", true) || a.btw != nil || a.draft != "/btw no local copy" {
		t.Fatal("remote request was forwarded or lost")
	}
}

func TestBTWHomeFold(t *testing.T) {
	rows := sidebarAgentRows()
	rows[1].BTW = true
	rows[1].Title = "why?"
	a := New(newFakeSource(t))
	w := ui.NewTester(func(c *ui.Context) { a.homeView(c, rows) }, 450, 500)
	w.Frame()
	if !w.HasText("BTW 1") || w.HasText("BTW · why?") {
		t.Fatal(w.Texts())
	}
	clickAccess(t, w, "展开或收起 BTW · "+rows[0].Key)
	if !w.HasText("BTW · why?") {
		t.Fatal(w.Texts())
	}
	clickAccess(t, w, "展开或收起 BTW · "+rows[0].Key)
	if w.HasText("BTW · why?") {
		t.Fatal("could not fold")
	}
}
