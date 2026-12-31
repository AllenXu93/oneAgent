package view

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

type delayedQueueReceiptSource struct {
	*fakeSource
	receipt <-chan struct{}
}

func (s delayedQueueReceiptSource) Send(ctx context.Context, req source.SendRequest) (source.SendResult, error) {
	select {
	case <-s.receipt:
		return s.fakeSource.Send(ctx, req)
	case <-ctx.Done():
		return source.SendResult{}, ctx.Err()
	}
}

func TestQueuedMessageActionsWaitForSendReceipt(t *testing.T) {
	receipt := make(chan struct{})
	acknowledge := sync.OnceFunc(func() { close(receipt) })
	source := delayedQueueReceiptSource{fakeSource: newFakeSource(t), receipt: receipt}
	app := New(source)
	defer func() {
		acknowledge()
		app.watching.Wait()
	}()

	key := "c:codex:n1"
	app.openSession(key)
	app.sending[key] = true
	if !app.send("one queued follow-up") {
		t.Fatal("send was refused")
	}
	pending := app.pendings(key)
	if len(pending) != 1 || !strings.HasPrefix(pending[0].TurnID, "local:") {
		t.Fatalf("pending before receipt = %+v", pending)
	}
	queue := ui.NewTester(func(c *ui.Context) {
		for _, p := range app.pendings(key) {
			app.queuedRow(c, p)
		}
	}, 650, 100)
	queue.Frame()
	if !queue.HasText("正在发送…") || queue.HasText("已排队") || queue.HasText("加入本轮") {
		t.Errorf("before receipt: %v", queue.Texts())
	}
	if app.steerPending(pending[0]) {
		t.Fatal("steer accepted the provisional turn ID")
	}

	acknowledge()
	app.watching.Wait()
	queue.Frame()
	if !queue.HasText("已排队") || !queue.HasText("加入本轮") {
		t.Fatalf("after receipt: %v", queue.Texts())
	}
	pending = app.pendings(key)
	if len(pending) != 1 || pending[0].TurnID != "t2" || !app.steerPending(pending[0]) {
		t.Fatalf("steer never became available for the confirmed message: %+v", pending)
	}
	app.watching.Wait()
	source.mu.Lock()
	defer source.mu.Unlock()
	if source.steers != 1 {
		t.Fatalf("steer calls = %d, want 1", source.steers)
	}
}

func TestQueueRowBecomesTheTranscriptTurn(t *testing.T) {
	app := New(newFakeSource(t))
	key := app.selected
	const prompt = "wait for the previous turn"
	pending := pendingSend{Key: key, TurnID: "next", Text: prompt}
	app.addPending(pending)
	composer := ui.NewTester(app.composer, 800, 260)
	transcript := ui.NewTester(app.conversation, 800, 600)
	composer.Frame()
	transcript.Frame()
	if composer.HasText(prompt) || !transcript.HasText(prompt) || !transcript.HasText("已排队") {
		t.Fatalf("queue should appear in the transcript pane: composer %v, transcript %v", composer.Texts(), transcript.Texts())
	}
	if listKey := app.chat.Key(len(app.conversationTurns(app.detail))); listKey != pending.rowKey() {
		t.Fatalf("queued row key = %v, want %v", listKey, pending.rowKey())
	}
	app.applyEvents(app.detail.Session, []engine.Event{{Type: engine.TypeUser, TurnID: pending.TurnID, Text: prompt}})
	app.applyQueued(key, []store.QueuedMessage{{TurnID: pending.TurnID, Text: prompt}})
	transcript.Frame()
	if !transcript.HasText(prompt) || transcript.HasText("已排队") || len(app.pendings(key)) != 0 {
		t.Fatalf("started prompt should replace the queue row: %v", transcript.Texts())
	}
	if listKey := app.chat.Key(0); listKey != pending.rowKey() {
		t.Fatalf("started row key = %v, want %v", listKey, pending.rowKey())
	}
}

func TestComposerSendReceipts(t *testing.T) {
	for _, tc := range []struct{ mode, want string }{
		{"started", ""},
		{"done", ""},
		{"queued", "已排队，本轮结束后运行"},
		{"steered", "已加入本轮"},
	} {
		if got := receiptLabel(tc.mode); got != tc.want {
			t.Errorf("receiptLabel(%q) = %q, want %q", tc.mode, got, tc.want)
		}
	}
}

func TestLateQueueReceiptDoesNotReviveStartedMessage(t *testing.T) {
	receipt := make(chan struct{})
	acknowledge := sync.OnceFunc(func() { close(receipt) })
	app := New(delayedQueueReceiptSource{fakeSource: newFakeSource(t), receipt: receipt})
	defer func() {
		acknowledge()
		app.watching.Wait()
	}()
	const prompt = "already in the transcript"
	key := app.selected
	app.sending[key] = true
	app.scrollToLast = false
	if !app.send(prompt) {
		t.Fatal("send was refused")
	}
	app.applyEvents(app.detail.Session, []engine.Event{{Type: engine.TypeUser, TurnID: "t2", Text: prompt}})
	if len(app.pendings(key)) != 0 {
		t.Fatal("the queue row stayed visible after the prompt arrived")
	}
	acknowledge()
	app.watching.Wait()
	if len(app.pendings(key)) != 0 || app.echo[key].Text != "" || app.receipt != "" || app.scrollToLast {
		t.Fatalf("late receipt disturbed the transcript: pending=%+v echo=%+v receipt=%q scroll=%v",
			app.pendings(key), app.echo[key], app.receipt, app.scrollToLast)
	}
}

func TestQueueSnapshotDoesNotDuplicateAcceptedEcho(t *testing.T) {
	app := New(newFakeSource(t))
	key := app.selected
	app.echo[key] = echoMessage{Text: "accepted", Accepted: true, TurnID: "next"}
	app.applyQueued(key, []store.QueuedMessage{{TurnID: "next", Text: "accepted"}, {TurnID: "later", Text: "waiting"}})
	if pending := app.pendings(key); len(pending) != 1 || pending[0].TurnID != "later" {
		t.Fatalf("queue should only include the message still waiting: %+v", pending)
	}
}

type externalQueueSource struct {
	*fakeSource
	removeErr error
}

func (s externalQueueSource) RemoveQueued(context.Context, string, string) error { return s.removeErr }

func TestCodexExternalQueueTransfer(t *testing.T) {
	for _, mode := range []string{"ready", "started", "image", "remote"} {
		t.Run(mode, func(t *testing.T) {
			f := externalQueueSource{fakeSource: newFakeSource(t)}
			f.rows[1].NativeID = "native-id"
			f.rows[1].Remote = mode == "remote"
			if mode == "started" {
				f.removeErr = context.Canceled
			}
			a := New(f)
			key := f.rows[1].Key
			a.openSession(key)
			a.applyQueued(key, []store.QueuedMessage{{TurnID: "queued-id", Text: "补充要求", ExternalWriter: true, HasImages: mode == "image"}})
			w := ui.NewTester(func(c *ui.Context) {
				for _, p := range a.pendings(key) {
					a.queuedRow(c, p)
				}
			}, 650, 100)
			w.Frame()
			if mode == "image" || mode == "remote" {
				if w.HasText("取回并复制") || w.HasText("加入本轮") {
					t.Fatal(w.Texts())
				}
				return
			}
			if err := w.Click("取回并复制"); err != nil {
				t.Fatal(err)
			}
			a.watching.Wait()
			a.drainMain()
			w.Frame()
			if mode == "started" {
				if len(w.OpenedURLs()) > 0 || w.Clipboard() != "" || a.draft != "" || len(a.pending) != 1 {
					t.Fatal("transferred a running message")
				}
			} else if len(w.OpenedURLs()) != 1 || w.OpenedURLs()[0] != "codex://threads/native-id" || w.Clipboard() != "补充要求" || a.draft != "补充要求" || len(a.pending) != 0 {
				t.Fatalf("urls %v clipboard %q draft %q pending %d", w.OpenedURLs(), w.Clipboard(), a.draft, len(a.pending))
			}
		})
	}
}
