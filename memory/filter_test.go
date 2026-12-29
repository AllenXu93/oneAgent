//go:build darwin || linux

package memory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestNoiseFilter(t *testing.T) {
	for _, msg := range []string{"hi", "HELLO THERE!", "你好呀", "hi, 你好", "/usage", "usage", "/usage today", "oneagent usage --week", "帮我看一下今天的用量", "查下用量", "show my usage", "我的额度还有多少？", "/status", "谢谢！", "好的，收到", "明白了", "知道了", "ok", "没问题", "Thank you!", "继续", "今天先用 pnpm", "不要记住，改用 pnpm"} {
		if got := candidates(msg); len(got) > 0 {
			t.Errorf("noise %q -> %q", msg, got)
		}
	}
	for msg, want := range map[string]string{
		"Hi，以后默认用中文回复":            "以后默认用中文回复",
		"hi, 改用 pnpm，谢谢":          "改用 pnpm",
		"hi！/usage。我们团队默认用 Go。收到": "我们团队默认用 Go",
		"usage 页面默认按周显示":          "usage 页面默认按周显示",
		"Use Go":                  "Use Go",
		"用 Go":                    "用 Go",
		"改用pnpm":                  "改用pnpm",
		"默认中文":                    "默认中文",
		"先查用量。以后使用中文回复":           "以后使用中文回复",
	} {
		if got := candidates(msg); !slices.Equal(got, []string{want}) {
			t.Errorf("%q -> %q, want %q", msg, got, want)
		}
	}
}

func TestDailyFilteredReview(t *testing.T) {
	ctx := t.Context()
	root, dir := t.TempDir(), t.TempDir()
	s, err := Open(root, dir)
	if err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(t.TempDir(), "review")
	script := "#!/bin/sh\n" + `case "$1" in --version) echo 2.1.300; exit;; esac
case " $* " in *" --tools  --strict-mcp-config "*) ;; *) exit 2;; esac
read -r line
echo '{"type":"result","subtype":"success","result":"[1]","session_id":"s"}'
`
	if err = os.WriteFile(cli, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONEAGENT_BIN_CLAUDE", cli)
	p := Policy{Mode: "cli", Engine: "claude", Daily: true, ReviewDaily: true, At: "00:00", InjectSkill: true, Recall: true}
	if err = s.configure(ctx, true, p); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Learn(ctx, "chat", "/usage", "session_x", "turn_x"); err == nil {
		t.Fatal("noise admitted by Skill")
	}
	if _, err = s.Tidy(ctx); err != nil {
		t.Fatal(err)
	}
	for i, line := range []string{"hi", "/usage", "你好", "好的", "今天用哪个？", "默认中文", "hi，改用 pnpm"} {
		now := time.Now()
		if err = Enqueue(root, dir, fmt.Sprintf("turn_%d", i), line, now, now, fmt.Sprintf("session_%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if err = Sweep(ctx, root); err != nil {
		t.Fatal(err)
	}
	files, _ := os.ReadDir(s.QueueDir())
	b, err := s.Read()
	if err != nil || len(files) != 2 || len(b.Notes) != 0 {
		t.Fatal("processed outside schedule", len(files), b, err)
	}
	_, err = s.update(ctx, func(cur *Book) error { cur.LastTidy = time.Time{}; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err = Sweep(ctx, root); err != nil {
		t.Fatal(err)
	}
	b, err = s.Read()
	if err != nil || b.ReviewBatches != 1 || b.ReviewedTurns != 2 || len(b.CoreNotes()) != 1 || b.Notes[0].Text != "改用 pnpm" || b.Notes[0].SourceSession != "session_6" || b.Notes[0].SourceTurn != "turn_6" {
		t.Fatal(b, err)
	}
	files, _ = os.ReadDir(s.QueueDir())
	if len(files) > 0 {
		t.Fatal("unacknowledged jobs")
	}
}

func TestReviewBudgetAndRetry(t *testing.T) {
	ctx := t.Context()
	root, dir := t.TempDir(), t.TempDir()
	s, err := Open(root, dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.update(ctx, func(b *Book) error {
		b.Enabled = true
		b.Follow = false
		b.AutoSince = time.Now().UTC()
		b.Policy = &Policy{Mode: "cli", Daily: true, ReviewDaily: true, At: "03:00"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	const total = reviewBatchesPerDay*reviewBatchLines + 1
	for i := range total {
		now := time.Now()
		if err = Enqueue(root, dir, fmt.Sprintf("turn_%d", i), fmt.Sprintf("默认语言 %d", i), now, now); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	selectNotes := func(_ context.Context, lines []string) ([]int, error) {
		calls++
		if len(lines) > reviewBatchLines {
			t.Fatal(lines)
		}
		if calls == 2 {
			return nil, errors.New("offline")
		}
		return []int{0}, nil
	}
	if n, err := s.drain(ctx, selectNotes, &b.AutoSince); err == nil || n != reviewBatchLines {
		t.Fatal(n, err)
	}
	if n, err := s.drain(ctx, selectNotes, &b.AutoSince); err != nil || n != total-reviewBatchLines-1 {
		t.Fatal(n, err)
	}
	if n, err := s.drain(ctx, selectNotes, &b.AutoSince); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	b, err = s.Read()
	if err != nil || len(b.Notes) != reviewBatchesPerDay || b.ReviewedTurns != total-1 || calls != reviewBatchesPerDay+1 {
		t.Fatal(b, err, calls)
	}
	_, err = s.update(ctx, func(b *Book) error { b.ReviewDate = "yesterday"; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if n, err := s.drain(ctx, selectNotes, &b.AutoSince); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}
