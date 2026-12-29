package view

import (
	"context"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

type btwTestSource struct {
	*fakeSource
	prompts chan string
	release chan struct{}
}

func (s *btwTestSource) AsideTurn(ctx context.Context, row model.Session, branch, prompt string, update func(engine.Event)) (string, string, error) {
	if branch != "" {
		prompt = branch + ":" + prompt
	}
	if prompt == "stream" {
		for _, e := range []engine.Event{
			{Type: engine.TypeAssistantDelta, StreamID: "1", Text: "旧"},
			{Type: engine.TypeAssistantDelta, StreamID: "1", Text: "正在", DeltaSnapshot: true},
			{Type: engine.TypeAssistantDelta, StreamID: "1", Text: "输出"},
			{Type: engine.TypeAssistant, StreamID: "1", Text: "正在输出"},
			{Type: engine.TypeAssistantDelta, StreamID: "2", Text: "第二段"},
		} {
			update(e)
		}
	}
	s.prompts <- prompt
	select {
	case <-s.release:
		return "child", "独立回答", nil
	case <-ctx.Done():
		return "", "", ctx.Err()
	}
}

func TestBTWLiveDraftReplacedByFinal(t *testing.T) {
	src := &btwTestSource{newFakeSource(t), make(chan string, 1), make(chan struct{})}
	a := New(src)
	w := ui.NewTester(a.View, 1200, 800)
	w.Frame()
	a.askBTW("stream")
	waitUntil(t, a, "live text", func() bool { return a.btw.turns[0].answer == "正在输出\n\n第二段" })
	w.Frame()
	if !a.btw.busy || !w.HasText("正在输出") || !w.HasText("第二段") {
		t.Fatal("draft was not visible while the worker was still running")
	}
	close(src.release)
	waitUntil(t, a, "final reply", func() bool { return !a.btw.busy })
	w.Frame()
	if w.HasText("正在输出") || !w.HasText("独立回答") {
		t.Fatal("final answer did not replace the draft")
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
	if a.btw == nil || a.draft != "" || a.btw.busy {
		t.Fatalf("not ready for question %q", a.draft)
	}
	w.Frame()
	// Opening /btw must transfer keyboard focus without a second click.
	w.Type("why?")
	w.Key(0, ui.KeyEnter)
	w.Frame()
	if w.HasText("正在独立分支中回答") {
		t.Fatal("unexpected explanatory text")
	}
	if a.btw == nil || len(a.btw.turns) != 1 || a.btw.turns[0].question != "why?" || a.draft != "" || len(a.pendings(a.selected)) != 0 {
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
	clickAccess(t, w, "侧聊输入框")
	w.Type("next")
	w.Frame()
	clickAccess(t, w, "发送到侧聊")
	waitUntil(t, a, "follow-up", func() bool { return !a.btw.busy })
	if len(src.prompts) != 1 || <-src.prompts != "child:next" || len(a.btw.turns) != 2 || a.draft != "继续主任务" || len(a.pendings(a.selected)) > 0 {
		t.Fatal("follow-up not sent to child")
	}
	clickAccess(t, w, "展开或收起临时回答")
	w.Frame()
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

func TestBTWStopAndResumeKeepsDraft(t *testing.T) {
	src := &btwTestSource{newFakeSource(t), make(chan string, 1), make(chan struct{}, 1)}
	a := New(src)
	w := ui.NewTester(a.View, 760, 520)
	w.Frame()
	a.draft = "main draft"
	src.release <- struct{}{}
	a.askBTW("first")
	waitUntil(t, a, "first answer", func() bool { return !a.btw.busy })
	<-src.prompts
	w.Frame()
	w.Frame()
	w.Type("second")
	w.Key(0, ui.KeyEnter)
	w.Frame()
	waitUntil(t, a, "follow-up started", func() bool { return len(src.prompts) > 0 })
	if got := <-src.prompts; got != "child:second" {
		t.Fatal(got)
	}
	w.Type("unsent")
	w.Frame()
	clickAccess(t, w, "停止侧聊")
	waitUntil(t, a, "stop follow-up", func() bool { return !a.btw.busy })
	w.Frame()
	clickAccess(t, w, "展开或收起临时回答")
	w.Frame()
	clickAccess(t, w, "展开或收起临时回答")
	w.Frame()
	if a.btw.collapsed || a.btw.draft != "unsent" || a.btw.branch != "child" || len(src.cancels) != 0 || a.draft != "main draft" {
		t.Fatalf("side stop affected parent or lost draft: %+v", a.btw)
	}
	src.release <- struct{}{}
	clickAccess(t, w, "重试临时提问")
	waitUntil(t, a, "retry reply", func() bool { return !a.btw.busy && len(src.prompts) > 0 })
	if got := <-src.prompts; got != "child:second" || len(a.btw.turns) != 2 || a.btw.turns[1].answer == "" || a.btw.draft != "unsent" {
		t.Fatalf("retry lost the branch or the pending question: %s", got)
	}
}

func TestBTWHomeFold(t *testing.T) {
	rows := sidebarAgentRows()
	rows[1].BTW = true
	rows[1].Title = "why?"
	a := New(newFakeSource(t))
	w := ui.NewTester(func(c *ui.Context) { a.homeView(c, a.buildHomeTimeline(rows)) }, 450, 500)
	w.Frame()
	if !w.HasText("BTW 1") || w.HasText("BTW · why?") {
		t.Fatal(w.Texts())
	}
	clickAccess(t, w, "展开或收起子会话 · session:"+rows[0].Key)
	if !w.HasText("BTW · why?") {
		t.Fatal(w.Texts())
	}
	clickAccess(t, w, "展开或收起子会话 · session:"+rows[0].Key)
	if w.HasText("BTW · why?") {
		t.Fatal("could not fold")
	}
}
