package view

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/egoist/mygo/ui/markdown/parser"
)

func TestPreviewKeepsSnapshotAcrossRemovalAndReplacement(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.txt")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	a := New(newFakeSource(t))
	a.openSession("m:a")
	a.openFile(path)
	p := a.filePane
	item := p.preview
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	a.checkPreview(p, item)
	a.reloadPanelPath(p, item, false)
	if item.change == "" || item.code.Buffer.String() != "old" {
		t.Fatalf("deleted preview: %+v", item)
	}
	if err := os.WriteFile(path, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	a.checkPreview(p, item)
	if item.change != "文件已更新" || item.code.Buffer.String() != "old" {
		t.Fatal(item.change)
	}
	a.reloadPanelPath(p, item, false)
	if item.change != "" || item.code.Buffer.String() != "new" {
		t.Fatal(item.change)
	}
}

func TestNativePromptAttachments(t *testing.T) {
	files := []string{"/tmp/a b.txt", "/tmp/notes.md"}
	for _, agent := range []string{"codex", "claude", "pi", "agy", "grok"} {
		for _, text := range []string{"检查一下", "", "/review 修复"} {
			msg := engine.EncodePrompt(agent, text, nil, files)
			if strings.HasPrefix(text, "/") && !strings.HasPrefix(msg, text) {
				t.Fatal(msg)
			}
			b := model.Block{Text: engine.MessageWithImages(msg, []string{"/tmp/img.png"})}
			b.Parts, _ = engine.MessageParts(b.Text)
			body, _, got, parts := engine.DecodePrompt(agent, b.Text, b.Parts, b.Files)
			if body != text || !slices.Equal(files, got) || len(parts) != 2 || parts[1].Type != "image" || !strings.Contains(b.Parts[0].Text, "notes.md") {
				t.Fatalf("%s: %q %v %+v", agent, body, got, parts)
			}
		}
	}

}

func TestClaudeAttachmentFoldsIntoOriginalPrompt(t *testing.T) {
	d, _ := engine.Lookup("claude")
	events, _ := d.Sessions().ParseLine([]byte(`{"type":"attachment","attachment":{"type":"file","filename":"/tmp/test.txt","content":{"type":"text","data":"sensitive"}}}`), &engine.SessionMeta{})
	turn := new(model.Turn)
	turnview.Apply(turn, engine.Event{Type: engine.TypeUser, Text: "check\n\n@/tmp/test.txt"})
	if len(events) != 1 || !turnview.Apply(turn, events[0]) || len(turn.Blocks) != 1 || len(turn.Blocks[0].Files) != 1 {
		t.Fatal(events, turn)
	}
	body, _, files, _ := engine.DecodePrompt("claude", turn.Blocks[0].Text, nil, turn.Blocks[0].Files)
	if body != "check" || !slices.Equal(files, []string{"/tmp/test.txt"}) {
		t.Fatal(body, files)
	}
}

func TestSessionLinkRoutes(t *testing.T) {
	f := newFakeSource(t)
	f.rows[1].NativeID = "n1"
	f.rows = append(f.rows, model.Session{Key: "r:cloud:codex:n1", NativeID: "n1", Machine: "cloud", Engine: "codex", Remote: true})
	a := New(f)
	a.openSession("m:a")
	origin := a.detail.Session
	a.draft = "保留草稿"
	a.openMessageLink(&a.md, origin, "codex://threads/n1")
	if a.selected != "c:codex:n1" || a.drafts[origin.Key] != "保留草稿" {
		t.Fatal(a.selected)
	}
	a.openMessageLink(&a.md, origin, "oneagent://session?session=cloud%3Acodex%3An1&turn=target")
	if a.selected != "r:cloud:codex:n1" || a.completions.target.TurnID != "target" {
		t.Fatal(a.selected, a.completions.target)
	}
	a.openMessageLink(&a.md, model.Session{Machine: "different"}, "codex://threads/n1")
	if a.uiErr == "" || a.selected != "r:cloud:codex:n1" {
		t.Fatal("ambiguous link")
	}
	a.openMessageLink(&a.md, origin, "codex://threads/n1")
	if a.uiErr != "" || a.selected != "c:codex:n1" {
		t.Fatal("valid link did not recover", a.uiErr, a.selected)
	}
	for _, bad := range []string{"codex://command/run", "https://threads/test", "oneagent://session/../run", "claude://user@session/n1"} {
		if _, ok := engine.ParseSessionLink(bad); ok {
			t.Fatal(bad)
		}
	}
	const text = "查看 codex://threads/n1。\n\n[打开](pi://session/abcd)\n\n```\nclaude://session/test\n```"
	got, _ := fileLookup(statLocalFile).buildPaperDisplay(text, parser.Parse(text), nil, false, nil)
	if !strings.Contains(got, "[codex://threads/n1]") || strings.Contains(got, "[claude://") || !strings.Contains(got, "[打开](pi://session/abcd)") {
		t.Fatal(got)
	}
}
