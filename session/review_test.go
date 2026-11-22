//go:build darwin || linux

package session

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/turnreview"
)

func TestWorkerCapturesCompletedAndCancelledTurnReviews(t *testing.T) {
	h := newHarness(t)
	cwd := filepath.Join(filepath.Dir(h.fake), "repo")
	if err := os.Mkdir(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", cwd, "-c", "user.name=test", "-c", "user.email=test@example.com"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s: %v", args, out, err)
		}
	}
	git("init", "-q")
	path := filepath.Join(cwd, "file")
	if err := os.WriteFile(path, []byte("initial\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "file")
	git("commit", "-qm", "initial")
	if err := os.WriteFile(path, []byte("user changes before the turn\n"), 0600); err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile(h.fake)
	if err != nil {
		t.Fatal(err)
	}
	// The fake engine changes this file before greeting on every invocation.
	lines := strings.SplitN(string(script), "\n", 2)
	lines[0] += "\nprintf 'edit in turn\\n' > file"
	lines[1] = strings.Replace(lines[1], "then exec sleep 60;", `then echo '{"type":"assistant","message":{"content":[{"type":"text","text":"ready"}]}}'; exec sleep 60;`, 1)
	if err := os.WriteFile(h.fake, []byte(strings.Join(lines, "\n")), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	started, err := h.manager.Run(ctx, RunParams{Engine: "claude", Bin: h.fake, CWD: cwd, Turn: TurnSpec{Prompt: "first"}})
	if err != nil {
		t.Fatal(err)
	}
	h.waitFor(started.ID, StatusCompleted)
	ready, err := h.manager.Review(ctx, started.ID, started.TurnID, turnreview.Query{})
	if err != nil || ready.Summary.Status != turnreview.StatusReady || ready.Summary.FileCount != 1 {
		t.Fatalf("completed review: %+v %v", ready, err)
	}
	listed, err := h.manager.Review(ctx, started.ID, started.TurnID, turnreview.Query{List: true, Version: ready.Summary.Version})
	if err != nil || len(listed.Files) != 1 {
		t.Fatalf("files: %+v %v", listed, err)
	}
	patch, err := h.manager.Review(ctx, started.ID, started.TurnID, turnreview.Query{FileID: listed.Files[0].ID, Version: ready.Summary.Version})
	if err != nil || patch.Patch == nil || !strings.Contains(patch.Patch.Text, "-user changes before the turn\n+edit in turn") {
		t.Fatalf("patch: %+v %v", patch, err)
	}
	if err := os.WriteFile(path, []byte("between turns\n"), 0600); err != nil {
		t.Fatal(err)
	}
	sent, err := h.send(started.ID, "hang")
	if err != nil {
		t.Fatal(err)
	}
	h.waitForText(started.ID, "ready")
	if _, err := h.manager.Cancel(ctx, started.ID, sent.TurnID); err != nil {
		t.Fatal(err)
	}
	h.waitFor(started.ID, StatusCompleted)
	ready, err = h.manager.Review(ctx, started.ID, sent.TurnID, turnreview.Query{})
	if err != nil || ready.Summary.Status != turnreview.StatusReady || ready.Summary.FileCount != 1 {
		t.Fatalf("cancelled review: %+v %v", ready, err)
	}
	ready, err = h.manager.Review(ctx, started.ID, "original-history", turnreview.Query{})
	if err != nil || ready.Summary.Status != turnreview.StatusUnavailable {
		t.Fatalf("history review: %+v %v", ready, err)
	}
}
