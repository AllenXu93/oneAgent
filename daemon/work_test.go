//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/daemonclient"
	"github.com/AllenXu93/oneAgent/pkg/workitem"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

func TestWorkReceiptThroughSocketAndNativeCollector(t *testing.T) {
	m := newMachine(t, nil, "work")
	cwd := t.TempDir()
	m.cfg.Work.Roots = []string{cwd}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	start, stop := startWorkTestDaemon(t, ctx, m)
	t.Cleanup(stop)
	const a = "019a0000-0000-7000-8000-000000000031"
	const b = "019a0000-0000-7000-8000-000000000032"
	const c = "019a0000-0000-7000-8000-000000000033"
	const ro = "019a0000-0000-7000-8000-000000000034"
	line := workRolloutLine
	at := time.Now().UTC()
	pathA := writeWorkRollout(t, m, a, line(at, "session_meta", map[string]any{"id": a, "cwd": cwd})+
		workRolloutMessage(at, "user", "编写部署检查文档"))
	pathB := writeWorkRollout(t, m, b, line(at, "session_meta", map[string]any{"id": b, "cwd": cwd})+
		workRolloutMessage(at, "user", "实现部署校验"))
	writeWorkRollout(t, m, ro, line(at, "session_meta", map[string]any{"id": ro, "cwd": cwd})+
		workRolloutMessage(at, "user", "只读审查，不要留档"))
	waitWorkTest(t, ctx, func() bool {
		ref := store.Ref{Engine: "codex", NativeID: ro}
		prompts, err := m.d.db.WorkLatestPrompt(ctx, ref)
		return err == nil && len(prompts) == 1
	})
	req := func(id string) store.WorkRequest {
		return store.WorkRequest{RequestID: "request-" + id, Engine: "codex", NativeID: id, CWD: cwd,
			Report: store.WorkReport{Goal: "交付 " + id, Progress: "已实现", Outputs: []string{"deliverable.md"}}}
	}
	if _, err := start.WorkReport(ctx, req(ro)); err == nil {
		t.Fatal("read-only report unexpectedly accepted")
	}
	aReceipt, err := start.WorkReport(ctx, req(a))
	if err != nil || aReceipt.State != "received" || aReceipt.Receipt == "" {
		t.Fatalf("receive: %+v, %v", aReceipt, err)
	}
	again, err := start.WorkReport(ctx, req(a))
	if err != nil || again != aReceipt {
		t.Fatalf("request id replay: %+v, %v", again, err)
	}
	bReceipt, err := start.WorkReport(ctx, req(b))
	if err != nil {
		t.Fatal(err)
	}
	items, err := start.WorkList(ctx)
	if err != nil || len(items) != 0 {
		t.Fatalf("list before evidence: %+v, %v", items, err)
	}
	encode := func(receipt store.WorkReceipt) string {
		data, err := json.Marshal(receipt)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	at = time.Now().UTC()
	// Wrong source with an otherwise valid invocation, plus user-pasted text.
	appendTo(t, pathB, workRolloutReport(at, "wrong-source", encode(aReceipt)))
	appendTo(t, pathA, workRolloutMessage(at, "user", encode(aReceipt)))
	appendTo(t, pathB, workRolloutReport(at, "own-source", encode(bReceipt)))
	waitWorkTest(t, ctx, func() bool {
		items, err := start.WorkList(ctx)
		return err == nil && len(items) == 1 && items[0].Goal == req(b).Report.Goal
	})
	stop()

	at = time.Now().UTC()
	fork := line(at, "session_meta", map[string]any{"id": c, "cwd": cwd, "forked_from_id": a})
	writeWorkRollout(t, m, c, fork+workRolloutMessage(at, "user", "编写部署检查文档")+
		workRolloutReport(at, "copied-call", encode(aReceipt)))
	appendTo(t, pathA, workRolloutMessage(at, "user", `# AGENTS.md
<INSTRUCTIONS>
只读或不留档时跳过
</INSTRUCTIONS>
编写部署检查文档`)+
		workRolloutCodeModeReport(at, "real-call", encode(aReceipt))+workRolloutMessage(at, "assistant", "完成"))
	start, stop = startWorkTestDaemon(t, ctx, m)
	t.Cleanup(stop)
	waitWorkTest(t, ctx, func() bool {
		items, err := start.WorkList(ctx)
		return err == nil && len(items) == 2 &&
			slices.ContainsFunc(items, func(item store.WorkItem) bool { return item.Goal == req(a).Report.Goal })
	})
	raw, _, err := m.d.db.ReadEvents(ctx, store.Ref{Engine: "codex", NativeID: a}, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range raw {
		if event.TurnID != "" {
			t.Fatalf("fixture must exercise missing raw turn ids: %+v", event)
		}
	}
	canonical, err := m.d.db.ConversationEvents(ctx, "codex:"+a, 0)
	if err != nil || !slices.ContainsFunc(canonical, func(event local.CursorEvent) bool {
		return event.Event.Type == engine.TypeToolResult && event.Event.CallID == "real-call" && strings.HasPrefix(event.Event.TurnID, "history_")
	}) {
		t.Fatalf("missing canonical tool result: %v, %v", canonical, err)
	}
}

func TestWorkSupplementsOnlyFreshAllowedFileWrite(t *testing.T) {
	m := newMachine(t, nil, "work")
	cwd := t.TempDir()
	m.cfg.Work.Roots = []string{cwd}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "deliverable.md"), []byte("created"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "hidden.md"), []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(cwd, "external")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	client, stop := startWorkTestDaemon(t, ctx, m)
	defer stop()

	at := time.Now().UTC()
	const id = "019a0000-0000-7000-8000-000000000035"
	writeWorkRollout(t, m, id,
		workRolloutLine(at, "session_meta", map[string]any{"id": id, "cwd": cwd})+
			workRolloutMessage(at, "user", "编写本地交付文档")+
			workRolloutTool(at, "custom_tool_call", "write-call", "apply_patch", "*** Begin Patch")+
			workRolloutTool(at, "custom_tool_call_output", "write-call", "", "Exit code: 0\nWall time: 0 seconds\nOutput:\nSuccess. Updated the following files:\nA deliverable.md\n")+
			workRolloutTool(at, "custom_tool_call", "write-again", "apply_patch", "*** Begin Patch")+
			workRolloutTool(at, "custom_tool_call_output", "write-again", "", "Success. Updated the following files:\nM ./deliverable.md")+
			workRolloutCodeModeReport(at, "failed-report", "local daemon socket: operation not permitted")+
			workRolloutMessage(at, "assistant", "完成"))
	waitWorkTest(t, ctx, func() bool {
		items, err := client.WorkList(ctx)
		return err == nil && len(items) == 1 && items[0].Goal == "交付 deliverable.md" &&
			len(items[0].LocalOutputs) == 0 && slices.Equal(items[0].Outputs, []string{"deliverable.md"})
	})
	if _, err := client.WorkReport(ctx, store.WorkRequest{RequestID: "outside", Engine: "codex", NativeID: id,
		CWD: filepath.Join(cwd, "external"), Report: store.WorkReport{Goal: "do work", Progress: "done"}}); err == nil {
		t.Fatal("symlink outside the scope accepted")
	}
}

func TestWorkSupplementsCodexCodeModeFileWrite(t *testing.T) {
	m := newMachine(t, nil, "work")
	cwd := t.TempDir()
	m.cfg.Work.Roots = []string{cwd}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	client, stop := startWorkTestDaemon(t, ctx, m)
	defer stop()

	const prefix = "Script completed\nWall time 0.1 seconds\nOutput:\n"
	const content = "# Rehearsal\n- Check the room.\n"
	quoted := func(value string) string {
		text, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	command := "(set -o noclobber; cat > shell.md <<'EOF'\n" + content + "EOF\n) && cat shell.md"
	for _, tc := range []struct{ id, name, code, output string }{
		{"019a0000-0000-7000-8000-000000000071", "patch.md",
			"text(await tools.apply_patch(" + quoted("*** Begin Patch\n*** Add File: patch.md\n+# Rehearsal\n+- Check the room.\n*** End Patch") + "));", prefix + "{}"},
		{"019a0000-0000-7000-8000-000000000072", "shell.md",
			"text(await tools.exec_command({cmd:" + quoted(command) + ",\"workdir\":" + quoted(cwd) + "}))",
			prefix + "{\"exit_code\":0,\"output\":" + quoted(content) + "}"},
	} {
		if err := os.WriteFile(filepath.Join(cwd, tc.name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		at := time.Now().UTC()
		writeWorkRollout(t, m, tc.id,
			workRolloutLine(at, "session_meta", map[string]any{"id": tc.id, "cwd": cwd})+
				workRolloutMessage(at, "user", "编写本地彩排文档")+
				workRolloutTool(at, "custom_tool_call", "code-mode-write", "exec", tc.code)+
				workRolloutTool(at, "custom_tool_call_output", "code-mode-write", "", tc.output)+
				workRolloutMessage(at, "assistant", "完成"))
	}
	waitWorkTest(t, ctx, func() bool {
		items, err := client.WorkList(ctx)
		if err != nil || len(items) != 2 {
			return false
		}
		for _, path := range []string{"patch.md", "shell.md"} {
			if !slices.ContainsFunc(items, func(item store.WorkItem) bool {
				if item.Goal != "交付 "+path {
					return false
				}
				if path == "patch.md" {
					return len(item.LocalOutputs) == 0 && slices.Equal(item.Outputs, []string{path})
				}
				return len(item.LocalOutputs) == 1 && filepath.Base(item.LocalOutputs[0]) == path
			}) {
				return false
			}
		}
		return true
	})
}

func startWorkTestDaemon(t *testing.T, ctx context.Context, m *machine) (*daemonclient.ConversationClient, func()) {
	t.Helper()
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- Run(run, Options{Config: m.cfg, StateDir: m.state, Log: os.Stderr})
	}()
	var client *daemonclient.ConversationClient
	waitWorkTest(t, ctx, func() bool {
		var err error
		client, err = daemonclient.ConnectWork(daemonclient.Options{StateDir: m.state})
		if err != nil {
			return false
		}
		probe, stop := context.WithTimeout(ctx, 100*time.Millisecond)
		defer stop()
		_, err = client.WorkList(probe)
		if err != nil {
			client.Close()
		}
		return err == nil
	})
	return client, sync.OnceFunc(func() {
		client.Close()
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
}

func waitWorkTest(t *testing.T, ctx context.Context, ready func() bool) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !ready() {
		select {
		case <-ctx.Done():
			t.Fatal("timed out waiting for local work state")
		case <-tick.C:
		}
	}
}

func writeWorkRollout(t *testing.T, m *machine, id, content string) string {
	t.Helper()
	path := filepath.Join(m.cfg.Collect.Dirs["codex"], "sessions", "rollout-"+id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func workRolloutLine(at time.Time, typ string, payload map[string]any) string {
	data, err := json.Marshal(map[string]any{"timestamp": at, "type": typ, "payload": payload})
	if err != nil {
		panic(err)
	}
	return string(data) + "\n"
}

func workRolloutMessage(at time.Time, role, text string) string {
	return workRolloutLine(at, "response_item", map[string]any{"type": "message", "role": role, "content": text, "phase": "final_answer"})
}

func workRolloutTool(at time.Time, typ, call, name, value string) string {
	p := map[string]any{"type": typ, "call_id": call, "name": name}
	if strings.HasSuffix(typ, "_output") {
		p["output"] = value
	} else {
		p["input"] = value
	}
	return workRolloutLine(at, "response_item", p)
}

func workRolloutReport(at time.Time, call, report string) string {
	payload, _ := json.Marshal(map[string]string{"cmd": "/usr/local/bin/oneagent work report --stdin <<'JSON'\n{}\nJSON"})
	return workRolloutTool(at, "function_call", call, "exec_command", string(payload)) +
		workRolloutTool(at, "function_call_output", call, "", fmt.Sprintf("Chunk ID: result\nWall time: 0.042 seconds\nProcess exited with code 0\nFinal Output:\n%s\n", report))
}

func workRolloutCodeModeReport(at time.Time, call, report string) string {
	command, _ := json.Marshal("'/usr/local/bin/oneagent-canary' work report --stdin <<'JSON'\n{}\nJSON")
	code := fmt.Sprintf("text((await tools.exec_command({cmd:%s,workdir:\"/local project\"})).output);", command)
	return workRolloutTool(at, "custom_tool_call", call, "exec", code) +
		workRolloutTool(at, "custom_tool_call_output", call, "", "Script completed\nWall time 0.1 seconds\nOutput:\n"+report+"\n")
}

func TestWorkCommandRequiresDirectInvocation(t *testing.T) {
	build := func(tool, code string) engine.Event {
		payload, _ := json.Marshal(code)
		return engine.Event{Type: engine.TypeToolUse, Tool: tool, Input: payload}
	}
	for _, args := range []string{
		`cmd:"oneagent work report --stdin"`,
		`cmd:"oneagent work report --stdin",workdir:"/a project/test"`,
		`workdir: "/a project/test", cmd: "oneagent work report --stdin"`,
		`"workdir": "/a project/test", "cmd": "oneagent work report --stdin"`,
	} {
		if !engine.IsWorkReportCommand(build("exec", "text((await tools.exec_command({"+args+"})).output)")) {
			t.Errorf("missed direct report: %s", args)
		}
	}
	for _, code := range []string{
		`text((await tools.exec_command({cmd:"oneagent work report --stdin",workdir:getPath()})).output)`,
		`text((await tools.exec_command({cmd:"oneagent work report --stdin",cmd:"echo mock"})).output)`,
		`text((await tools.exec_command({cmd:"oneagent work report --stdin",workdir:"/a",workdir:"/b"})).output)`,
		`text("oneagent work report --stdin")`,
		`text((await tools.exec_command({cmd:"echo oneagent work report --stdin"})).output)`,
		`text((await tools.exec_command({cmd:"oneagent work report --stdin"})).output); text("extra")`,
	} {
		if engine.IsWorkReportCommand(build("exec", code)) {
			t.Errorf("accepted non-report command: %s", code)
		}
	}
	receipt := strings.Repeat("a", 32)
	valid := `{"state":"received","receipt":"` + receipt + `"}`
	for _, output := range []string{"arbitrary output\n" + valid, valid + "\nmore", "Process exited with code 1\nOutput:\n" + valid} {
		if workReceiptOutput(output, receipt) {
			t.Errorf("accepted unrelated or failed receipt: %q", output)
		}
	}
}

func TestWorkDiscardsReceiptWhenDelayedPromptForbidsRecording(t *testing.T) {
	m := newMachine(t, nil, "work")
	cwd := t.TempDir()
	m.cfg.Work.Roots = []string{cwd}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	client, stop := startWorkTestDaemon(t, ctx, m)
	defer stop()

	const id = "019a0000-0000-7000-8000-000000000036"
	receipt, err := client.WorkReport(ctx, store.WorkRequest{RequestID: "delayed-read-only",
		Engine: "codex", NativeID: id, CWD: cwd,
		Report: store.WorkReport{Goal: "Sensitive scope", Progress: "Temporary report", Outputs: []string{"draft.md"}}})
	if err != nil {
		t.Fatal(err)
	}
	db, err := local.OpenWork(m.state)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pending, err := db.PendingWork(ctx, time.Now().Add(-time.Minute))
	if err != nil || len(pending) != 1 {
		t.Fatalf("expected one provisional receipt: count=%d %v", len(pending), err)
	}
	at := time.Now().UTC()
	data, _ := json.Marshal(receipt)
	writeWorkRollout(t, m, id, workRolloutLine(at, "session_meta", map[string]any{"id": id, "cwd": cwd})+
		workRolloutMessage(at, "user", "只读审查，不要留档")+
		workRolloutReport(at, "excluded-call", string(data)))
	waitWorkTest(t, ctx, func() bool {
		pending, err := db.PendingWork(ctx, time.Now().Add(-time.Minute))
		return err == nil && len(pending) == 0
	})
	items, err := client.WorkList(ctx)
	if err != nil || len(items) != 0 {
		t.Fatalf("read-only scope became an item: %+v, %v", items, err)
	}
}

func TestWorkClaudeNativeBashReceipt(t *testing.T) {
	m := newMachine(t, nil, "work")
	cwd := t.TempDir()
	m.cfg.Work.Roots = []string{cwd}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	client, stop := startWorkTestDaemon(t, ctx, m)
	defer stop()

	const id = "019a0000-0000-7000-8000-000000000037"
	receipt, err := client.WorkReport(ctx, store.WorkRequest{RequestID: "claude", Engine: "claude", NativeID: id, CWD: cwd,
		Report: store.WorkReport{Goal: "编写部署检查文档", Progress: "已完成", Outputs: []string{"docs/checks.md"}}})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	line := func(typ string, content any) string {
		data, err := json.Marshal(map[string]any{"type": typ, "sessionId": id, "timestamp": at, "cwd": cwd, "message": map[string]any{"content": content}})
		if err != nil {
			t.Fatal(err)
		}
		return string(data) + "\n"
	}
	data, _ := json.Marshal(receipt)
	m.writeClaude(id, line("user", "编写部署检查文档")+
		line("assistant", []any{map[string]any{"type": "tool_use", "id": "toolu_1", "name": "Bash",
			"input": map[string]string{"command": "'/usr/local/bin/oneagent' work report --stdin --format lines <<'REPORT'\ngoal: example\nprogress: done\nREPORT"}}})+
		line("user", []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_1", "content": string(data)}}))
	waitWorkTest(t, ctx, func() bool {
		items, err := client.WorkList(ctx)
		return err == nil && len(items) == 1 && items[0].Goal == "编写部署检查文档"
	})
}

func TestWorkManagedReportPendingUntilNativeMapping(t *testing.T) {
	m := newMachine(t, nil, "work")
	cwd := t.TempDir()
	m.cfg.Work.Roots = []string{cwd}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	const managed = "1234567890abcdef12345678"
	const native = "019a0000-0000-7000-8000-000000000038"
	const goal = "交付托管会话测试"
	at := time.Now().UTC()
	run := session.Session{ID: managed, Engine: "codex", CWD: cwd, Status: session.StatusCompleted,
		TurnID: "managed-turn", Created: at, Updated: at}
	dir := filepath.Join(m.state, managed)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	writeRun := func() {
		t.Helper()
		data, err := json.Marshal(run)
		if err != nil {
			t.Fatal(err)
		}
		tmp := filepath.Join(dir, "temporary-metadata")
		if err = os.WriteFile(tmp, data, 0600); err != nil {
			t.Fatal(err)
		}
		if err = os.Rename(tmp, filepath.Join(dir, "metadata.json")); err != nil {
			t.Fatal(err)
		}
	}
	writeRun()
	client, stop := startWorkTestDaemon(t, ctx, m)
	defer stop()
	receipt, err := client.WorkReport(ctx, store.WorkRequest{RequestID: "managed", ManagedID: managed, CWD: cwd,
		Report: store.WorkReport{Goal: goal, Progress: "验证完成", Outputs: []string{"docs/checks.md"}}})
	if err != nil {
		t.Fatal(err)
	}

	at = time.Now().UTC()
	data, _ := json.Marshal(receipt)
	worker := engine.Event{Type: engine.TypeUser, Time: at, TurnID: run.TurnID, Text: goal}
	journal, _ := json.Marshal(worker)
	reply, _ := json.Marshal(engine.Event{Type: engine.TypeAssistant, Time: at, TurnID: run.TurnID, Text: "验收完成"})
	journal = append(append(append(journal, '\n'), reply...), '\n')
	if err = os.WriteFile(filepath.Join(dir, "events.jsonl"), journal, 0600); err != nil {
		t.Fatal(err)
	}
	run.NativeID = native
	run.Updated = at.Add(time.Second)
	writeRun()
	writeWorkRollout(t, m, native, workRolloutLine(at, "session_meta", map[string]any{"id": native, "cwd": cwd})+
		workRolloutMessage(at, "user", goal)+workRolloutReport(at, "managed-call", string(data))+
		workRolloutMessage(at, "assistant", "验收完成"))
	waitWorkTest(t, ctx, func() bool {
		items, err := client.WorkList(ctx)
		return err == nil && len(items) == 1 && items[0].Goal == goal
	})
}

func TestWorkSkipsFallbackForMultipleWrittenPaths(t *testing.T) {
	m := newMachine(t, nil, "work")
	cwd := t.TempDir()
	m.cfg.Work.Roots = []string{cwd}
	for _, file := range []string{"first.md", "second.md"} {
		if err := os.WriteFile(filepath.Join(cwd, file), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	client, stop := startWorkTestDaemon(t, ctx, m)
	defer stop()

	const id = "019a0000-0000-7000-8000-000000000039"
	at := time.Now().UTC()
	writeWorkRollout(t, m, id,
		workRolloutLine(at, "session_meta", map[string]any{"id": id, "cwd": cwd})+
			workRolloutMessage(at, "user", "编写两份文档")+
			workRolloutTool(at, "custom_tool_call", "write-first", "apply_patch", "*** Begin Patch")+
			workRolloutTool(at, "custom_tool_call_output", "write-first", "", "Success. Updated the following files:\nA first.md")+
			workRolloutTool(at, "custom_tool_call", "write-second", "apply_patch", "*** Begin Patch")+
			workRolloutTool(at, "custom_tool_call_output", "write-second", "", "Success. Updated the following files:\nA second.md")+
			workRolloutMessage(at, "assistant", "完成"))
	waitWorkTest(t, ctx, func() bool {
		events, err := m.d.db.ConversationEvents(ctx, "codex:"+id, 0)
		return err == nil && len(events) == 6
	})
	// Reconcile the same source synchronously as the bus worker so the check
	// doesn't race the asynchronous publication of a fallback.
	workDB, err := local.OpenWork(m.state)
	if err != nil {
		t.Fatal(err)
	}
	defer workDB.Close()
	m.d.cfg = m.cfg
	m.d.conversations = newConversations(m.d.sessions, m.d.db)
	m.d.work = workitem.New(workDB)
	m.d.supplementWork(ctx, store.Ref{Engine: "codex", NativeID: id}, at.Add(-time.Second))
	items, err := client.WorkList(ctx)
	if err != nil || len(items) != 0 {
		t.Fatalf("multi-file work was reduced to a single item: %+v, %v", items, err)
	}
}

func TestWorkRecoversPendingCodexReceiptFromMergedWorkerTurn(t *testing.T) {
	for _, tc := range []struct {
		name             string
		workerCommand    string
		duplicateResult  bool
		wholeResult      bool
		truncatedResult  bool
		nativeSteering   string
		workerAdditional string
		matched          bool
		discarded        bool
	}{
		{name: "matching evidence", matched: true},
		{name: "matching whole tool result", wholeResult: true, matched: true},
		{name: "different worker command", workerCommand: "/usr/local/bin/oneagent-canary work report --stdin <<'JSON'\n{ }\nJSON"},
		{name: "duplicate worker result", duplicateResult: true},
		{name: "truncated native tool output", truncatedResult: true},
		{name: "another native prompt between call and result", nativeSteering: "改做另一件事"},
		{name: "worker opt-out", workerAdditional: "不要记录本轮", discarded: true},
		{name: "unrelated worker opt-out", workerCommand: "echo stale", workerAdditional: "不要记录本轮"},
		{name: "native opt-out", nativeSteering: "只读，不要留档"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newMachine(t, nil, "work")
			cwd := t.TempDir()
			m.cfg.Work.Roots = []string{cwd}
			m.d.cfg = m.cfg
			m.d.conversations = newConversations(m.d.sessions, m.d.db)
			workDB, err := local.OpenWork(m.state)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = workDB.Close() })
			m.d.work = workitem.New(workDB)
			ctx := context.Background()
			const native = "019a0000-0000-7000-8000-000000000039"
			const managed = "1234567890abcdef12345678"
			const turnID = "work-turn"
			const prompt = "完成部署检查"
			const thinking = "核对检查结果"
			receipt, err := m.d.reportWork(ctx, store.WorkRequest{RequestID: "worker-evidence", Engine: "codex", NativeID: native, CWD: cwd,
				Report: store.WorkReport{Goal: prompt, Progress: "已完成", Outputs: []string{"docs/checks.md"}}})
			if err != nil {
				t.Fatal(err)
			}
			output, err := json.Marshal(receipt)
			if err != nil {
				t.Fatal(err)
			}
			at := time.Now().UTC()
			const nativeCommand = "'/usr/local/bin/oneagent-canary' work report --stdin <<'JSON'\n{\"status\":\"done\"}\nJSON"
			commandJSON, _ := json.Marshal(nativeCommand)
			code := fmt.Sprintf("text((await tools.exec_command({cmd:%s,workdir:\"/allowed workspace\",max_output_tokens:50})).output);", commandJSON)
			nativeOutput := string(output)
			if tc.wholeResult {
				code = fmt.Sprintf("text(await tools.exec_command({cmd:%s,max_output_tokens:50}));", commandJSON)
				stdout, _ := json.Marshal(nativeOutput)
				nativeOutput = `{"exit_code":0,"original_token_count":15,"output":` + string(stdout) + "}"
			}
			nativeCall := workRolloutTool(at.Add(time.Second), "custom_tool_call", "native-call", "exec", code)
			if tc.truncatedResult {
				nativeOutput = strings.TrimSuffix(nativeOutput, "}")
			}
			nativeResult := workRolloutTool(at.Add(time.Second), "custom_tool_call_output", "native-call", "",
				"Script completed\nWall time 0.1 seconds\nOutput:\n"+nativeOutput+"\n")
			nativeSteering := ""
			if tc.nativeSteering != "" {
				nativeSteering = workRolloutMessage(at.Add(time.Second), "user", tc.nativeSteering)
			}
			writeWorkRollout(t, m, native, workRolloutLine(at, "session_meta", map[string]any{"id": native, "cwd": cwd})+
				workRolloutMessage(at, "user", prompt)+
				workRolloutLine(at, "response_item", map[string]any{"type": "reasoning", "summary": []map[string]string{{"text": thinking}}})+
				nativeCall+nativeSteering+nativeResult+
				workRolloutMessage(at.Add(2*time.Second), "assistant", "完成"))
			dir := filepath.Join(m.state, managed)
			if err = os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			run := session.Session{ID: managed, Engine: "codex", NativeID: native, CWD: cwd, Status: session.StatusCompleted,
				TurnID: turnID, Created: at, Updated: at.Add(2 * time.Second)}
			metadata, err := json.Marshal(run)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(dir, "metadata.json"), metadata, 0600); err != nil {
				t.Fatal(err)
			}
			command := `/bin/zsh -lc "'/usr/local/bin/oneagent-canary' work report --stdin <<'JSON'` + "\n" + `{\"status\":\"done\"}` + "\n" + `JSON"`
			if tc.workerCommand != "" {
				command = tc.workerCommand
			}
			worker := []engine.Event{
				{Type: engine.TypeUser, Time: at, TurnID: turnID, Text: prompt},
				{Type: engine.TypeThinking, Time: at, TurnID: turnID, Text: thinking},
				{Type: engine.TypeToolUse, Time: at.Add(time.Second), TurnID: turnID, Tool: "shell", Kind: engine.ToolKindShell, CallID: "worker-call", Command: command},
				{Type: engine.TypeToolResult, Time: at.Add(time.Second), TurnID: turnID, Tool: "shell", CallID: "worker-call", Output: string(output)},
			}
			if tc.duplicateResult {
				worker = append(worker, worker[len(worker)-1])
			}
			if tc.workerAdditional != "" {
				worker = append(worker, engine.Event{Type: engine.TypeUser, Time: at.Add(2 * time.Second), TurnID: turnID, Text: tc.workerAdditional})
			}
			var journal strings.Builder
			enc := json.NewEncoder(&journal)
			for _, event := range worker {
				if err = enc.Encode(event); err != nil {
					t.Fatal(err)
				}
			}
			if err = os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(journal.String()), 0600); err != nil {
				t.Fatal(err)
			}
			m.sync()
			ref := store.Ref{Engine: "codex", NativeID: native}
			conversation, err := m.d.workConversation(ctx, ref, "")
			if err != nil {
				t.Fatal(err)
			}
			turn, _, err := m.d.db.ConversationTurn(ctx, conversation.ID, turnID)
			if err != nil || !slices.ContainsFunc(turn, func(row local.CursorEvent) bool { return row.Event.CallID == "worker-call" }) ||
				slices.ContainsFunc(turn, func(row local.CursorEvent) bool { return row.Event.CallID == "native-call" }) {
				t.Fatalf("fixture must retain the worker pair and omit the native pair: %d events, err=%v", len(turn), err)
			}
			m.d.reconcileWork(ctx, nil, true, at)
			m.d.reconcileWork(ctx, nil, true, at)
			items, err := m.d.work.List(ctx)
			if err != nil || tc.matched && (len(items) != 1 || items[0].Goal != prompt) || !tc.matched && len(items) != 0 {
				t.Fatalf("receipt match = %d items, want match %t, err=%v", len(items), tc.matched, err)
			}
			pending, err := m.d.work.Pending(ctx)
			if wantPending := !tc.matched && !tc.discarded; err != nil || (len(pending) == 1) != wantPending {
				t.Fatalf("receipt pending = %d, want pending %t, err=%v", len(pending), wantPending, err)
			}
		})
	}
}

func TestWorkCodexWholeToolResultReceipt(t *testing.T) {
	const whole = "text(await tools.exec_command({cmd:COMMAND,max_output_tokens:50}));"
	const stdout = "text((await tools.exec_command({cmd:COMMAND,max_output_tokens:50})).output);"
	const wrapper = "Script completed\nWall time 0.2 seconds\nOutput:\n"
	const envelope = `{"chunk_id":"abc123","wall_time_seconds":0.2,"exit_code":0,"original_token_count":15,"output":STDOUT}`
	for _, tc := range []struct {
		name       string
		script     string
		result     string
		mutateBody func(string) string
		working    bool
		optOut     bool
	}{
		{name: "whole tool result", script: whole, result: wrapper + envelope, working: true},
		{name: "whole tool result opt-out", script: whole, result: wrapper + envelope, optOut: true},
		{name: "legacy Code Mode stdout", script: stdout, result: wrapper + "BODY", working: true},
		{name: "stdout selector cannot unwrap a whole result", script: stdout, result: wrapper + envelope},
		{name: "direct shell cannot unwrap a whole result", result: wrapper + envelope},
		{name: "whole selector needs the typed result", script: whole, result: wrapper + "BODY"},
		{name: "whole result needs the tool envelope", script: whole, result: envelope},
		{name: "whole result requires one script call", script: whole + stdout, result: wrapper + envelope},
		{name: "whole result with additional property expression", script: strings.Replace(whole, ",max_output_tokens:50", ",max_output_tokens:setLimit()", 1), result: wrapper + envelope},
		{name: "missing exit code", script: whole, result: wrapper + strings.Replace(envelope, `"exit_code":0,`, "", 1)},
		{name: "null exit code", script: whole, result: wrapper + strings.Replace(envelope, `"exit_code":0`, `"exit_code":null`, 1)},
		{name: "string exit code", script: whole, result: wrapper + strings.Replace(envelope, `"exit_code":0`, `"exit_code":"0"`, 1)},
		{name: "nonzero exit code", script: whole, result: wrapper + strings.Replace(envelope, `"exit_code":0`, `"exit_code":1`, 1)},
		{name: "ongoing command", script: whole, result: wrapper + strings.Replace(envelope, `"output":`, `"session_id":42,"output":`, 1)},
		{name: "running flag", script: whole, result: wrapper + strings.Replace(envelope, `"output":`, `"running":true,"output":`, 1)},
		{name: "truncated flag", script: whole, result: wrapper + strings.Replace(envelope, `"output":`, `"truncated":true,"output":`, 1)},
		{name: "over output token limit", script: whole, result: wrapper + strings.Replace(envelope, `"original_token_count":15`, `"original_token_count":51`, 1)},
		{name: "tool omitted original token count with cap", script: whole, result: wrapper + strings.Replace(envelope, `"original_token_count":15,`, "", 1)},
		{name: "outer duplicate key", script: whole, result: wrapper + strings.Replace(envelope, `"exit_code":0,`, `"exit_code":1,"ex\u0069t_code":0,`, 1)},
		{name: "outer duplicate output", script: whole, result: wrapper + strings.Replace(envelope, `"output":STDOUT`, `"output":"fake","output":STDOUT`, 1)},
		{name: "output must be a string", script: whole, result: wrapper + strings.Replace(envelope, "STDOUT", "BODY", 1)},
		{name: "inner duplicate key", script: whole, result: wrapper + envelope, mutateBody: func(body string) string {
			return strings.Replace(body, `"state":"received"`, `"state":"pending","st\u0061te":"received"`, 1)
		}},
		{name: "inner omitted tail", script: whole, result: wrapper + envelope, mutateBody: func(body string) string { return strings.TrimSuffix(body, "}") }},
		{name: "inner stdout wrapper", script: whole, result: wrapper + envelope, mutateBody: func(body string) string { return wrapper + body }},
		{name: "outer trailing data", script: whole, result: wrapper + envelope + "\n{}"},
		{name: "inner trailing data", script: whole, result: wrapper + envelope, mutateBody: func(body string) string { return body + "\n{}" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newMachine(t, nil, "work")
			cwd := t.TempDir()
			m.cfg.Work.Roots = []string{cwd}
			m.d.cfg = m.cfg
			m.d.conversations = newConversations(m.d.sessions, m.d.db)
			workDB, err := local.OpenWork(m.state)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = workDB.Close() })
			m.d.work = workitem.New(workDB)
			ctx := context.Background()
			const native = "019a0000-0000-7000-8000-000000000040"
			const goal = "编写部署运行手册"
			receipt, err := m.d.reportWork(ctx, store.WorkRequest{RequestID: "whole", Engine: "codex", NativeID: native, CWD: cwd,
				Report: store.WorkReport{Goal: goal, Progress: "部署运行手册已完成", Outputs: []string{"docs/checks.md"}}})
			if err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(receipt)
			if err != nil {
				t.Fatal(err)
			}
			if tc.mutateBody != nil {
				body = []byte(tc.mutateBody(string(body)))
			}
			quotedBody, err := json.Marshal(string(body))
			if err != nil {
				t.Fatal(err)
			}
			at := time.Now().UTC()
			prompt := "完成部署文件"
			if tc.optOut {
				prompt = "只读，不要留档"
			}
			const command = "'/usr/local/bin/oneagent-canary' work report --stdin <<'JSON'\n{}\nJSON"
			var evidence string
			if tc.script == "" {
				args, _ := json.Marshal(map[string]string{"cmd": command})
				evidence = workRolloutTool(at, "function_call", "report-call", "exec_command", string(args))
			} else {
				commandJSON, _ := json.Marshal(command)
				code := strings.ReplaceAll(tc.script, "COMMAND", string(commandJSON))
				evidence = workRolloutTool(at, "custom_tool_call", "report-call", "exec", code)
			}
			result := strings.NewReplacer("STDOUT", string(quotedBody), "BODY", string(body)).Replace(tc.result)
			evidence += workRolloutTool(at, "custom_tool_call_output", "report-call", "", result)
			writeWorkRollout(t, m, native, workRolloutLine(at, "session_meta", map[string]any{"id": native, "cwd": cwd})+
				workRolloutMessage(at, "user", prompt)+evidence+workRolloutMessage(at, "assistant", "完成"))
			m.sync()
			m.d.reconcileWork(ctx, nil, true, at)
			items, err := m.d.work.List(ctx)
			if err != nil || tc.working && (len(items) != 1 || items[0].Goal != goal) || !tc.working && len(items) != 0 {
				t.Fatalf("receipt match = %d items, want match %t, err=%v", len(items), tc.working, err)
			}
			pending, err := m.d.work.Pending(ctx)
			if wantPending := !tc.working && !tc.optOut; err != nil || (len(pending) == 1) != wantPending {
				t.Fatalf("receipt pending = %d, want pending %t, err=%v", len(pending), wantPending, err)
			}
		})
	}
}
