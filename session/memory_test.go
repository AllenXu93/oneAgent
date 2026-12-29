//go:build darwin || linux

package session

import (
	"os"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/memory"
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
	h.waitFor(h.run("以后默认使用简短摘要").ID, StatusCompleted)
	if got := strings.Join(h.argvLines(), "\n"); !strings.Contains(got, "learn --") || !strings.Contains(got, "search --") {
		t.Fatal(got)
	}
}
