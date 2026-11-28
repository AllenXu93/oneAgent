package engine

import "testing"

// The watch plan arms one descriptor per watched directory, plus one per file
// inside it on macOS. A directory the plan cannot read from must be skipped,
// or arming agy's per-session scratch tree delays the first collection.
func TestWatchPlanRelevant(t *testing.T) {
	tests := []struct {
		name string
		plan SessionWatchPlan
		dir  string
		want bool
	}{
		{"agy root", agySessions{}.WatchPlan(), "brain", true},
		{"agy session", agySessions{}.WatchPlan(), "brain/01j8", true},
		{"agy logs", agySessions{}.WatchPlan(), "brain/01j8/.system_generated/logs", true},
		{"agy scratch", agySessions{}.WatchPlan(), "brain/01j8/scratch", false},
		{"agy steps", agySessions{}.WatchPlan(), "brain/01j8/.system_generated/steps/2", false},
		{"agy chunks", agySessions{}.WatchPlan(), "brain/01j8/.system_generated/logs/chunks", false},
		{"codex nested day", codexSessions{}.WatchPlan(), "sessions/2026/01/02", true},
		{"claude project", claudeSessions{}.WatchPlan(), "projects/-Users-me-repo", true},
		{"claude subagents", claudeSessions{}.WatchPlan(), "projects/-Users-me-repo/abc/subagents", true},
		{"claude other", claudeSessions{}.WatchPlan(), "projects/-Users-me-repo/abc/tool-results", false},
		{"root", claudeSessions{}.WatchPlan(), ".", true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := test.plan.Relevant(test.dir); got != test.want {
				t.Fatalf("Relevant(%q) = %v, want %v", test.dir, got, test.want)
			}
		})
	}
}
