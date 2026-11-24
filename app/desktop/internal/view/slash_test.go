package view

import (
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

func testSkills() []store.Skill {
	return []store.Skill{
		{Name: "review", Description: "Review a change"},
		{Name: "commit", Description: "Write a commit message"},
		{Name: "review-branch", Description: "Review a branch"},
	}
}

func skillNames(skills []store.Skill) []string {
	out := make([]string, len(skills))
	for i, s := range skills {
		out[i] = s.Name
	}
	return out
}

func TestSlashMatchesNarrowsToAgentSkills(t *testing.T) {
	skills := testSkills()

	query, matches, typing := slashMatches(skills, "/rev")
	if !typing || query != "rev" {
		t.Fatalf("typing = %v, query = %q", typing, query)
	}
	if got := strings.Join(skillNames(matches), ","); got != "review,review-branch" {
		t.Fatalf("prefix matches = %s", got)
	}

	// A substring ranks after a prefix, and a subsequence after that.
	_, matches, _ = slashMatches(skills, "/view")
	if got := strings.Join(skillNames(matches), ","); got != "review,review-branch" {
		t.Fatalf("substring matches = %s", got)
	}
	_, matches, _ = slashMatches(skills, "/rc")
	if got := strings.Join(skillNames(matches), ","); got != "review-branch" {
		t.Fatalf("subsequence matches = %s", got)
	}

	// A space ends the command, and only the start of the draft is one.
	for _, draft := range []string{"/review a file", "look at /rev", "rev"} {
		if _, _, typing := slashMatches(skills, draft); typing {
			t.Fatalf("%q was read as a command", draft)
		}
	}
	if _, matches, typing := slashMatches(skills, "/zzz"); !typing || len(matches) != 0 {
		t.Fatalf("no-match command = %v, %d matches", typing, len(matches))
	}
}

// TestComposeMessageKeepsCommandFirst: the agent's CLI only reads a slash
// command at the start of the message, so a pinned quote follows it instead
// of coming first.
func TestComposeMessageKeepsCommandFirst(t *testing.T) {
	got := composeMessage([]string{"先选 Cluster"}, "/review main")
	want := "/review main\n\n> 先选 Cluster"
	if got != want {
		t.Fatalf("sent = %q, want %q", got, want)
	}
}

func TestSlashMenuInsertsSkillInNewChat(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.engines = []source.EngineInfo{{ID: "claude", Name: "Claude Code", Skills: testSkills()}}
	app.enginesLoaded, app.enginesProbed = true, true
	app.openNewChat("/repo/oneAgent")

	tt := ui.NewTester(app.View, 1100, 800)
	tt.Frame()
	tt.Type("/")
	tt.Frame()
	if app.newChat.Draft != "/" {
		t.Fatalf("draft = %q, want /", app.newChat.Draft)
	}
	if !tt.HasText("/review") || !tt.HasText("Review a change") {
		t.Fatalf("menu does not list the agent's skills: %v", tt.Texts())
	}

	// Down moves the highlight; Enter inserts that command instead of
	// sending the half-typed text.
	tt.Key(0, ui.KeyDown)
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	if app.newChat.Draft != "/commit " {
		t.Fatalf("draft after choosing = %q, want /commit ", app.newChat.Draft)
	}
	// The next frame puts the caret after the inserted command.
	tt.Frame()

	tt.Type("the change")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	app.watching.Wait()

	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.newReqs) != 1 {
		t.Fatalf("new session requests = %d, want 1", len(fs.newReqs))
	}
	if fs.newReqs[0].Text != "/commit the change" {
		t.Fatalf("sent = %q, want the chosen command", fs.newReqs[0].Text)
	}
}

func TestSlashMenuInsertsSkillInConversation(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.engines = []source.EngineInfo{{ID: "claude", Name: "Claude Code", Skills: testSkills()}}
	app.enginesLoaded, app.enginesProbed = true, true
	// A label only the composer chip shows, so the click below lands on the
	// composer rather than on the session header.
	app.modelChoice = "gemini-3-pro"

	tt := ui.NewTester(app.View, 1200, 800)
	tt.Frame()
	chip, ok := tt.Find("gemini-3-pro")
	if !ok {
		t.Fatal("composer model chip not found")
	}
	// The input sits just above the chip row inside the composer card.
	tt.ClickAt(chip.X+60, chip.Y-24)
	tt.Frame()
	tt.Type("/rev")
	tt.Frame()
	if app.draft != "/rev" {
		t.Fatalf("draft = %q, want /rev (composer not focused?)", app.draft)
	}
	if !tt.HasText("/review") {
		t.Fatalf("menu does not list the session agent's skills: %v", tt.Texts())
	}
	tt.Key(0, ui.KeyEnter)
	if app.draft != "/review " {
		t.Fatalf("draft after choosing = %q, want /review ", app.draft)
	}
	tt.Frame()
	tt.Type("main")
	if app.draft != "/review main" {
		t.Fatalf("arguments landed at %q, want after the command", app.draft)
	}
}
