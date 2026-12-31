package view

import (
	"context"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
	"github.com/egoist/mygo/ui"
)

type templateSource struct {
	*assistantFixture
	requests []gatewayapi.AssistantRequest
}

func (f *templateSource) Assistant(ctx context.Context, p gatewayapi.AssistantRequest) (gatewayapi.AssistantSnapshot, error) {
	f.requests = append(f.requests, p)
	return f.assistantFixture.Assistant(ctx, p)
}

func TestAssistantPromptTemplates(t *testing.T) {
	src := &templateSource{assistantFixture: &assistantFixture{newFakeSource(t)}}
	app := New(src)
	tt := ui.NewTester(app.View, 1120, 790)
	tt.Frame()
	app.OpenAssistant()
	app.watching.Wait()
	tt.Frame()
	clickAccess(t, tt, "创建助理")
	st := app.assistant
	before := len(src.requests)
	avatar := st.avatar
	if st.template != 0 || st.templates[0].Body != "" {
		t.Fatal("unexpected default")
	}
	clickAccess(t, tt, "角色模板 · 会话跟进")
	draft := &st.templates[st.template]
	if st.newName != "会话跟进助理" || !strings.Contains(draft.Body, "主会话") {
		t.Fatal("watch template not applied", st.newName)
	}
	draft.Body += "\n每天只报一次。"
	st.newName = "我的助理"
	clickAccess(t, tt, "角色模板 · 完成提醒")
	if !strings.Contains(st.templates[st.template].Body, "忽略中间进度") {
		t.Fatal("completion mode not distinct")
	}
	clickAccess(t, tt, "角色模板 · 会话跟进")
	if st.newName != "我的助理" || st.avatar != avatar || !strings.Contains(st.templates[st.template].Body, "每天只报一次") {
		t.Fatal("lost draft")
	}
	if len(src.requests) != before {
		t.Fatal("preview sent requests")
	}
	if err := tt.Click("创建"); err != nil {
		t.Fatal(err)
	}
	app.watching.Wait()
	tt.Frame()
	if len(src.requests) != before+1 {
		t.Fatal("unexpected requests", len(src.requests))
	}
	req := src.requests[before]
	if req.Op != "create" || req.Text != "我的助理" || req.Avatar != avatar || req.Profile == nil || req.Profile.File != "agent.md" || req.Profile.Body != draft.Body {
		t.Fatal("invalid create request")
	}
	clickAccess(t, tt, "创建助理")
	clickAccess(t, tt, "角色模板 · 会话跟进")
	if strings.Contains(st.templates[st.template].Body, "每天只报一次") {
		t.Fatal("draft leaked into next assistant")
	}
}
