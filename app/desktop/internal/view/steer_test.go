package view

import "testing"

// TestSteerReason: a message that belongs to its turn alone says why it
// cannot join the running one, and a plain message says nothing.
func TestSteerReason(t *testing.T) {
	if got := steerReason(0, false, false); got != "" {
		t.Fatalf("plain message reason = %q, want none", got)
	}
	if got := steerReason(1, false, false); got == "" {
		t.Fatal("a picture should need its own turn")
	}
	if got := steerReason(0, true, false); got == "" {
		t.Fatal("a model change should need its own turn")
	}
	if got := steerReason(0, false, true); got == "" {
		t.Fatal("an effort change should need its own turn")
	}
}

// TestEngineSteeringSupport separates engines that join a running turn from
// those that can only queue the message as the next one.
func TestEngineSteeringSupport(t *testing.T) {
	if !engineSteers("claude") {
		t.Fatal("claude should take a message mid-turn")
	}
	if engineSteers("agy") {
		t.Fatal("agy only runs queued input as the next turn")
	}
	if !engineSteers("") {
		t.Fatal("an unknown engine should still be offered the attempt")
	}
}
