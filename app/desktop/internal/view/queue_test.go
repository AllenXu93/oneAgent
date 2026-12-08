package view

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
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
	if !queue.HasText("正在发送…") || queue.HasText("已排队") || queue.HasText("steer") {
		t.Errorf("before receipt: %v", queue.Texts())
	}
	if app.steerPending(pending[0]) {
		t.Fatal("steer accepted the provisional turn ID")
	}

	acknowledge()
	app.watching.Wait()
	queue.Frame()
	if !queue.HasText("已排队") || !queue.HasText("steer") {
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
