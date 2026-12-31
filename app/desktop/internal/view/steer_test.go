package view

import "testing"

// TestSteerReason: a message that belongs to its turn alone says why it
// cannot join the running one, and a plain message says nothing.
func TestSteerReason(t *testing.T) {
	if got := steerReason("codex", 0, false, false); got != "" {
		t.Fatalf("plain message reason = %q, want none", got)
	}
	for _, id := range []string{"codex", "claude"} {
		if got := steerReason(id, 2, false, false); got != "" {
			t.Fatalf("%s image steer: %q", id, got)
		}
	}
	if got := steerReason("agy", 1, false, false); got == "" {
		t.Fatal("a picture should need its own turn")
	}
	if got := steerReason("codex", 0, true, false); got == "" {
		t.Fatal("a model change should need its own turn")
	}
	if got := steerReason("codex", 0, false, true); got == "" {
		t.Fatal("an effort change should need its own turn")
	}
}

// TestEngineSteeringSupport separates engines that join a running turn from
// those that can only queue the message as the next one.
func TestEngineSteeringSupport(t *testing.T) {
	if !engineSteers("claude") {
		t.Fatal("claude should take a message mid-turn")
	}
	if !engineSteers("agy") {
		t.Fatal("agy supports steering through ACP")
	}
	if !engineSteers("") {
		t.Fatal("an unknown engine should still be offered the attempt")
	}
}
