package view

import (
	"context"
	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
	"testing"
	"time"
)

type alertFixture struct {
	*assistantFixture
	calls int
	stop  func()
}

func (f *alertFixture) Assistant(ctx context.Context, p gatewayapi.AssistantRequest) (gatewayapi.AssistantSnapshot, error) {
	if p.Op != "notifications" {
		return f.assistantFixture.Assistant(ctx, p)
	}
	f.calls++
	out := gatewayapi.AssistantSnapshot{Enabled: true, Alerts: &gatewayapi.AssistantAlerts{Scope: "store001", Next: 5}}
	if f.calls > 1 {
		out.Alerts.Next = 6
		out.Alerts.Items = []gatewayapi.AssistantAlert{{ID: 6, Thread: "thread01", Kind: "alarm", Title: "private"}}
	}
	if f.calls == 3 {
		f.stop()
	}
	return out, nil
}
func TestAssistantNotificationRoutes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src := &alertFixture{&assistantFixture{newFakeSource(t)}, 0, cancel}
	app := New(src)
	var ids []string
	pollAssistant(ctx, src, t.TempDir(), time.Millisecond, func(scope string, item gatewayapi.AssistantAlert) {
		n, ok := assistantBanner(scope, item)
		if !ok || n.Title != "oneAgent · 助理闹钟" || n.Body != "" {
			t.Fatal(n)
		}
		ids = append(ids, n.ID)
	})
	if len(ids) != 1 {
		t.Fatal(ids)
	}
	app.NotificationClick(ids[0])
	if app.assistant == nil || app.assistant.data.ThreadID != "thread01" {
		t.Fatal("tap did not open the assistant")
	}
	if _, ok := assistantDestination("assistant?thread=../../a&event=3&scope=store001"); ok {
		t.Fatal("invalid route")
	}
}
