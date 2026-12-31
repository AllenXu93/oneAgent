package view

import (
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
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

func TestComposerCLISelectionAndHeaderDirectory(t *testing.T) {
	src := layoutFakeSource(t)
	src.engineCatalog = append(src.engineCatalog, source.EngineInfo{ID: "grok", Name: "Grok", Installed: true})
	app := New(src)
	app.headerDetail = true // the full path lives in the header's detail section
	window := ui.NewTester(app.View, 1200, 800)
	window.Frame()
	if !window.HasText("/repo/oneAgent") {
		t.Fatal("session header does not show the current directory")
	}
	if err := window.Click("CLI · Claude"); err != nil {
		t.Fatal(err)
	}
	window.Frame()
	if !window.HasText("Grok") || !window.HasText("Codex") {
		t.Fatal("CLI choices unavailable before handoff scan")
	}
	if err := window.Click("Grok"); err != nil {
		t.Fatal(err)
	}
	window.Frame()
	if !window.HasText("CLI · Grok") || !window.HasText("新建 Grok 关联会话") || app.send("审查代码") {
		t.Fatal("a pending handoff must keep Grok selected and prevent sending to Claude")
	}
	app.reviews.form = &handoff.ReviewScope{Scope: handoff.Scope{
		SourceRevision: &handoff.Revision{Branch: "task/review", Head: "7abb0e0"},
	}}
	app.reviews.catalogs[app.reviews.machine] = &reviewCatalog{engines: []source.EngineInfo{
		{ID: "grok", Models: []string{"grok-default-model", "grok-target-model"}, DefaultModel: "grok-default-model", Efforts: []string{"high"}},
		{ID: "codex", Models: []string{"codex-target-model"}, DefaultModel: "codex-target-model", Efforts: []string{"low"}},
	}}
	window.Frame()
	directory, hasDirectory := window.Find("/repo/oneAgent")
	branch, hasBranch := window.Find("task/review")
	cli, hasCLI := window.Find("CLI · Grok")
	if !hasDirectory || !hasBranch || !hasCLI || directory.Y >= cli.Y || branch.Y >= cli.Y {
		t.Fatalf("directory and branch belong above the CLI controls: directory=%+v %t, branch=%+v %t, CLI=%+v %t",
			directory, hasDirectory, branch, hasBranch, cli, hasCLI)
	}
	for _, label := range []string{"默认（grok-default-model）", "grok-target-model", "默认", "高"} {
		if err := window.Click(label); err != nil {
			t.Fatalf("choose Grok settings: %v", err)
		}
		window.Frame()
	}
	if app.reviews.model != "grok-target-model" || app.reviews.effort != "high" {
		t.Fatalf("handoff composer chose model %q and effort %q", app.reviews.model, app.reviews.effort)
	}
	for _, label := range []string{"CLI · Grok", "Codex"} {
		if err := window.Click(label); err != nil {
			t.Fatal(err)
		}
		window.Frame()
	}
	if app.reviews.model != "" || app.reviews.effort != "" || !window.HasText("默认（codex-target-model）") {
		t.Fatal("switching CLI must use the new catalog and clear the previous choices")
	}
	if err := window.Click("返回续聊"); err != nil {
		t.Fatal(err)
	}
	window.Frame()
	if !window.HasText("CLI · Claude") || app.draft != "审查代码" {
		t.Fatal("cancel should restore the source CLI and preserve the draft")
	}
}

func TestComposerCatalogRefreshPreservesDraft(t *testing.T) {
	src := layoutFakeSource(t)
	app := New(src)
	app.openNewChat("/repo")
	nc := app.newChat
	nc.Engine = "codex"
	nc.Draft = "continue here"
	app.syncNewChat(nc)
	all := src.engineCatalog
	check := func(want bool) {
		t.Helper()
		catalog, ready := app.sessionCatalog(src.rows[0])
		for _, spec := range []pickSpec{
			composerCLISpec(app.newChatEngines(nc), app.newChatCatalogReady(nc), nc.Engine),
			composerCLISpec(catalog, ready, src.rows[0].Engine),
		} {
			found := false
			for _, opt := range spec.sections[0].options {
				if opt.value == "codex" {
					found = true
					if opt.disabled == want {
						t.Fatalf("codex availability: %+v", opt)
					}
				}
			}
			if !found {
				t.Fatal("missing Codex option")
			}
		}
		if nc.Engine != "codex" || nc.Draft != "continue here" {
			t.Fatal("changed draft or target on inventory update")
		}
	}
	check(true)
	src.engineCatalog = all[:1]
	app.refreshComposerCatalogs()
	check(false)
	src.engineCatalog = all
	app.refreshComposerCatalogs()
	check(true)
}

func TestComposerCardGeometryMatches(t *testing.T) {
	for _, size := range desktopLayoutSizes {
		a, w := newDesktopLayoutTester(t, size[0], size[1])
		first, ok := w.AccessByRole(ui.RoleTextField, "")
		if !ok {
			t.Fatal("session input missing")
		}
		a.openNewChat("/repo/oneAgent")
		w.Frame()
		next, ok := w.AccessByRole(ui.RoleTextField, "")
		if !ok || first.Bounds.X != next.Bounds.X || first.Bounds.W != next.Bounds.W || first.Bounds.H != next.Bounds.H {
			t.Fatalf("%v: session=%v new=%v", size, first.Bounds, next.Bounds)
		}
	}
}
