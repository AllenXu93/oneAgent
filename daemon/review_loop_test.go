//go:build darwin || linux

package daemon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store/local"
)

func TestReviewLoop(t *testing.T) {
	for _, scenario := range []string{"save-recovery", "recovery", "restart", "stop", "limit", "conflict", "wait", "intervene", "fix-blocked", "no-verdict", "branch", "agent"} {
		t.Run(scenario, func(t *testing.T) { testReviewLoop(t, scenario) })
	}
}

func testReviewLoop(t *testing.T, scenario string) {
	m := newMachine(t, nil, "mac")
	ctx := t.Context()
	bin := filepath.Join(filepath.Dir(m.state), "claude")
	// Each invocation is an independent CLI process, including resumed turns.
	const script = `#!/bin/sh
[ "$1" = "--version" ] && exit 0
read -r data
case "$data" in
 *"用户已恢复"*) id=peer; answer='重新验证通过\n[REVIEW_PASS]' ;;
 *"复验标记"*) id=peer; answer='独立复验通过\n[REVIEW_PASS]' ;;
 *"缺陷标记"*) id=main; answer='已修复，测试通过，复验标记\n[FIX_READY]' ;;
 *"原始需求"*) id=peer; answer='缺陷标记，测试 A 失败\n[REVIEW_FIX]' ;;
 *) id=main; answer='已实现' ;;
esac
case "$SCENARIO:$id:$data" in
 *用户已恢复*) ;;
 fix-blocked:main:*缺陷标记*) answer='需用户确认范围\n[FIX_BLOCKED]' ;;
 no-verdict:peer:*) answer='暂时看起来没问题' ;;
 limit:peer:*) answer='缺陷标记，测试 A 失败\n[REVIEW_FIX]' ;;
 conflict:peer:*) answer='结论冲突\n[REVIEW_PASS]\n[REVIEW_FIX]' ;;
esac
echo "$id" >> "$FAKE_CALLS"
printf '{"type":"system","subtype":"init","session_id":"%s"}\n' "$id"
case "$SCENARIO:$id:$data" in
 *用户已恢复*) ;;
 stop:peer:*|wait:main:*) exec sleep 20 ;;
 save-recovery:peer:*|intervene:peer:*|branch:peer:*) while [ ! -f "$FAKE_CALLS.release" ]; do sleep 0.1; done ;;
esac
printf '{"type":"assistant","message":{"content":[{"type":"text","text":"%s"}]}}\n' "$answer"
printf '{"type":"result","subtype":"success","session_id":"%s","result":"%s"}\n' "$id" "$answer"
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if scenario == "agent" {
		const agy = `#!/bin/sh
[ "$1" = "--version" ] && exit 0
[ "$1" = acp ] && exit 2
echo "agy" >> "$FAKE_CALLS"
echo '{"event":"init","init":{"conversation_id":"agy-peer"}}'
printf '%s\n' '{"event":"result","result":{"conversation_id":"agy-peer","response":"测试通过\n[REVIEW_PASS]","status":"SUCCESS"}}'
`
		if err := os.WriteFile(filepath.Join(filepath.Dir(bin), "agy"), []byte(agy), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("SCENARIO", scenario)
	t.Setenv("FAKE_CALLS", bin+".calls")
	t.Setenv("PATH", filepath.Dir(bin)+":"+os.Getenv("PATH"))
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = filepath.Dir(bin)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %s: %v", output, err)
		}
	}
	if scenario == "branch" {
		git("init", "-b", "main")
		git("-c", "user.name=test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-qm", "initial")
	}
	source, err := m.d.sessions.Run(ctx, session.RunParams{Engine: "claude", Bin: bin, CWD: filepath.Dir(bin), Turn: session.TurnSpec{Prompt: "实现需求"}})
	if err != nil {
		t.Fatal(err)
	}
	if scenario == "wait" {
		defer m.d.sessions.Cancel(ctx, source.ID, source.TurnID)
		for deadline := time.Now().Add(5 * time.Second); ; {
			s, err := m.d.sessions.Get(ctx, source.ID)
			if err != nil || time.Now().After(deadline) {
				t.Fatalf("waiting for native ID: %v", err)
			}
			if s.NativeID != "" {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	} else {
		watchWait(t, m.d.sessions, source.ID, session.StatusCompleted)
	}
	var f *Fleet
	var client *ConversationClient
	start := func(d *daemon) func() {
		f = newFleet(m.cfg, "", d.sessions, d.db, newConversations(d.sessions, d.db))
		f.bus = newBus()
		f.links = d.openLocalLinks()
		run, cancel := context.WithCancel(ctx)
		ready := make(chan struct{})
		close(ready)
		closeSocket, err := d.serveConversations(run, f.conversations, f, ready, cancel)
		if err != nil {
			t.Fatal(err)
		}
		client, err = ConnectConversations(ctx, Options{StateDir: m.state, Config: m.cfg}, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.List(ctx); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { defer close(done); f.runReviewLoops(run) }()
		return func() { cancel(); <-done; client.Close(); closeSocket() }
	}
	if scenario == "recovery" {
		if err := m.d.db.Commit(ctx, local.Key{Engine: "claude", NativeID: "main"}, local.Step{Complete: true, Meta: engine.SessionMeta{CWD: t.TempDir(), State: engine.StateDone}}); err != nil {
			t.Fatal(err)
		}
	}
	stop := start(m.d)
	defer func() { stop() }()
	key := source.ID
	action := func(op string) string {
		t.Helper()
		request := handoff.Request{Instruction: "原始需求"}
		if scenario == "agent" {
			request.Engine, request.Model = "agy", "gemini-4-neon-high"
		}
		result, err := client.Review(ctx, ReviewAction{Action: "loop-" + op, Key: key, Request: request})
		if err != nil {
			t.Fatal(err)
		}
		return result.LoopStatus
	}
	wait := func(want string) {
		t.Helper()
		for deadline := time.Now().Add(12 * time.Second); ; {
			got := action("status")
			if strings.Contains(got, want) {
				return
			}
			if time.Now().After(deadline) || strings.Contains(got, "已暂停") {
				t.Fatalf("want %s, got %s", want, got)
			}
			f.bus.PublishList()
			time.Sleep(25 * time.Millisecond)
		}
	}
	checkCalls := func(want string) {
		t.Helper()
		calls, err := os.ReadFile(bin + ".calls")
		if err != nil || strings.Join(strings.Fields(string(calls)), " ") != want {
			t.Fatalf("want %q, calls=%q, err=%v", want, calls, err)
		}
	}
	if scenario == "recovery" {
		r, _ := f.route(key)
		if r.cwd != source.CWD {
			t.Errorf("list routed managed session to transcript directory %q", r.cwd)
		}
		f.forgetFleetRows([]string{key})
		if _, err := client.Queued(ctx, key); err != nil {
			t.Errorf("queue after cache loss: %v", err)
		}
		setRoute := func(route fleetRoute) { f.mu.Lock(); f.routes[key] = route; f.mu.Unlock() }
		bad := r
		bad.native = "unrelated"
		setRoute(bad)
		if _, err := client.Review(ctx, ReviewAction{Action: "loop-start", Key: key, Request: handoff.Request{Instruction: "原始需求"}}); err == nil {
			t.Fatal("followed a different native ID")
		}
		setRoute(r)
		for _, selection := range []daemonapi.ReviewTarget{{NativeID: "changed"}, {ManagedID: "changed"}, {CWD: t.TempDir()}} {
			_, err := client.Review(ctx, ReviewAction{Action: "loop-start", Key: key, SourceTarget: &selection, Request: handoff.Request{Instruction: "原始需求"}})
			if err == nil {
				t.Fatalf("reviewed a changed target: %+v", selection)
			}
		}
		checkCalls("main")
		r.native = ""
		setRoute(r)
		action("start")
		f.forgetFleetRows([]string{key})
		action("status")
		wait("已通过")
		checkCalls("main peer main peer")
		return
	}
	if scenario == "save-recovery" {
		ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		action("start")
		wait("评审中")
		// Simulate an unavailable progress file after the first dispatch.
		tmp := filepath.Join(m.state, "review-loops.json.tmp")
		if err := os.Mkdir(tmp, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bin+".calls.release", nil, 0600); err != nil {
			t.Fatal(err)
		}
		f.bus.PublishList()
		waitFor(t, ctx, "blocked progress save", func() bool {
			f.bus.PublishList()
			_, err := client.Review(ctx, ReviewAction{Action: "loop-status", Key: key})
			return err != nil && strings.Contains(err.Error(), "保存自动评审进度失败")
		})
		if err := os.Remove(tmp); err != nil {
			t.Fatal(err)
		}
		f.bus.PublishList()
		waitFor(t, ctx, "resumed review progress", func() bool {
			f.bus.PublishList()
			result, err := client.Review(ctx, ReviewAction{Action: "loop-status", Key: key})
			return err == nil && strings.Contains(result.LoopStatus, "已通过")
		})
		checkCalls("main peer main peer")
		return
	}
	action("start")
	action("start")
	if scenario == "wait" {
		action("stop")
		wait("已停止")
		watchWait(t, f.manager, source.ID, session.StatusInProgress)
		checkCalls("main")
		return
	}
	wait("评审中")
	page, err := client.Review(ctx, ReviewAction{Action: "watch"})
	if err != nil || page.Feed == nil || len(page.Feed.Tasks) != 1 || page.Feed.Tasks[0].Child == nil || page.Feed.Tasks[0].Child.CWD != source.CWD {
		t.Fatalf("feed=%+v, err=%v", page.Feed, err)
	}
	child := page.Feed.Tasks[0].Child
	switch scenario {
	case "agent":
		wait("已通过")
		checkCalls("main agy")
		got, err := f.manager.Get(ctx, child.ID)
		if err != nil || got.Engine != "agy" || got.Model != "gemini-4-neon-high" || got.Effort != "" {
			t.Fatalf("reviewer %s %s %s: %v", got.Engine, got.Model, got.Effort, err)
		}
		// An explicit selection of the previous reviewer reuses its conversation.
		if _, err = client.List(ctx); err != nil {
			t.Fatal(err)
		}
		req := ReviewAction{Action: "loop-start", Key: source.ID, ReviewerKey: source.ID, Request: handoff.Request{Engine: "agy", Instruction: "原始需求"}}
		if _, err = client.Review(ctx, req); err == nil {
			t.Fatal("allowed self review")
		}
		req.ReviewerKey = child.ID
		res, err := client.Review(ctx, req)
		if err != nil || !res.LoopStarted {
			t.Fatalf("reuse: %+v %v", res, err)
		}
		if duplicate, err := client.Review(ctx, req); err != nil || duplicate.LoopStarted {
			t.Fatalf("duplicate: %+v %v", duplicate, err)
		}
		wait("已通过")
		checkCalls("main agy agy")
		got, err = f.manager.Get(ctx, child.ID)
		if err != nil || got.Turns != 2 || len(f.links.tasks(ctx)) != 1 {
			t.Fatalf("reviewer turns=%d: %v", got.Turns, err)
		}
	case "restart":
		stop()
		stop = start(m.newDaemon())
		wait("已通过")
		checkCalls("main peer main peer")
		stop()
		stop = start(m.newDaemon())
		assertTimeline(t, client, source.ID, child.ID, "review changes fix ready recheck pass")
		rows, err := client.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		seen := 0
		for _, row := range rows.Rows {
			if row.ManagedID == source.ID || row.ManagedID == child.ID {
				seen++
				if (row.ReviewRevision != "") != (row.ManagedID == source.ID) {
					t.Fatal("timeline must be advertised on the source only")
				}
				if !strings.Contains(row.ReviewStatus, "已通过") {
					t.Fatal(row.ReviewStatus)
				}
			}
		}
		if seen != 2 {
			t.Fatalf("expected both roles in list, got %d", seen)
		}
	case "stop":
		for deadline := time.Now().Add(5 * time.Second); ; {
			s, err := f.manager.Get(ctx, child.ID)
			if err != nil || time.Now().After(deadline) {
				t.Fatalf("reviewer startup: %v", err)
			}
			if s.NativeID != "" {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if _, err := client.List(ctx); err != nil {
			t.Fatal(err)
		}
		key = child.ID
		action("stop")
		wait("已停止")
		watchWait(t, f.manager, child.ID, session.StatusCompleted)
		action("resume")
		wait("已通过")
		checkCalls("main peer peer")
		assertTimeline(t, client, source.ID, child.ID, "review stopped resume pass")
	case "limit":
		wait("已达连续修复上限")
		checkCalls("main peer main peer main peer main peer")
		action("resume")
		wait("已通过")
		assertTimeline(t, client, source.ID, child.ID, "review changes fix ready recheck changes fix ready recheck changes fix ready recheck changes paused resume pass")
	case "fix-blocked":
		wait("修复需要确认")
		assertTimeline(t, client, source.ID, child.ID, "review changes fix paused")
		checkCalls("main peer main")
	case "conflict", "no-verdict":
		wait("已暂停")
		checkCalls("main peer")
		action("stop")
		wait("已停止")
	case "branch":
		git("checkout", "-b", "unrelated")
		if err = os.WriteFile(bin+".calls.release", nil, 0600); err != nil {
			t.Fatal(err)
		}
		wait("分支已变化")
		checkCalls("main peer")
	case "intervene":
		_, err := f.manager.Send(ctx, session.SendParams{ID: child.ID, QueueOnly: true, Turn: session.TurnSpec{Prompt: "复验标记"}})
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(bin+".calls.release", nil, 0600); err != nil {
			t.Fatal(err)
		}
		watchWait(t, f.manager, child.ID, session.StatusCompleted)
		wait("已暂停")
		checkCalls("main peer peer")
		action("resume")
		wait("已通过")
	}
}

func assertTimeline(t *testing.T, client *ConversationClient, source, reviewer, want string) {
	t.Helper()
	result, err := client.Review(t.Context(), ReviewAction{Action: "loop-status", Key: source})
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	var turn string
	for _, e := range result.Timeline {
		kinds = append(kinds, e.Kind)
		if e.At.IsZero() || e.TurnID == "" {
			t.Fatalf("missing message anchor %+v", e)
		}
		if (e.Kind == "fix" || e.Kind == "ready") && e.ManagedID != source {
			t.Fatal(e)
		}
		if (e.Kind == "review" || e.Kind == "changes" || e.Kind == "recheck" || e.Kind == "pass") && e.ManagedID != reviewer {
			t.Fatal(e)
		}
		if e.Kind != "paused" && e.Reply != (e.Kind == "pass" || e.Kind == "changes" || e.Kind == "ready") {
			t.Fatalf("wrong message role: %+v", e)
		}
		if e.Reply {
			if turn != e.TurnID {
				t.Fatalf("reply linked to wrong turn: %+v", e)
			}
		} else {
			turn = e.TurnID
		}
	}
	if strings.Join(kinds, " ") != want {
		t.Fatalf("timeline=%+v, want %s", result.Timeline, want)
	}
}
