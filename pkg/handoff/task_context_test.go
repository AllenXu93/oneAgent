package handoff

import (
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

func TestSummarizeTranscriptStripsTaskContextAndExtractsLatestExchange(t *testing.T) {
	events := []engine.Event{
		{Type: engine.TypeUser, Text: "older question"},
		{Type: engine.TypeAssistant, Text: "older answer"},
		{Type: engine.TypeUser, Text: "<oneagent-task-context>\nold meta\n</oneagent-task-context>\n\n迁移中心网关到 demo-cloud"},
		{Type: engine.TypeThinking, Text: "internal thought"},
		{Type: engine.TypeAssistant, Text: "已完成端口实测，8443 可直连，PR: https://example.invalid/pr/42"},
	}
	got := SummarizeTranscript(events, 400)
	if strings.Contains(got, "old meta") || strings.Contains(got, "older question") {
		t.Fatalf("summary kept stale or injected context:\n%s", got)
	}
	if !strings.Contains(got, "最新提问: 迁移中心网关到 demo-cloud") ||
		!strings.Contains(got, "最新回复: 已完成端口实测，8443 可直连，PR: https://example.invalid/pr/42") {
		t.Fatalf("unexpected summary:\n%s", got)
	}
}

func TestSummarizeTranscriptDoesNotPairAnUnansweredPromptWithAnOlderReply(t *testing.T) {
	events := []engine.Event{
		{Type: engine.TypeUser, Text: "older question"},
		{Type: engine.TypeAssistant, Text: "older answer"},
		{Type: engine.TypeUser, Text: "latest question"},
	}
	if got, want := SummarizeTranscript(events, 400), "最新提问: latest question"; got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}
}

func TestSummarizeTranscriptOmitsTextWithNoRuneBudget(t *testing.T) {
	events := []engine.Event{
		{Type: engine.TypeUser, Text: "a long question"},
		{Type: engine.TypeAssistant, Text: "好呀"},
	}
	if got, want := SummarizeTranscript(events, 2), "最新回复: 好呀"; got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}
}

func TestBuildTaskContextEmbedsSourceSummaryAndPeers(t *testing.T) {
	root := store.Ref{Machine: "mac", Engine: "codex", NativeID: "root-1"}
	child := store.Ref{Machine: "cloud", Engine: "agy", NativeID: "child-1"}
	tasks := []Task{
		{
			Record: Record{
				ID: "h1", Source: root,
				Request: Request{Machine: "cloud", Engine: "agy", Instruction: "继续排查", UseWorkspace: true},
			},
			Child: &Child{ID: "m-child", NativeID: child.NativeID},
		},
	}
	sessions := []store.Session{
		{Ref: root, Title: "主任务", Model: "gpt-5", Status: "completed"},
		{Ref: child, ManagedID: "m-child", Title: "继续排查", Model: "gemini-4", Status: "in_progress"},
	}
	got := BuildTaskContext(TaskContextInput{
		Tasks:     tasks,
		Sessions:  sessions,
		Self:      child,
		ManagedID: "m-child",
		CWD:       "/srv/app",
		SourceSummary: func(source store.Ref) string {
			if source != root {
				t.Fatalf("unexpected source ref %v", source)
			}
			return "最新提问: 迁移网关\n最新回复: 已放行 8443"
		},
		ReadCommand: func(source store.Ref) string {
			return SourceReadCommand(source, "cloud")
		},
	})
	for _, want := range []string{
		"[oneAgent Task Group]",
		"id=mac:codex:root-1",
		"source_summary (mac:codex:root-1):",
		"最新回复: 已放行 8443",
		"http://localhost/fleet/read",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "id=cloud:agy:child-1") {
		t.Fatalf("self leaked into peers:\n%s", got)
	}
}
