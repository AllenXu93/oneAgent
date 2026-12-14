//go:build darwin || linux

package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

func TestWorkReportGeminiNativeReceipt(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	otherCWD, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, ".gemini")
	chats := filepath.Join(root, "tmp", "project", "chats")
	stage := filepath.Join(filepath.Dir(chats), "stage")
	otherChats := filepath.Join(root, "tmp", "other-project", "chats")
	for path, project := range map[string]string{stage: cwd, otherChats: otherCWD} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(path), ".project_root"), []byte(project), 0600); err != nil {
			t.Fatal(err)
		}
	}
	registry := geminiWorkTestJSON(t, map[string]any{"projects": map[string]string{cwd: "project", otherCWD: "other-project"}})
	if err := os.WriteFile(filepath.Join(root, "projects.json"), []byte(registry), 0600); err != nil {
		t.Fatal(err)
	}

	m := newMachine(t, nil, "gemini-work")
	m.cfg.Work.Roots = []string{cwd, otherCWD}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, stop := startWorkTestDaemon(t, ctx, m)
	defer stop()
	report := func(request, goal string) store.WorkRequest {
		return store.WorkRequest{RequestID: request, Engine: "gemini", CWD: cwd,
			Report: store.WorkReport{Goal: goal, Progress: "updated", Outputs: []string{"doc.md"}}}
	}
	claimed := report("claimed", "unexpected")
	claimed.NativeID = "12345678-0000-4000-8000-000000000010"
	if _, err := client.WorkReport(ctx, claimed); err == nil {
		t.Fatal("claimed native Gemini ID was accepted")
	}
	requests := []store.WorkRequest{report("normal", "confirmed"), report("read-only", "private"), report("duplicate", "ambiguous"), report("failed", "failed")}
	receipts := make([]store.WorkReceipt, len(requests))
	for i, request := range requests {
		receipts[i], err = client.WorkReport(ctx, request)
		if err != nil {
			t.Fatal(err)
		}
	}
	items, err := client.WorkList(ctx)
	if err != nil || len(items) != 0 {
		t.Fatalf("unconfirmed receipts appeared in work list: %d, %v", len(items), err)
	}

	const userID = "12345678000040008000000000000001"
	const callID = "run_shell_command-123"
	at := time.Now().UTC()
	write := func(dir, cwd, tag, kind, prompt string, receipt store.WorkReceipt, extra string) string {
		session := "12345678-0000-4000-8000-0000000000" + tag
		var data strings.Builder
		add := func(record map[string]any) { data.WriteString(geminiWorkTestJSON(t, record)) }
		add(map[string]any{"sessionId": session, "projectHash": fmt.Sprintf("%x", sha256.Sum256([]byte(cwd))), "kind": kind})
		add(map[string]any{"id": userID, "type": "user", "timestamp": at, "content": []any{map[string]string{"text": prompt}}})
		// Ordinary native tool responses are represented as user messages too.
		add(map[string]any{"id": "12345678-0000-4000-8000-000000000002", "type": "user", "timestamp": at,
			"content": []any{map[string]any{"functionResponse": map[string]string{"name": "read_file"}}}})
		add(map[string]any{"id": "12345678-0000-4000-8000-000000000004", "type": "user", "timestamp": at,
			"content": []any{map[string]string{"text": "<hook_context>fixture</hook_context>"}}})
		response := map[string]any{"id": callID, "name": "run_shell_command", "response": map[string]string{
			"output": "Output: " + geminiWorkTestJSON(t, receipt) + extra + "\nProcess Group PGID: 4242"}}
		call := map[string]any{"id": callID, "name": "run_shell_command", "timestamp": at, "status": "success",
			"args":   map[string]string{"command": "/usr/local/bin/oneagent work report --stdin --format lines --file-fallback <<'EOF'\ngoal: confirmed\nprogress: updated\nEOF"},
			"result": []any{map[string]any{"functionResponse": response}}}
		msg := map[string]any{"id": "12345678-0000-4000-8000-000000000003", "type": "gemini", "timestamp": at, "toolCalls": []any{call}}
		add(msg)
		// Appending an update to a message keeps the message and call identities.
		add(msg)
		add(map[string]any{"$set": map[string]any{"lastUpdated": at}})
		if err := os.WriteFile(filepath.Join(dir, "session-"+tag+".jsonl"), []byte(data.String()), 0600); err != nil {
			t.Fatal(err)
		}
		return session
	}
	write(otherChats, otherCWD, "11", "main", "Write work progress", receipts[0], "")
	write(stage, cwd, "12", "subagent", "Write work progress", receipts[0], "")
	write(stage, cwd, "13", "main", "只读，不要留档", receipts[1], "")
	write(stage, cwd, "14", "main", "Write work progress", receipts[2], "")
	write(stage, cwd, "15", "main", "Write work progress", receipts[2], "")
	write(stage, cwd, "16", "main", "Write work progress", receipts[3], "Exit Code: 1")
	sessionID := write(stage, cwd, "17", "main", "Write work progress", receipts[0], "")
	if err := os.Rename(stage, chats); err != nil {
		t.Fatal(err)
	}

	db, err := local.OpenWork(m.state)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	waitWorkTest(t, ctx, func() bool {
		items, err := client.WorkList(ctx)
		pending, pendingErr := db.PendingWork(ctx, time.Time{})
		return err == nil && pendingErr == nil && len(pending) == 2 && len(items) == 1 && items[0].Goal == "confirmed"
	})
	linked, err := db.LinkedWork(ctx)
	if err != nil || len(linked) != 1 {
		t.Fatalf("linked Gemini receipts = %d, %v", len(linked), err)
	}
	match := linked[0].Match
	if match.Engine != "gemini" || match.NativeID != sessionID || match.ConversationID != "gemini:"+sessionID ||
		match.TurnID != userID || match.CallID != callID {
		t.Fatalf("unexpected Gemini evidence: %+v", match)
	}
}

func geminiWorkTestJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data) + "\n"
}
