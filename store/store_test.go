package store

import (
	"slices"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

func TestParseRef(t *testing.T) {
	ref, err := ParseRef("host:1:codex:abc")
	if err != nil || ref.Machine != "host:1" || ref.Engine != "codex" || ref.NativeID != "abc" {
		t.Fatalf("ref = %+v, %v", ref, err)
	}
	for _, bad := range []string{"", "a:b", ":b:c", "a::c", "a:b:"} {
		if _, err = ParseRef(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}

func TestCollectedStatus(t *testing.T) {
	now := time.Now()
	fresh, stale := now.Add(-time.Minute), now.Add(-time.Hour)
	for _, c := range []struct {
		state   string
		updated time.Time
		want    string
	}{
		{engine.StateOpen, fresh, StatusInProgress},
		{engine.StateOpen, stale, StatusIncomplete},
		{engine.StateAsking, stale, StatusIncomplete},
		{engine.StateDone, fresh, StatusCompleted},
		{engine.StateFailed, stale, StatusFailed},
		{"", stale, StatusCompleted},
	} {
		if got := CollectedStatus(c.state, c.updated, now); got != c.want {
			t.Errorf("%q updated %v ago: %s, want %s", c.state, now.Sub(c.updated), got, c.want)
		}
	}
}

// A query that filters stored rows must find every word that reads as the status.
func TestStoredWordsReadBackAsTheStatus(t *testing.T) {
	for _, status := range []string{StatusCompleted, StatusInProgress, StatusIncomplete, StatusFailed, "cancelled"} {
		for _, word := range StoredWords(status) {
			if got := NormalizeStatus(word); got != status {
				t.Errorf("%s reads as %s, want %s", word, got, status)
			}
		}
	}
	for _, old := range []string{"idle", "done", "working", "starting", "stopped", "waiting", "interrupted", "blocked"} {
		if !slices.Contains(StoredWords(NormalizeStatus(old)), old) {
			t.Errorf("StoredWords misses %s", old)
		}
	}
}

// Only what needs a newer daemon asks for one.
func TestCommandRequiredVersion(t *testing.T) {
	for _, kind := range []string{"run", "send", "compact", "stop"} {
		if got := (Command{Kind: kind}).RequiredVersion(); got != 1 {
			t.Errorf("%s = %d", kind, got)
		}
	}
	if got := (Command{Kind: "run", Fork: true}).RequiredVersion(); got != 2 || got > CommandVersion {
		t.Errorf("fork = %d, newest = %d", got, CommandVersion)
	}
	for _, command := range []Command{
		{Kind: "run", Workspace: "proj"},
		{Kind: "run", CreateWorkspace: "proj", CWD: "/srv/proj"},
		{Kind: "run", Workspace: "proj", Worktree: "feature"},
	} {
		if got := command.RequiredVersion(); got != 3 || got > CommandVersion {
			t.Errorf("%+v = %d, newest = %d", command, got, CommandVersion)
		}
	}
	// An old daemon would ignore the fork point and keep messages the branch must drop.
	if got := (Command{Kind: "run", Fork: true, ForkAt: "m1"}).RequiredVersion(); got != 4 || got > CommandVersion {
		t.Errorf("fork_at = %d, newest = %d", got, CommandVersion)
	}
	if got := (Command{Kind: "send", ServiceTier: "priority"}).RequiredVersion(); got != 14 || got > CommandVersion {
		t.Errorf("service_tier = %d, newest = %d", got, CommandVersion)
	}
}

func TestNewerCodexActivityPreservesManagedTimeoutAndInput(t *testing.T) {
	now := time.Now()
	for _, reason := range []string{ReasonTimeout, ReasonInputRequired} {
		row := Session{Ref: Ref{Engine: "codex"}, Updated: now, State: engine.StateOpen}
		row.ApplyManagedStatus(StatusIncomplete, reason, now.Add(-time.Second), now)
		if row.Status != StatusIncomplete || row.IncompleteReason != reason {
			t.Fatalf("new native activity replaced managed %s: %+v", reason, row)
		}
	}
}

func TestNewerCodexActivitySupersedesManagedInterruption(t *testing.T) {
	now := time.Now()
	row := Session{Ref: Ref{Engine: "codex"}, Updated: now, State: engine.StateOpen}
	row.ApplyManagedStatus(StatusIncomplete, ReasonInterrupted, now.Add(-time.Second), now)
	if row.Status != StatusInProgress || row.IncompleteReason != "" {
		t.Fatalf("fresh Codex activity was hidden by an old interruption: %+v", row)
	}
}

func TestIndexTranscriptRecordsPreservesAgyFileOrder(t *testing.T) {
	base := time.Date(2026, 12, 10, 6, 0, 0, 0, time.UTC)
	ref := Ref{Machine: "mac", Engine: "agy", NativeID: "conv-1"}
	records := []TranscriptRecord{
		{Cursor: 1, Offset: 10, Index: 0, Event: Event{}.Event},
		{Cursor: 2, Offset: 20, Index: 0, Event: Event{}.Event},
		{Cursor: 3, Offset: 30, Index: 0, Event: Event{}.Event},
	}
	records[0].Event = engine.Event{Time: base, Type: engine.TypeUser, Text: "run"}
	// Step 2 (tool call) has a later CreatedAt than step 3 (tool result from a parallel/background step).
	records[1].Event = engine.Event{Time: base.Add(5 * time.Second), Type: engine.TypeToolUse, Tool: "run_command"}
	records[2].Event = engine.Event{Time: base.Add(2 * time.Second), Type: engine.TypeToolResult, Output: "ok"}
	IndexTranscriptRecords(ref, records)
	if records[0].Event.Type != engine.TypeUser || records[1].Event.Type != engine.TypeToolUse || records[2].Event.Type != engine.TypeToolResult {
		t.Fatalf("AGY native file order was scrambled by timestamp: %+v", records)
	}
	if records[1].Event.Position != 2 || records[2].Event.Position != 3 {
		t.Fatalf("unexpected AGY positions: %d, %d", records[1].Event.Position, records[2].Event.Position)
	}
}

func TestRemoteApprovalPolicy(t *testing.T) {
	for _, p := range []ApprovalChange{
		{ManagedID: "id", Expected: "default", Mode: "bypass"},
		{ManagedID: "id", Expected: "no-tools", Mode: "default"},
		{ManagedID: "id", Expected: "no-tools", Mode: "interactive"},
		{Expected: "native", Mode: "interactive"},
		{ManagedID: "id", Mode: "default"},
	} {
		if p.RemoteAllowed() {
			t.Fatalf("unexpected remote change: %+v", p)
		}
	}
	change := ApprovalChange{ManagedID: "id", Expected: "native", Mode: "interactive"}
	cmd := Command{Kind: "set_approval", ApprovalChange: &change}
	if !change.RemoteAllowed() || cmd.RequiredVersion() != 17 {
		t.Fatalf("unsupported change: %+v", cmd)
	}
}
