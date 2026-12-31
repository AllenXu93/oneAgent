//go:build darwin || linux

package memory

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/workspace"
)

func TestUnifiedRulesAndIdle(t *testing.T) {
	ctx := t.Context()
	root, a, c := t.TempDir(), t.TempDir(), t.TempDir()
	reg, _ := workspace.Open(root)
	if _, e := reg.Create("A", a); e != nil {
		t.Fatal(e)
	}
	if _, e := reg.Create("C", c); e != nil {
		t.Fatal(e)
	}
	s, _ := Open(root, a)
	other, _ := Open(root, c)
	if _, err := other.Enable(ctx, false); err != nil {
		t.Fatal(err)
	}
	p := Policy{Mode: "manual", IdleMinutes: 120, ArchiveFork: true, InjectSkill: true, Daily: true, At: "03:00", Recall: true}
	save := func(all bool) {
		_, e := Manage(ctx, root, Action{Kind: "rules", Project: GlobalScope, Enabled: all, Selected: []string{s.Key()}, Policy: p})
		if e != nil {
			t.Fatal(e)
		}
		for _, store := range []Store{s, other} {
			b, e := store.Read()
			if e != nil || b.Enabled != (all || store == s) || b.Settings() != p {
				t.Fatal(b, e)
			}
		}
	}
	save(false)
	save(true)
	save(false)
	start := time.Now().UTC()
	add := func(n int, txt string) {
		tm := start.Add(time.Duration(n) * time.Minute)
		if e := EnqueueSession(root, a, "A", TurnInput{Session: "s", ID: txt, Number: n, Prompt: txt, Started: tm, Finished: tm}); e != nil {
			t.Fatal(e)
		}
	}
	add(1, "hi")
	add(2, "/usage")
	if b, _ := s.Read(); len(b.PendingForks) > 0 {
		t.Fatal(b)
	}
	add(3, "服务为何启动失败？")
	add(4, "解决了")
	calls := 0
	run := func(_ context.Context, r ForkRequest) (ForkResult, error) {
		calls++
		if r.Session != "s" || !r.Archive || r.Ticket.First != 3 {
			t.Fatal(r)
		}
		return ForkResult{CacheRead: 42, Output: `[{"kind":"solution","user":"服务为何启动失败","fix":"修正了配置端口","by":"user","proof":"解决了"}]`, Evidence: []Exchange{{Turn: "3", User: "服务为何启动失败？", Answer: "修正了配置端口"}, {Turn: "4", User: "解决了"}}}, nil
	}
	for _, minutes := range []int{123, 124, 125} {
		if e := SweepIdle(ctx, root, start.Add(time.Duration(minutes)*time.Minute), run); e != nil {
			t.Fatal(e)
		}
		if minutes < 124 && calls != 0 {
			t.Fatal("too early")
		}
	}
	b, e := s.Read()
	if e != nil || calls != 1 || len(b.PendingForks) != 0 || len(b.Notes) != 1 || b.CacheRead != 42 || !strings.Contains(b.Notes[0].Text, "用户确认") || b.Notes[0].SourceTurn != "3" {
		t.Fatal(calls, b, e)
	}
	add(5, "第二个问题怎么解决？")
	e = SweepIdle(ctx, root, start.Add(3*time.Hour), func(context.Context, ForkRequest) (ForkResult, error) {
		add(6, "还没解决")
		return ForkResult{Output: "[]"}, nil
	})
	if b, _ := s.Read(); e != nil || b.PendingForks["s"].Turn != "还没解决" {
		t.Fatal(b, e)
	}
}

func TestSolutionEvidence(t *testing.T) {
	if solutionCandidate("启动报错怎么办？", "已修正错误端口，启动测试通过。") == "" {
		t.Fatal("missed solution")
	}
	for _, pair := range [][2]string{{"hi", "启动测试通过"}, {"服务报错", "建议重启"}, {"启动失败", "尚未验证，若测试通过就可以了"}, {"服务启动", "密码 abc，测试通过"}} {
		if got := solutionCandidate(pair[0], pair[1]); got != "" {
			t.Fatal(got)
		}
	}
	r := ForkResult{Evidence: []Exchange{{User: "启动报错", Answer: "已修正端口，重启测试通过。"}}}
	for _, tc := range []struct {
		by, proof string
		count     int
	}{{"agent", "测试通过", 1}, {"user", "测试通过", 0}, {"agent", "检查正常", 0}, {"user", "解决了", 0}} {
		r.Output = `[{"kind":"solution","user":"启动报错","fix":"修正端口","proof":"` + tc.proof + `","by":"` + tc.by + `"}]`
		if got, e := reviewFindings(ForkRequest{}, r); e != nil || len(got) != tc.count {
			t.Fatal(got, e)
		}
	}
}

// A successful empty review still covers the source turns. A separate
// session, later activity and a failed fork must remain eligible.
func TestDailySkipsOnlyCoveredTurns(t *testing.T) {
	ctx := t.Context()
	root, dir := t.TempDir(), t.TempDir()
	s, err := Open(root, dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.update(ctx, func(b *Book) error {
		b.Follow = false
		b.Enabled = true
		b.AutoSince = time.Now().UTC()
		b.Policy = &Policy{Mode: "cli", ReviewDaily: true, Daily: true, IdleMinutes: 120, At: "00:00"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC()
	add := func(id string, n int, turn string) TurnInput {
		tm := base.Add(time.Duration(n) * time.Second)
		x := TurnInput{Session: id, ID: turn, Number: n, Prompt: "默认部署方式 " + turn, Started: tm, Finished: tm}
		if err := EnqueueSession(root, dir, "", x); err != nil {
			t.Fatal(err)
		}
		return x
	}
	first := add("A", 1, "covered")
	second := add("A", 2, "also-covered")
	add("B", 3, "other")
	now := base.Add(3 * time.Hour)
	err = SweepIdle(ctx, root, now, func(_ context.Context, r ForkRequest) (ForkResult, error) {
		if r.Session != "A" {
			t.Fatal(r)
		}
		if e := Sweep(ctx, root); e != nil {
			t.Fatal(e)
		}
		if b, e := s.Read(); e != nil || !b.LastTidy.IsZero() {
			t.Fatal("concurrent daily run must defer", b, e)
		}
		return ForkResult{Output: "[]", Evidence: []Exchange{{Turn: first.ID, Started: first.Started}, {Turn: second.ID, Started: second.Started}}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	add("A", 4, "later")
	if err = SweepIdle(ctx, root, now, func(_ context.Context, r ForkRequest) (ForkResult, error) {
		if r.Session != "B" {
			t.Fatal(r)
		}
		return ForkResult{}, ErrForkUnsupported
	}); err != nil {
		t.Fatal(err)
	}
	// Simulate a restart between committing a review and deleting its queue file.
	leftover := add("C", 5, "recovered")
	b, err := s.update(ctx, func(b *Book) error {
		b.ForkAcks = []string{jobName(leftover.ID, leftover.Started, true)}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	count, err := s.drain(ctx, func(_ context.Context, lines []string) ([]int, error) {
		calls++
		if len(lines) != 2 || lines[0] != "默认部署方式 other" || lines[1] != "默认部署方式 later" {
			t.Fatal(lines)
		}
		return nil, nil
	}, &b.AutoSince)
	if count != 2 || err != nil || calls != 1 {
		t.Fatal(count, err, calls)
	}
	b, err = s.Read()
	if err != nil || len(b.ForkAcks) != 0 || b.ReviewedTurns != 2 {
		t.Fatal(b, err)
	}
}
