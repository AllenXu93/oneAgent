//go:build darwin || linux

package session

import (
	"context"
	"path/filepath"
	"testing"
)

func TestConversationIDStaysStableWhenNativeIDArrives(t *testing.T) {
	ctx := context.Background()
	manager, err := NewManager(Options{StateDir: filepath.Join(t.TempDir(), "state")})
	if err != nil {
		t.Fatal(err)
	}
	s := Session{Engine: "codex", Status: StatusCompleted}
	if err = createSession(manager.Root(), &s); err != nil {
		t.Fatal(err)
	}
	before, err := manager.Conversation(ctx, s.ID)
	if err != nil || before.ID != s.ID {
		t.Fatalf("before native ID: %+v %v", before, err)
	}
	s.NativeID = "thread"
	if err = writeSession(manager.Root(), s); err != nil {
		t.Fatal(err)
	}
	after, err := manager.Conversation(ctx, "codex:thread")
	if err != nil || after.ID != before.ID || len(after.Managed) != 1 {
		t.Fatalf("after native ID: %+v %v", after, err)
	}
}
