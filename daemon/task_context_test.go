//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/handoff"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/workspace"
)

func TestBuildTaskContextListsPeersAndExcludesSelf(t *testing.T) {
	root := store.Ref{Machine: "mac", Engine: "codex", NativeID: "codex-main"}
	agyChild := store.Ref{Machine: "mac", Engine: "agy", NativeID: "agy-native"}
	claudeChild := store.Ref{Machine: "cloud", Engine: "claude", NativeID: "claude-native"}
	tasks := []handoff.Task{
		{
			Record: handoff.Record{
				ID: "h1", Source: root,
				Request: handoff.Request{Machine: "mac", Engine: "agy", Instruction: "审查回滚逻辑", UseWorkspace: true},
			},
			Child: &handoff.Child{ID: "m-agy", NativeID: agyChild.NativeID},
		},
		{
			Record: handoff.Record{
				ID: "h2", Source: agyChild,
				Request: handoff.Request{Machine: "cloud", Engine: "claude", Instruction: "补充边界测试"},
			},
			Child: &handoff.Child{ID: "m-claude", NativeID: claudeChild.NativeID},
		},
	}
	sessions := []store.Session{
		{Ref: root, Title: "启动 Velero 前后端", Model: "gpt-6.2-sol", Status: "completed"},
		{Ref: agyChild, ManagedID: "m-agy", Title: "审查回滚逻辑", Model: "gemini-4-neon-high", Status: "in_progress"},
		{Ref: claudeChild, ManagedID: "m-claude", Title: "补充边界测试", Model: "claude-opus-4.6", Status: "completed"},
	}

	got := buildTaskContext(tasks, sessions, "mac", "agy", agyChild.NativeID, "m-agy", "/repo/k8s")
	if !strings.Contains(got, "[oneAgent Task Group]") {
		t.Fatalf("missing header: %q", got)
	}
	if !strings.Contains(got, "id=mac:codex:codex-main") || !strings.Contains(got, "id=cloud:claude:claude-native") {
		t.Fatalf("missing peers in context:\n%s", got)
	}
	if strings.Contains(got, "id=mac:agy:agy-native") {
		t.Fatalf("self session must not appear as peer:\n%s", got)
	}
	if !strings.Contains(got, "先读取来源会话") ||
		!strings.Contains(got, `"id":"codex:codex-main"`) ||
		!strings.Contains(got, `"view":"chat"`) ||
		!strings.Contains(got, "http://localhost/conversation/read") {
		t.Fatalf("missing source session read command:\n%s", got)
	}

	// Unrelated session gets no task context.
	if empty := buildTaskContext(tasks, sessions, "mac", "codex", "other-session", "", "/repo/k8s"); empty != "" {
		t.Fatalf("unrelated session got context: %q", empty)
	}
}

func TestDedupLocalWorkspaceRulesAndOfflineCache(t *testing.T) {
	stateDir := t.TempDir()
	wsDir := t.TempDir()
	shared := "# Repo Rules\nAlways run go test."
	if err := os.WriteFile(filepath.Join(wsDir, "AGENTS.md"), []byte(shared+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	reg, err := workspace.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := reg.Create("demo", wsDir)
	if err != nil {
		t.Fatal(err)
	}

	// Exact match is deduplicated for codex and agy, but kept for claude.
	if got := dedupLocalWorkspaceRules(stateDir, ws.ID, "codex", shared); got != "" {
		t.Fatalf("codex exact duplicate = %q, want empty", got)
	}
	if got := dedupLocalWorkspaceRules(stateDir, ws.ID, "agy", shared); got != "" {
		t.Fatalf("agy exact duplicate = %q, want empty", got)
	}
	if got := dedupLocalWorkspaceRules(stateDir, ws.ID, "claude", shared); got != shared {
		t.Fatalf("claude should keep shared AGENTS.md, got %q", got)
	}

	// Edited or supplemented gateway rules are preserved intact.
	withSupplement := shared + "\n\nAGY specific rule."
	if got := dedupLocalWorkspaceRules(stateDir, ws.ID, "agy", withSupplement); got != withSupplement {
		t.Fatalf("agy edited rules = %q, want full rules preserved", got)
	}

	// Offline fallback uses cached rules instead of failing.
	online := true
	lookup := workspaceRulesLookup(&stateDir, config.Config{}, func(_ context.Context, _, _ string) (string, error) {
		if !online {
			return "", errors.New("connection refused")
		}
		return withSupplement, nil
	})
	got, err := lookup(context.Background(), ws.ID, "agy")
	if err != nil || got != withSupplement {
		t.Fatalf("online lookup = %q, %v", got, err)
	}
	online = false
	got, err = lookup(context.Background(), ws.ID, "agy")
	if err != nil || got != withSupplement {
		t.Fatalf("offline fallback = %q, %v", got, err)
	}
}
