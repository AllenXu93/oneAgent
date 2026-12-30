//go:build darwin || linux

package session

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/engine"
)

func TestArchiveBeforeCodexReportsID(t *testing.T) {
	for _, s := range []Session{
		{Engine: "codex", Active: &ActiveTurn{}},
		{Engine: "codex", Queue: []Job{{}}},
	} {
		if err := archiveNative(t.Context(), s, nil, true); !errors.Is(err, engine.ErrSessionBusy) {
			t.Fatalf("archive during startup: %v", err)
		}
	}
}

func TestManagedCodexArchive(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	// Capture filter names as a real session would.
	t.Setenv("FAKE_CODEX_ARCHIVED", "")
	t.Setenv("FAKE_CODEX_ARCHIVE_ERROR", "")
	s := h.runEngine("codex", testBinary(t), nil, "hello")
	s = h.waitFor(s.ID, StatusCompleted)
	if err := os.Remove(h.args); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_CODEX_ARCHIVE_ERROR", "1")
	if _, err := h.manager.Archive(ctx, s.ID, true); err == nil {
		t.Fatal("ignored native refusal")
	}
	if got, e := readSession(h.state, s.ID); e != nil || got.Archived {
		t.Fatal("false local success", e)
	}
	t.Setenv("FAKE_CODEX_ARCHIVE_ERROR", "")
	if got, err := h.manager.Archive(ctx, s.ID, true); err != nil || !got.Archived {
		t.Fatal(got, err)
	}
	t.Setenv("FAKE_CODEX_ARCHIVED", "1")
	if got, err := h.manager.Archive(ctx, s.ID, false); err != nil || got.Archived {
		t.Fatal(got, err)
	}
	calls := h.calls()
	if !strings.Contains(calls, "thread/archive thread="+s.NativeID) || !strings.Contains(calls, "thread/unarchive thread="+s.NativeID) || strings.Contains(calls, "turn/start") {
		t.Fatal(calls)
	}
}

func TestMemoryArchiveOnlyFork(t *testing.T) {
	h := newHarness(t)
	s := Session{Engine: "codex", Binary: testBinary(t), ForkedFrom: "source", SessionSettings: SessionSettings{NoTools: true, Labels: map[string]string{MemoryReviewLabel: "parent", memoryArchiveLabel: "false"}}}
	for _, id := range []string{"child", ""} {
		if err := archiveReview(t.Context(), s, id, os.Environ()); err != nil {
			t.Fatal(err)
		}
	}
	s.Labels[memoryArchiveLabel] = "true"
	if err := archiveReview(t.Context(), s, "source", os.Environ()); err == nil {
		t.Fatal("allowed original thread")
	}
	if _, err := os.Stat(h.args); !os.IsNotExist(err) {
		t.Fatal("unexpected CLI call")
	}
	if err := archiveReview(t.Context(), s, "child", os.Environ()); err != nil {
		t.Fatal(err)
	}
	calls := h.calls()
	if strings.Count(calls, "thread/archive thread=child") != 1 || strings.Contains(calls, "thread=source") {
		t.Fatal(calls)
	}
}
