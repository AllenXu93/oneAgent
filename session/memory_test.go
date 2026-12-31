//go:build darwin || linux

package session

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/memory"
)

func TestProjectMemoryAcrossWorkers(t *testing.T) {
	h := newHarness(t)
	s, err := memory.Open(h.state, h.dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Enable(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	h.waitFor(h.run("记住：代号=bluebird").ID, StatusCompleted)
	if err = os.Remove(h.args); err != nil {
		t.Fatal(err)
	}
	started, err := h.manager.Run(t.Context(), RunParams{
		Engine: "claude", Bin: h.fake, CWD: h.dir,
		Turn: TurnSpec{Prompt: "代号是什么", RuntimeContext: "existing-task"},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.waitFor(started.ID, StatusCompleted)
	got := strings.Join(h.argvLines(), "\n")
	if !strings.Contains(got, "existing-task") || !strings.Contains(got, "bluebird") {
		t.Fatal(got)
	}
	if err = os.Remove(h.args); err != nil {
		t.Fatal(err)
	}
	if _, err = h.send(started.ID, "bluebird"); err != nil {
		t.Fatal(err)
	}
	h.waitForText(started.ID, "echo bluebird")
	h.waitFor(started.ID, StatusCompleted)
	if lines := h.argvLines(); len(lines) == 0 || !strings.Contains(lines[len(lines)-1], "--resume") || strings.Contains(strings.Join(lines, " "), "[oneAgent project memory]") {
		t.Fatal(lines)
	}
	if _, err = s.Forget(t.Context(), "代号"); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(h.args); err != nil {
		t.Fatal(err)
	}
	h.waitFor(h.run("代号是什么").ID, StatusCompleted)
	if got := strings.Join(h.argvLines(), "\n"); strings.Contains(got, "bluebird") {
		t.Fatal(got)
	}
}

func TestProjectMemoryAsync(t *testing.T) {
	h := newHarness(t)
	s, err := memory.Open(h.state, h.dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Enable(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Automatic(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	h.waitFor(h.run("以后项目发布默认使用蓝绿部署").ID, StatusCompleted)
	// There is no consumer running. Completion cannot depend on extraction.
	if b, err := s.Read(); err != nil || len(b.Notes) != 0 {
		t.Fatal(b, err)
	}
	if n, err := s.Drain(t.Context(), memory.LocalSelector("")); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if _, err = s.Tidy(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(h.args); err != nil {
		t.Fatal(err)
	}
	h.waitFor(h.run("项目发布方式是什么？").ID, StatusCompleted)
	if got := strings.Join(h.argvLines(), "\n"); !strings.Contains(got, "蓝绿部署") {
		t.Fatal(got)
	}
}

func TestProjectMemorySkill(t *testing.T) {
	h := newHarness(t)
	_, err := memory.Manage(t.Context(), h.state, memory.Action{Kind: "configure", Project: h.dir, Enabled: true, Policy: memory.Policy{InjectSkill: true, Recall: true, At: "03:00"}})
	if err != nil {
		t.Fatal(err)
	}
	id := h.run("以后默认使用简短摘要").ID
	h.waitFor(id, StatusCompleted)
	if got := strings.Join(h.argvLines(), "\n"); !strings.Contains(got, "learn --") || !strings.Contains(got, "search --") {
		t.Fatal(got)
	}
	if err = os.Remove(h.args); err != nil {
		t.Fatal(err)
	}
	if _, err = h.send(id, "follow-up"); err != nil {
		t.Fatal(err)
	}
	h.waitForText(id, "echo follow-up")
	h.waitFor(id, StatusCompleted)
	if calls := h.calls(); !strings.Contains(calls, "--resume") || strings.Contains(calls, "oneAgent project memory") {
		t.Fatal(calls)
	}
}

func TestMemoryForkChild(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	cli := sharedCLI("memory-fork", `#!/bin/sh
case "$1" in --version) echo 2.1.300;exit;; esac
echo "$*" >> "$FAKE_ARGS"
read -r msg
case " $* " in
 *" --resume source "*"--fork-session"*" --tools  --strict-mcp-config "*)
  echo '{"type":"system","subtype":"init","session_id":"review-child"}'
  echo '{"type":"result","subtype":"success","session_id":"review-child","result":"[{\"kind\":\"solution\",\"user\":\"启动报错\",\"fix\":\"修正端口\",\"proof\":\"重启测试通过\",\"by\":\"agent\"}]"}';;
 *"--resume "*) exit 2;;
 *" --tools  --strict-mcp-config "*)
  echo '{"type":"result","subtype":"success","session_id":"daily","result":"[0]"}';;
 *) echo '{"type":"system","subtype":"init","session_id":"source"}'
 echo '{"type":"result","subtype":"success","session_id":"source","result":"修正端口，重启测试通过。"}';;
esac
`)
	t.Setenv("ONEAGENT_BIN_CLAUDE", cli)
	_, err := memory.Manage(ctx, h.state, memory.Action{Kind: "rules", Enabled: true, Policy: memory.Policy{Mode: "cli", Engine: "claude", ReviewDaily: true, ReviewReplies: true, Daily: true, IdleMinutes: 120, ArchiveFork: true, At: "00:00"}})
	if err != nil {
		t.Fatal(err)
	}
	parent, err := h.manager.Run(ctx, RunParams{Engine: "claude", Bin: cli, CWD: h.dir, Turn: TurnSpec{Prompt: "为什么启动报错？"}})
	if err != nil {
		t.Fatal(err)
	}
	parent = h.waitFor(parent.ID, StatusCompleted)
	s, err := memory.Open(h.state, h.dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Read()
	if err != nil || len(b.PendingForks) != 1 {
		t.Fatal(b, err)
	}
	// Advance the scheduler and the source's last-activity time without
	// sleeping or changing the system clock.
	_, err = writeMetadata(h.state, parent.ID, func(s *Session) (bool, error) { s.Updated = time.Now().Add(-3 * time.Hour); return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	if err = memory.SweepIdle(ctx, h.state, time.Now().Add(3*time.Hour), h.manager.ReviewMemory); err != nil {
		t.Fatal(err)
	}
	b, err = s.Read()
	if err != nil || len(b.Notes) != 1 || len(b.PendingForks) != 0 || !strings.Contains(b.Notes[0].Text, "处理「修正端口」") {
		t.Fatal("fork", b, err, h.argvLines())
	}
	beforeCalls := len(h.argvLines())
	if err = memory.Sweep(ctx, h.state); err != nil {
		t.Fatal(err)
	}
	after, err := s.Read()
	if err != nil || len(h.argvLines()) != beforeCalls || after.ReviewedTurns != 0 || len(after.CoreNotes()) != 1 || len(after.Notes) != 1 || after.Notes[0] != b.Notes[0] {
		t.Fatal("daily", after, err, h.argvLines())
	}
	parent, err = h.manager.Get(ctx, parent.ID)
	if err != nil || parent.Archived || parent.NativeID != "source" || parent.Turns != 1 {
		t.Fatal(parent, err)
	}
	children, err := h.manager.List(ctx, ListOptions{Archived: true})
	if err != nil || len(children) != 1 || children[0].ForkedFrom != "source" || !children[0].NoTools || children[0].NativeID != "review-child" {
		t.Fatal(children, err)
	}
	if b, _ := s.Read(); len(b.PendingForks) != 0 {
		t.Fatal("recursive review", b)
	}
}
