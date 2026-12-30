package view

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
)

var busyError = "等待 Codex 释放写入权超时，消息未发送: " + engine.ErrSessionBusy.Error()

func refusedTurn(key, text string, blocks ...*model.Block) *model.Detail {
	t := &model.Turn{ID: "t1", Key: "id:t1", Status: "incomplete",
		Blocks: append([]*model.Block{{Kind: model.BlockUser, Text: text}}, blocks...)}
	return &model.Detail{Session: model.Session{Key: key}, Turns: []*model.Turn{t}}
}

func TestWriterBusyReturnsMessageToComposer(t *testing.T) {
	app := New(newFakeSource(t))
	key := "local:codex:native"
	app.selected = key
	app.sentTurns[unsentTurn(key, "id:t1")] = true

	d := refusedTurn(key, "hello", &model.Block{Kind: model.BlockError, Text: busyError})
	app.retractUnsent(d)

	if app.draft != "hello" {
		t.Fatalf("draft = %q, want the refused message", app.draft)
	}
	if !app.unsentTurns[unsentTurn(key, "id:t1")] {
		t.Fatal("the refused turn should be marked unsent")
	}
	if turns := app.conversationTurns(d); len(turns) != 0 {
		t.Fatalf("conversation still holds the refused turn: %d turns", len(turns))
	}
}

func TestWriterBusyLeavesAnotherClientsSendAlone(t *testing.T) {
	app := New(newFakeSource(t))
	key := "local:codex:native"
	app.selected = key

	d := refusedTurn(key, "hello", &model.Block{Kind: model.BlockError, Text: busyError})
	app.retractUnsent(d)

	if app.draft != "" || len(app.conversationTurns(d)) != 1 {
		t.Fatal("a turn this window did not send must stay in the conversation")
	}
}

func TestWriterBusyKeepsTheDraftTheUserTyped(t *testing.T) {
	app := New(newFakeSource(t))
	key := "local:codex:native"
	app.selected = key
	app.draft = "typing something else"
	app.sentTurns[unsentTurn(key, "id:t1")] = true

	d := refusedTurn(key, "hello", &model.Block{Kind: model.BlockError, Text: busyError})
	app.retractUnsent(d)

	if app.draft != "typing something else" {
		t.Fatalf("draft = %q, want the user's own text", app.draft)
	}
	if len(app.conversationTurns(d)) != 1 {
		t.Fatal("the refused turn must stay visible when the composer is in use")
	}
}

func TestWriterBusyLeavesAStartedTurnAlone(t *testing.T) {
	app := New(newFakeSource(t))
	key := "local:codex:native"
	app.selected = key
	app.sentTurns[unsentTurn(key, "id:t1")] = true

	d := refusedTurn(key, "hello",
		&model.Block{Kind: model.BlockAssistant, Text: "done"},
		&model.Block{Kind: model.BlockError, Text: busyError})
	app.retractUnsent(d)

	if app.draft != "" || len(app.conversationTurns(d)) != 1 {
		t.Fatal("a turn that ran must not be returned to the composer")
	}
}

func TestWriterBusyReturnsAnUnselectedSessionDraft(t *testing.T) {
	app := New(newFakeSource(t))
	key := "local:codex:native"
	app.selected = "other"
	app.sentTurns[unsentTurn(key, "id:t1")] = true

	d := refusedTurn(key, "hello", &model.Block{Kind: model.BlockError, Text: busyError})
	app.retractUnsent(d)

	if app.drafts[key] != "hello" {
		t.Fatalf("saved draft = %q, want the refused message", app.drafts[key])
	}
	if app.draft != "" {
		t.Fatal("another session's composer must not change")
	}
}

func TestWriterBusyReturnsPicturesThatStillExist(t *testing.T) {
	dir := t.TempDir()
	one, two := filepath.Join(dir, "one.png"), filepath.Join(dir, "two.png")
	for _, path := range []string{one, two} {
		if err := os.WriteFile(path, []byte("png"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	app := New(newFakeSource(t))
	key := "local:codex:native"
	app.selected = key
	app.sentTurns[unsentTurn(key, "id:t1")] = true

	text := "看看\n\nLocal image files, to read with the Read tool:\n- " + one + "\n- " + two
	d := refusedTurn(key, text, &model.Block{Kind: model.BlockError, Text: busyError})
	app.retractUnsent(d)

	if app.draft != "看看" || len(app.attachments) != 2 {
		t.Fatalf("draft %q with %d pictures, want the message and both pictures", app.draft, len(app.attachments))
	}
}

// The error kind is what a host acts on; the CLI's wording is not part of the
// contract, so a busy block with unfamiliar text still returns to the composer.
func TestWriterBusyKindReturnsMessageToComposer(t *testing.T) {
	app := New(newFakeSource(t))
	key := "local:claude:native"
	app.selected = key
	app.sentTurns[unsentTurn(key, "id:t1")] = true

	d := refusedTurn(key, "hello", &model.Block{
		Kind: model.BlockError, Text: "the remote agent refused this turn",
		ErrorKind: engine.ErrorKindBusy,
	})
	app.retractUnsent(d)

	if app.draft != "hello" {
		t.Fatalf("draft = %q, want the refused message", app.draft)
	}
	if turns := app.conversationTurns(d); len(turns) != 0 {
		t.Fatalf("conversation still holds the refused turn: %d turns", len(turns))
	}
}

func TestWriterBusyRestoresFileRefsFromDriver(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test note.txt")
	if err := os.WriteFile(path, []byte("note"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"codex", "pi", "claude", "agy", "grok"} {
		a := New(newFakeSource(t))
		a.selected = "local:" + agent + ":native"
		a.sentTurns[unsentTurn(a.selected, "id:t1")] = true
		d := refusedTurn(a.selected, engine.EncodePrompt(agent, "看看", nil, []string{path}), &model.Block{Kind: model.BlockError, Text: busyError})
		d.Session.Engine = agent
		a.retractUnsent(d)
		if a.draft != "看看" || len(a.attachments) != 1 || a.attachments[0] != path {
			t.Fatal(agent, a.draft, a.attachments)
		}
	}
}
