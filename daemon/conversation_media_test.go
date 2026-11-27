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

func TestAGYImagePromptWithTextOnlyNativeCopy(t *testing.T) {
	at := time.Now().UTC()
	const question = "look at this"
	const answer = "the image shows a terminal"
	workerPrompt := engine.MessageWithImages(question, []string{"/tmp/original.png"})
	worker := []observedEvent{
		{source: "worker-user", event: engine.Event{Type: engine.TypeUser, Text: workerPrompt, Time: at, TurnID: "turn"}},
		{source: "worker-reply", event: engine.Event{Type: engine.TypeAssistant, Text: answer, Time: at.Add(4 * time.Second), TurnID: "turn"}},
	}
	for _, tt := range []struct {
		name        string
		engine      string
		prompt      string
		reply       string
		repeat      bool
		wantPrompts int
	}{
		{name: "same turn", engine: "agy", prompt: question, reply: answer, wantPrompts: 1},
		{name: "no shared output", engine: "agy", prompt: question, reply: "different reply", wantPrompts: 2},
		{name: "different attachment", engine: "agy", prompt: engine.MessageWithImages(question, []string{"/tmp/other.png"}), reply: answer, wantPrompts: 2},
		{name: "ambiguous repeated prompt", engine: "agy", prompt: question, reply: answer, repeat: true, wantPrompts: 3},
		{name: "other engine", engine: "codex", prompt: question, reply: answer, wantPrompts: 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			native := []observedEvent{
				{source: "native-user", event: engine.Event{Type: engine.TypeUser, Text: tt.prompt, Time: at.Add(time.Second)}},
				{source: "native-reply", event: engine.Event{Type: engine.TypeAssistant, Text: tt.reply, Time: at.Add(2 * time.Second)}},
			}
			if tt.repeat {
				native = append(native, observedEvent{source: "repeated-user", event: engine.Event{
					Type: engine.TypeUser, Text: tt.prompt, Time: at.Add(3 * time.Second),
				}})
			}
			got := reconcileConversation(native, worker, session.Session{Engine: tt.engine, TurnID: "turn", Status: session.StatusCompleted})
			var prompts int
			for _, event := range got {
				if event.Event.Type == engine.TypeUser {
					prompts++
				}
			}
			if prompts != tt.wantPrompts {
				t.Fatalf("user messages = %d, want %d", prompts, tt.wantPrompts)
			}
			if tt.wantPrompts == 1 && (len(got) != 2 || got[0].Event.Text != workerPrompt ||
				got[1].Event.Text != answer || got[0].Event.TurnID != got[1].Event.TurnID) {
				t.Fatalf("expected one turn retaining the image and reply, got %+v", got)
			}
		})
	}
}
