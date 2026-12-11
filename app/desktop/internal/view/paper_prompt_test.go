package view

import (
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

func TestAnalyzePaperPromptSplitsStructuredPrompt(t *testing.T) {
	prompt := strings.Join([]string{
		"请独立完成「将 demo-cloud 改造为单一中心网关并让 demo-laptop 直连」的基础设施迁移任务，完成后输出简洁的验收报告。",
		"",
		"**背景现状**",
		"当前本机 demo-laptop 与 demo-cloud 是双网关拼凑结构：",
		"- 本机 oneagent-gateway 监听 127.0.0.1:8787",
		"- SSH 隧道映射云端端口",
		"",
		"**执行步骤与安全红线**",
		"",
		"1、只读勘查",
		"- 通过 ssh 检查云端配置",
		"- 检查本机 plist",
		"",
		"2、公网端口可达性实测",
		"- 从本机测试 8443 与 443 连通性",
		"",
		"3、配置云端中心网关",
		"- 备份 config.toml 并更新 TLS",
	}, "\n")

	layout := analyzePaperPrompt(prompt, false)
	if layout.kind != paperPromptSplit {
		t.Fatalf("kind = %v, want paperPromptSplit", layout.kind)
	}
	if !strings.Contains(layout.lead, "基础设施迁移任务") {
		t.Fatalf("unexpected lead: %q", layout.lead)
	}
	if len(layout.sections) != 4 {
		t.Fatalf("sections = %d, want 4: %+v", len(layout.sections), layout.sections)
	}
	if layout.sections[0].title != "背景现状" {
		t.Fatalf("section[0].title = %q", layout.sections[0].title)
	}
	if layout.sections[1].group != "执行步骤与安全红线" || layout.sections[1].title != "1、只读勘查" {
		t.Fatalf("section[1] = %+v", layout.sections[1])
	}
	if !strings.Contains(layout.sections[2].preview, "8443") {
		t.Fatalf("section[2].preview = %q", layout.sections[2].preview)
	}
}

func TestAnalyzePaperPromptIgnoresCodeFenceHeadingsAndFlatLists(t *testing.T) {
	prompt := "帮我看下脚本：\n```bash\n# 第一段注释\necho ok\n# 第二段注释\necho done\n```"
	if layout := analyzePaperPrompt(prompt, false); layout.kind != paperPromptNote {
		t.Fatalf("code fence headings split unexpectedly: %+v", layout)
	}

	flatList := strings.Join([]string{
		"请确认以下四件事：",
		"1、检查端口",
		"2、检查证书",
		"3、检查日志",
		"4、检查进程",
		strings.Repeat("补充说明内容 ", 30),
	}, "\n")
	if layout := analyzePaperPrompt(flatList, false); layout.kind == paperPromptSplit {
		t.Fatalf("flat numbered list split unexpectedly: %+v", layout)
	}
}

func TestPaperPromptOptionBSplitAndExpandInteraction(t *testing.T) {
	src := newFakeSource(t)
	src.theme = paperPalette
	src.rows[0].Status = "completed"
	src.events["m:a"] = []engine.Event{
		{
			Type: engine.TypeUser, Turn: 1, TurnID: "split-turn",
			Text: strings.Join([]string{
				"请独立完成中心网关迁移任务，并输出验收报告。",
				"",
				"## 背景现状",
				"当前本机与云端是双网关拼凑结构，需要收敛到统一入口。",
				"",
				"## 1、只读勘查",
				"- 检查云端配置目录与已监听端口",
				"- 核对本机 LaunchAgents 列表",
				"",
				"## 2、公网端口可达性实测",
				"- 测试 8443 端口 TCP 连通性",
				"- 确认安全组入站规则放行情况",
			}, "\n"),
		},
		{
			Type: engine.TypeAssistant, Turn: 1, TurnID: "split-turn",
			Text: "收到，我会先做只读勘查。",
		},
	}

	app := New(src)
	window := ui.NewTester(app.View, 1100, 800)

	// Lead and collapsed accordion headers are visible; detailed bullet inside section 2 is folded.
	if !window.HasText("请独立完成中心网关迁移任务") || !window.HasText("展开全部 · 3 节") || !window.HasText("2、公网端口可达性实测") {
		t.Fatalf("expected Option B lead card and section headers, got texts: %v", window.Texts())
	}
	if window.HasText("确认安全组入站规则放行情况") {
		t.Fatal("section body should start collapsed in Option B")
	}

	// Clicking section 2 header expands only section 2.
	if err := window.Click("2、公网端口可达性实测"); err != nil {
		t.Fatalf("click section 2: %v", err)
	}
	if !window.HasText("确认安全组入站规则放行情况") {
		t.Fatal("clicking section 2 did not expand its body")
	}
	if window.HasText("核对本机 LaunchAgents 列表") {
		t.Fatal("section 1 should stay collapsed when only section 2 was clicked")
	}

	// Clicking "展开全部 · 3 节" opens all sections and switches label to "全部收起".
	if err := window.Click("展开全部 · 3 节"); err != nil {
		t.Fatalf("click expand all: %v", err)
	}
	if !window.HasText("核对本机 LaunchAgents 列表") || !window.HasText("全部收起") {
		t.Fatal("expand all did not reveal all sections")
	}

	// Clicking "全部收起" collapses all sections back.
	if err := window.Click("全部收起"); err != nil {
		t.Fatalf("click collapse all: %v", err)
	}
	if window.HasText("确认安全组入站规则放行情况") {
		t.Fatal("collapse all did not fold sections back")
	}
}

func TestPaperPromptLongUnstructuredFoldsCleanly(t *testing.T) {
	src := newFakeSource(t)
	src.theme = paperPalette
	src.rows[0].Status = "completed"
	var lines []string
	for i := 1; i <= 14; i++ {
		lines = append(lines, "长段落内容验证行，确保无标题长提问正放并折叠。")
	}
	lines = append(lines, "最后一行唯一标记文字")
	src.events["m:a"] = []engine.Event{
		{Type: engine.TypeUser, Turn: 1, TurnID: "long-turn", Text: strings.Join(lines, "\n")},
		{Type: engine.TypeAssistant, Turn: 1, TurnID: "long-turn", Text: "好的。"},
	}

	app := New(src)
	window := ui.NewTester(app.View, 1100, 800)
	if !window.HasText("展开全文 · 15 行") {
		t.Fatalf("expected long unstructured prompt fold toggle, got texts: %v", window.Texts())
	}
	if window.HasText("最后一行唯一标记文字") {
		t.Fatal("long unstructured prompt should collapse tail lines initially")
	}
	if err := window.Click("展开全文 · 15 行"); err != nil {
		t.Fatalf("expand long prompt: %v", err)
	}
	if !window.HasText("最后一行唯一标记文字") || !window.HasText("收起") {
		t.Fatal("expanding long prompt did not reveal full text")
	}
}
