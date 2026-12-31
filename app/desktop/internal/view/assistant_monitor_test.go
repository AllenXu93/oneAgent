package view

import (
	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
	"strings"
	"testing"
)

func TestAssistantMonitorDetails(t *testing.T) {
	item := gatewayapi.AssistantOverviewItem{State: "recurring", Detail: "每 5 分钟 · 会话完成", Due: 1234567890000, Checked: 1234567590000}
	if !strings.Contains(assistantItemStatus(item), "下次") || !strings.Contains(assistantItemDetail(item), "检查正常") {
		t.Fatal(item)
	}
	item.Failed = true
	if !strings.Contains(assistantItemStatus(item), "待重试") || !strings.Contains(assistantItemDetail(item), "检查失败") {
		t.Fatal(item)
	}
	item.State = "paused"
	if assistantItemStatus(item) != "已暂停" {
		t.Fatal("paused timer advertised a run")
	}
}
