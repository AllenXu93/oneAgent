package view

import (
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/egoist/mygo/ui"
)

// TestModelSelectSearches drives the model chip the way a person does: click
// it, type into the search field, and press Enter. The query narrows the rows,
// so Enter takes the typed model rather than the list's first row.
func TestModelSelectSearches(t *testing.T) {
	app := New(newFakeSource(t))
	// The session's catalog is read in the background; the test states it so
	// the rows do not depend on when that read lands.
	app.engines = []source.EngineInfo{{
		ID: "claude", Name: "Claude Code",
		Models:  []string{"claude-opus-5.5", "claude-sonnet-5"},
		Efforts: []string{"low", "medium", "high", "max"},
	}}
	app.enginesLoaded = true
	// A label only the composer chip shows, so the click cannot land on the
	// header's model text.
	app.modelChoice = "gemini-3-pro"
	tt := ui.NewTester(app.View, 1200, 800)
	tt.Frame()

	if err := tt.Click("gemini-3-pro"); err != nil {
		t.Fatalf("open model select: %v", err)
	}
	tt.Frame()
	if app.pickOpen != "model" {
		t.Fatalf("model panel = %q, want model", app.pickOpen)
	}
	if !tt.HasText("默认") {
		t.Fatal("model panel does not list its choices")
	}

	// Opening the panel puts the caret in the search field, so typing goes
	// there even though the composer had the focus before.
	tt.Type("son")
	tt.Frame()
	if app.pickQuery != "son" {
		t.Fatalf("search query = %q, want son", app.pickQuery)
	}
	if tt.HasText("默认") || !tt.HasText("claude-sonnet-5") {
		t.Fatalf("search did not narrow the rows: %v", tt.Texts())
	}

	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if app.modelChoice != "claude-sonnet-5" {
		t.Fatalf("chosen model = %q, want claude-sonnet-5", app.modelChoice)
	}
	if app.pickOpen != "" {
		t.Fatalf("panel stayed open after choosing: %q", app.pickOpen)
	}
}

// TestModelOptionsFollowEngine keeps a CLI's list to the models that CLI
// accepts: choosing another CLI's model would fail the send.
func TestModelOptionsFollowEngine(t *testing.T) {
	app := New(newFakeSource(t))
	app.engines = []source.EngineInfo{{
		ID: "claude", Name: "Claude Code",
		Models: []string{"claude-opus-5.5", "claude-sonnet-5"},
	}}
	app.enginesLoaded = true
	app.detail.Session.Engine = "claude"
	app.detail.Session.Model = "claude-opus-5.5"
	app.sessionModel, app.modelChoice = "claude-opus-5.5", "claude-opus-5.5"

	options := app.modelOptions()
	if !contains(options, "claude-sonnet-5") {
		t.Fatalf("engine catalog missing from options: %v", options)
	}
	if contains(options, "gpt-5.6-sol") {
		t.Fatalf("options carry another CLI's model: %v", options)
	}

	// A session of an engine with no catalog keeps its own model selectable
	// rather than borrowing the previous engine's list.
	app.detail.Session.Engine = "codex"
	app.modelChoice = "gpt-5.6-sol"
	options = app.modelOptions()
	if contains(options, "claude-sonnet-5") || !contains(options, "gpt-5.6-sol") {
		t.Fatalf("options crossed engines: %v", options)
	}
}
