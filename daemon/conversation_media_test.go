//go:build darwin || linux

package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

func TestOldCollectedImagesRecoverFromNativeFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	db, err := local.Open(t.TempDir(), "mac")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	row := `{"type":"response_item","timestamp":"2026-11-10T01:00:00Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"look"},{"type":"input_image","image_url":"data:image/png;base64,aW1hZ2U="}]}}` + "\n"
	if err = os.WriteFile(path, []byte(row), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	err = db.Commit(ctx, local.Key{Engine: "codex", NativeID: "n"}, local.Step{Path: path, Meta: engine.SessionMeta{CWD: "/repo"}, Complete: true, Events: []store.Event{{Event: engine.Event{Type: engine.TypeUser, Text: "look"}}}})
	if err != nil {
		t.Fatal(err)
	}
	manager, err := session.NewManager(session.Options{StateDir: filepath.Join(t.TempDir(), "state")})
	if err != nil {
		t.Fatal(err)
	}
	s := newConversations(manager, db)
	got, err := s.Read(ctx, ConversationRead{ID: "codex:n", Raw: true})
	if err != nil || len(got.Events) != 1 || !strings.Contains(got.Events[0].Text, "![图片]") {
		t.Fatalf("recovered: %+v %v", got, err)
	}
	if err = os.WriteFile(path, []byte(row+strings.ReplaceAll(row, "look", "next")), 0600); err != nil {
		t.Fatal(err)
	}
	got, err = s.Read(ctx, ConversationRead{ID: "codex:n", Raw: true})
	if err != nil || len(got.Events) != 1 {
		t.Fatalf("uncollected data entered archive: %+v %v", got, err)
	}
}

func TestNativeImageCopiesEnrichWithoutDuplicateMessages(t *testing.T) {
	at := time.Now()
	live := []observedEvent{{source: "worker", event: engine.Event{Type: engine.TypeUser, Text: "look", Time: at, TurnID: "turn", NativeMessageID: "native-user-id"}}}
	native := []observedEvent{{source: "native", event: engine.Event{Type: engine.TypeUser, Text: "look\n\n![图片](</tmp/image.png>)", Time: at.Add(time.Millisecond), NativeMessageID: "native-user-id"}}}
	run := session.Session{TurnID: "turn", Updated: at.Add(time.Second)}
	got := reconcileConversation(native, live, run)
	if len(got) != 1 || !strings.Contains(got[0].Event.Text, "image.png") {
		t.Fatalf("merged: %+v", got)
	}
	if live[0].event.Text != "look" {
		t.Fatal("modified managed transcript cache")
	}
	live[0].event.Text = engine.MessageWithImages("look", []string{"/tmp/original.png"})
	got = reconcileConversation(native, live, run)
	if len(got) != 1 {
		t.Fatalf("same user message shown twice: %+v", got)
	}
}
