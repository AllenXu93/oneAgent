package view

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

func TestDelayedSubmissionNeverSendsEdits(t *testing.T) {
	for _, field := range []string{"draft", "attachment", "directory", "model", "interactive", "cancel", "leave", "board", "settings", "unchanged"} {
		t.Run(field, func(t *testing.T) {
			src := newFakeSource(t)
			a := New(src)
			a.openNewChat("/repo/oneAgent")
			a.enginesLoaded = false
			nc := a.newChat
			nc.Draft = "A"
			nc.Attachments = []string{"/tmp/first.txt"}
			if !a.createSession() || !nc.pendingSend || a.createSession() {
				t.Fatal("expected exactly one pending send")
			}
			switch field {
			case "draft":
				nc.Draft = "B"
			case "attachment":
				nc.Attachments[0] = "/tmp/second.txt"
			case "directory":
				nc.Dir = "/other"
			case "model":
				nc.Model = "claude-sonnet-5"
			case "interactive":
				nc.Interactive = true
			case "cancel":
				w := ui.NewTester(a.View, 760, 520)
				if err := w.Click("取消发送"); err != nil {
					t.Fatal(err, w.Texts())
				}
			case "board":
				a.showAgentBoard()
			case "settings":
				a.openSettings()
			case "leave":
				a.openRecap()
				a.sidebarNewChat()
			}
			a.enginesLoaded = true
			a.sendPending(nc)
			a.sendPending(nc)
			a.watching.Wait()
			want := 0
			if field == "unchanged" {
				want = 1
			}
			if nc.pendingSend || len(src.newReqs) != want {
				t.Fatalf("pending %t, submitted %v", nc.pendingSend, src.newReqs)
			}
		})
	}
}

func TestDelayedSubmissionKeyboardAndButton(t *testing.T) {
	for _, submit := range []string{"Enter", "创建并发送"} {
		t.Run(submit, func(t *testing.T) {
			src := newFakeSource(t)
			a := New(src)
			a.openNewChat("/repo/oneAgent")
			a.enginesLoaded = false
			nc := a.newChat
			w := ui.NewTester(a.View, 900, 600)
			w.Frame()
			w.Type("A")
			w.Frame()
			if submit == "Enter" {
				w.Key(0, ui.KeyEnter)
			} else if err := w.Click(submit); err != nil {
				t.Fatal(err)
			}
			w.Frame()
			if !nc.pendingSend || nc.waiting.draft != "A" {
				t.Fatalf("pending %t, draft %q", nc.pendingSend, nc.Draft)
			}
			w.Key(0, ui.KeyEscape)
			w.Frame()
			if nc.pendingSend || a.newChat != nc || nc.Draft != "A" {
				t.Fatal("Esc lost draft or did not cancel")
			}
			a.enginesLoaded = true
			a.sendPending(nc)
			a.watching.Wait()
			if len(src.newReqs) != 0 {
				t.Fatal("sent after Esc")
			}
		})
	}
}

func TestNewChatDraftNavigationAndDestination(t *testing.T) {
	a := New(newFakeSource(t))
	w := ui.NewTester(a.View, 1120, 760)
	click := func(label string) {
		t.Helper()
		if err := w.Click(label); err != nil {
			t.Fatal(err, w.Texts())
		}
		a.watching.Wait()
		w.Frame()
		w.Frame()
	}
	a.homeMachine = "linuxbox"
	w.Frame()
	click("新建对话")
	nc := a.newChat
	if nc.Machine != "linuxbox" {
		t.Fatalf("target %q", nc.Machine)
	}
	nc.Dir = "/srv/repo"
	nc.Interactive = true
	nc.Attachments = []string{"/tmp/sample.png"}
	typeDraft := func(text string) {
		t.Helper()
		w.Frame()
		input, ok := w.AccessByRole(ui.RoleTextField, "")
		if !ok {
			t.Fatal("no composer")
		}
		w.ClickAt(input.Bounds.X+15, input.Bounds.Y+10)
		w.Frame()
		w.Type(text)
		w.Frame()
		if a.newChat.Draft != text {
			t.Fatalf("typing %q got %q", text, a.newChat.Draft)
		}
	}
	typeDraft("保留远端草稿")
	w.Frame()
	click("时间轴")
	click("新建对话")
	if a.newChat != nc || nc.Draft != "保留远端草稿" || nc.Dir != "/srv/repo" || !nc.Interactive || len(nc.Attachments) != 1 {
		t.Fatalf("restore %q, %q, %v", nc.Draft, nc.Dir, nc.Attachments)
	}
	a.openSession("m:a")
	a.homeMachine = homeLocal
	w.Frame()
	click("新建对话")
	if a.newChat.Machine != "" || a.newChat.Draft != "" || len(a.newChat.Attachments) != 0 {
		t.Fatal("remote draft leaked into local target")
	}
	typeDraft("保留本机草稿")
	w.Frame()
	click("草稿 · 1")
	click("保留远端草稿")
	if a.newChat != nc || len(a.newDrafts) != 1 || a.newDrafts[0].Draft != "保留本机草稿" {
		t.Fatal("switch lost another draft")
	}
	saveRenderIfRequested(t, w, "draft-restored.png")
	click("丢弃草稿")
	if a.newChat != nc {
		t.Fatal("discarded before confirmation")
	}
	click("确认丢弃草稿")
	if a.newChat != nil || len(a.newDrafts) != 1 {
		t.Fatal("discard affected other draft")
	}
}

func TestAssistantDraftSurvivesSessionNavigation(t *testing.T) {
	a := New(&assistantFixture{newFakeSource(t)})
	w := ui.NewTester(a.View, 1120, 760)
	open := func() {
		a.openAssistant("list")
		a.watching.Wait()
		w.Frame()
		w.Frame()
		if err := w.Click("分析同步延迟"); err != nil {
			t.Fatal(err)
		}
		a.watching.Wait()
		w.Frame()
		w.Frame()
	}
	open()
	w.Type("未发草稿")
	w.Frame()
	a.openSession("m:a")
	w.Frame()
	open()
	if got := *a.assistant.drafts["alpha"]; got != "未发草稿" {
		t.Fatal(got)
	}
}

type retrySource struct {
	*fakeSource
	requests []source.SendRequest
	failure  error
	lookups  []string
}

func (f *retrySource) Send(ctx context.Context, r source.SendRequest) (source.SendResult, error) {
	f.requests = append(f.requests, r)
	if f.failure != nil {
		return source.SendResult{}, f.failure
	}
	return f.fakeSource.Send(ctx, r)
}

func (f *retrySource) VerifySend(ctx context.Context, key, id string) (source.SendResult, error) {
	f.lookups = append(f.lookups, key+"|"+id)
	return source.SendResult{Key: key, Mode: "started", TurnID: "confirmed"}, f.failure
}

func TestFailureKeepsNextDraftAndRetriesOriginal(t *testing.T) {
	for _, err := range []error{errors.New("连接失败"), store.ErrSendUnknown} {
		f := &retrySource{fakeSource: newFakeSource(t), failure: err}
		a := New(f)
		key := a.selected
		a.draft = "A"
		a.attachments = []string{"/tmp/report.txt"}
		a.quotes = []draftQuote{{Text: "A 原文", Source: "A"}}
		if !a.send(a.draft) {
			t.Fatal("send A")
		}
		a.draft = "B"
		a.attachments = []string{"/tmp/next.txt"}
		a.quotes = []draftQuote{{Text: "B 原文", Source: "B"}}
		check := func() {
			t.Helper()
			if a.draft != "B" || !slices.Equal(a.attachments, []string{"/tmp/next.txt"}) || len(a.quotes) != 1 || a.quotes[0].Source != "B" {
				t.Fatal(a.draft, a.attachments, a.quotes)
			}
		}
		a.openSession("c:codex:n1")
		a.watching.Wait()
		if a.draft != "" || len(a.failedSends[key]) != 1 {
			t.Fatal("wrong owner")
		}
		a.openSession(key)
		a.watching.Wait()
		check()
		failed := a.failedSends[key][0]
		if a.takeFailedSend(failed) {
			t.Fatal("overwrote B")
		}
		a.modelChoice = "claude-sonnet-5"
		f.failure = nil
		w := ui.NewTester(a.View, 760, 520)
		w.Frame()
		action := "重试"
		if err == store.ErrSendUnknown {
			action = "核对回执"
		}
		saveRenderIfRequested(t, w, "failure-"+action+".png")
		if e := w.Click(action); e != nil {
			t.Fatal(e, w.Texts())
		}
		a.watching.Wait()
		w.Frame()
		check()
		if len(a.failedSends[key]) != 0 || f.requests[0].RequestID == "" {
			t.Fatal("unresolved request")
		}
		if err == store.ErrSendUnknown {
			if len(f.requests) != 1 || !slices.Equal(f.lookups, []string{key + "|" + f.requests[0].RequestID}) {
				t.Fatal("checking the receipt issued another send")
			}
		} else if len(f.requests) != 2 || !reflect.DeepEqual(f.requests[0], f.requests[1]) {
			t.Fatalf("retry %+v", f.requests)
		}
	}
}

func TestLateReceiptClearsUnknownSend(t *testing.T) {
	f := &retrySource{fakeSource: newFakeSource(t), failure: store.ErrSendUnknown}
	a := New(f)
	key := a.selected
	a.send("A")
	a.watching.Wait()
	a.applyEvents(a.detail.Session, []engine.Event{{Type: engine.TypeUser, MessageID: f.requests[0].RequestID, Text: "A"}})
	if len(a.failedSends[key]) != 0 || a.echo[key].Unknown || a.imageSendIDs[key].id != "" {
		t.Fatal("late confirmation left a retry action")
	}
}

func TestInspectorResizeKeepsTarget(t *testing.T) {
	a := New(&resultTestSource{fakeSource: newFakeSource(t)})
	w := ui.NewTester(a.View, 1120, 760)
	a.draft = "核对第二个文件"
	a.display.Behavior.PreferSteer = false
	a.receipt = "已排队：这个 Agent 不支持中途插入，本轮结束后自动运行"
	a.openTurnResult(a.selected, testResultTurn, false)
	w.Frame()
	if err := w.Click("app.go"); err != nil {
		t.Fatal(err)
	}
	for _, width := range []int{1120, 760, 900, 1440, 1000} {
		w.SetSize(width, 600)
		w.Frame()
		w.Frame()
		saveRenderIfRequested(t, w, fmt.Sprintf("inspector-%d.png", width))
		stop, hasStop := w.Access("停止本轮")
		send, hasSend := w.AccessByRole(ui.RoleButton, "排队")
		if !hasSend || !hasStop || !w.HasText("排队") || stop.Bounds.X+stop.Bounds.W > send.Bounds.X || send.Bounds.X+send.Bounds.W > float32(width) {
			t.Fatalf("width %d stop %+v queue %+v", width, stop.Bounds, send.Bounds)
		}
		list, ok := w.Access("app.go")
		nav, hasNav := w.Find("上一个文件")
		if !ok || !hasNav || list.Bounds.W < 138 || nav.X-(list.Bounds.X+list.Bounds.W) < 155 {
			t.Fatalf("width %d list %+v nav %+v", width, list.Bounds, nav)
		}
		if a.results.panel.selected.Path != "app.go" || a.draft != "核对第二个文件" {
			t.Fatal("resize changed target or draft")
		}
	}

	p := a.results.panel
	patch, ratio, split := p.patch, p.listPercent, a.fileSplit
	for _, label := range []string{"放大面板", "返回分屏"} {
		if err := w.Click(label); err != nil {
			t.Fatal(err)
		}
		w.Frame()
		w.Frame()
		_, composer := w.Access("添加附件")
		if p.expanded != (label == "放大面板") || composer == p.expanded || p.patch != patch || p.listPercent != ratio || a.fileSplit != split || a.draft != "核对第二个文件" {
			t.Fatal(label, composer, p.expanded)
		}
	}
}

func TestPreviewExpandAndResume(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.md")
	if err := os.WriteFile(path, []byte("# 目标文件"), 0600); err != nil {
		t.Fatal(err)
	}
	a := New(newFakeSource(t))
	a.draft = "对照文件"
	a.openFile(path)
	a.watching.Wait()
	w := ui.NewTester(a.View, 760, 520)
	w.Frame()
	w.Frame()
	p := a.filePane
	item, split := p.preview, a.fileSplit
	saveRenderIfRequested(t, w, "preview-before.png")
	if err := w.Click("放大面板"); err != nil {
		t.Fatal(err, w.Texts())
	}
	w.Frame()
	w.Frame()
	saveRenderIfRequested(t, w, "preview-expanded.png")
	if !p.expanded || p.preview != item || !w.HasText("目标文件") {
		t.Fatal(w.Texts())
	}
	a.sidebarNewChat()
	w.Frame()
	if _, ok := w.Access("返回分屏"); ok || a.newChat == nil {
		t.Fatal("preview covered the new composer")
	}
	a.leaveNewChat()
	w.Frame()
	w.Frame()
	if err := w.Click("返回分屏"); err != nil {
		t.Fatal(err, w.Texts())
	}
	w.Frame()
	if p.expanded || p.preview != item || a.fileSplit != split || a.draft != "对照文件" {
		t.Fatal("preview state or draft lost")
	}
}

func TestFailureKeepsEachMessageUntilRecovered(t *testing.T) {
	f := &retrySource{fakeSource: newFakeSource(t), failure: store.ErrSendUnknown}
	a := New(f)
	key := a.selected
	a.send("A")
	a.watching.Wait()
	a.verifySend(a.failedSends[key][0])
	a.watching.Wait()
	if len(f.requests) != 1 || !a.failedSends[key][0].unknown {
		t.Fatal("resent or lost unknown request")
	}
	f.failure = errors.New("rejected")
	a.attachments = []string{"/tmp/second.txt"}
	a.send("B")
	a.watching.Wait()
	w := ui.NewTester(a.View, 760, 520)
	w.Frame()
	if err := w.Click("回执待确认 · 2 ›"); err != nil {
		t.Fatal(err, w.Texts())
	}
	w.Frame()
	if err := w.Click("取回编辑"); err != nil {
		t.Fatal(err, w.Texts())
	}
	w.Frame()
	if a.draft != "B" || !slices.Equal(a.attachments, []string{"/tmp/second.txt"}) || len(a.failedSends[key]) != 1 || a.failedSends[key][0].text != "A" {
		t.Fatal("wrong recovery")
	}
}
