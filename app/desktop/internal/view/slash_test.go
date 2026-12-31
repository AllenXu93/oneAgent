package view

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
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

func itemNames(items []slashItem) []string {
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = item.name
	}
	return out
}

// waitUntil polls a background result the window reports from another
// goroutine, such as the follow flag after a new session.
// waitUntil polls ok while applying what the work the app started posted, as
// the window's frame loop would; without a window nothing else runs those
// updates.
func waitUntil(t *testing.T, app *App, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		app.drainMain()
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestSlashMatchesRanksCommandsBeforeSkills(t *testing.T) {
	// A command and a skill with the same name: the window command leads, so
	// typing its name runs the window action.
	items := slashItems([]slashItem{{name: "review", desc: "window", run: func(string) {}}}, testSkills())
	query, matches, typing := slashMatches(items, "/")
	if !typing || query != "" {
		t.Fatalf("typing = %v, query = %q", typing, query)
	}
	if got := strings.Join(itemNames(matches), ","); got != "review,review,commit,review-branch" {
		t.Fatalf("bare slash = %s", got)
	}
	if matches[0].run == nil || matches[1].run != nil {
		t.Fatal("the window command should lead its skill")
	}

	// The menu draws commands and skills as two sections, so the ranking never
	// interleaves them: a skill that matches better still follows every command.
	commands := []slashItem{
		{name: "compact", run: func(string) {}},
		{name: "model", run: func(string) {}},
	}
	_, matches, _ = slashMatches(slashItems(commands, testSkills()), "/c")
	if got := strings.Join(itemNames(matches), ","); got != "compact,commit,review-branch" {
		t.Fatalf("sections = %s", got)
	}
	// After other words the same token is only a skill: window commands act on
	// the window and are the first word of a message.
	_, matches, _ = slashMatches(slashItems(commands, testSkills()), "先看 /c")
	if got := strings.Join(itemNames(matches), ","); got != "commit,review-branch" {
		t.Fatalf("mid-sentence matches = %s", got)
	}

	// Skills keep their own ranking: prefix, then substring, then subsequence.
	skills := slashItems(nil, testSkills())
	_, matches, _ = slashMatches(skills, "/rev")
	if got := strings.Join(itemNames(matches), ","); got != "review,review-branch" {
		t.Fatalf("prefix matches = %s", got)
	}
	_, matches, _ = slashMatches(skills, "/view")
	if got := strings.Join(itemNames(matches), ","); got != "review,review-branch" {
		t.Fatalf("substring matches = %s", got)
	}
	_, matches, _ = slashMatches(skills, "/rc")
	if got := strings.Join(itemNames(matches), ","); got != "review-branch" {
		t.Fatalf("subsequence matches = %s", got)
	}

	// A command may follow ordinary text: the token at the end of the draft is
	// the one being typed.
	if start, query, typing := slashSpan("look at /rev"); !typing || start != 8 || query != "rev" {
		t.Fatalf("embedded token = %d, %q, %v", start, query, typing)
	}
	if _, matches, typing := slashMatches(skills, "look at /rev"); !typing ||
		strings.Join(itemNames(matches), ",") != "review,review-branch" {
		t.Fatalf("embedded matches = %v, %v", itemNames(matches), typing)
	}
	// A space after a complete name starts its arguments and closes the menu;
	// a lone "/ " keeps it open so every command is still offered.
	if _, matches, typing := slashMatches(skills, "/ "); !typing || len(matches) != len(skills) {
		t.Fatalf("/ plus space = %v, %d matches", typing, len(matches))
	}
	for _, draft := range []string{"/review a file", "rev"} {
		if _, _, typing := slashMatches(skills, draft); typing {
			t.Fatalf("%q was read as a command", draft)
		}
	}
	if _, matches, typing := slashMatches(skills, "/zzz"); !typing || len(matches) != 0 {
		t.Fatalf("no-match command = %v, %d matches", typing, len(matches))
	}
}

func TestSlashCommandAtTakesOnlyExactWindowNames(t *testing.T) {
	commands := []slashItem{
		{name: "model", run: func(string) {}},
		{name: "new", run: func(string) {}},
		{name: "new-and-watch", run: func(string) {}},
	}
	for _, tc := range []struct {
		draft string
		name  string
		args  string
	}{
		{"/model", "model", ""},
		{"/model sonnet", "model", "sonnet"},
		{"/MODEL  sonnet 5", "model", "sonnet 5"},
		{"/new", "new", ""},
		{"/new-and-watch 修一下", "new-and-watch", "修一下"},
	} {
		command, args, ok := slashCommandAt(commands, tc.draft)
		if !ok || command.name != tc.name || args != tc.args {
			t.Fatalf("%q = %q, %q, %v", tc.draft, command.name, args, ok)
		}
	}
	// A skill, an unknown name and a prefix all stay with the agent.
	for _, draft := range []string{"/review main", "/watch", "/mod x", " /model x"} {
		if _, _, ok := slashCommandAt(commands, draft); ok {
			t.Fatalf("%q was read as a window command", draft)
		}
	}
}

// TestComposeMessageKeepsCommandFirst: the agent's CLI only reads a slash
// command at the start of the message, so a pinned quote follows it instead
// of coming first.
func TestComposeMessageKeepsCommandFirst(t *testing.T) {
	got := composeMessage([]draftQuote{{Text: "先选 Cluster"}}, "/review main")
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
	tt.Type("/comm")
	tt.Frame()
	if app.newChat.Draft != "/comm" {
		t.Fatalf("draft = %q, want /comm", app.newChat.Draft)
	}
	if !tt.HasText("/commit") || !tt.HasText("Write a commit message") {
		t.Fatalf("menu does not list the agent's skills: %v", tt.Texts())
	}
	if tt.HasText("/model") {
		t.Fatalf("narrowed menu still lists the window commands: %v", tt.Texts())
	}

	// Enter inserts that command instead of sending the half-typed text.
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

func TestReviewCommandInConversation(t *testing.T) {
	fs := &fakeReviewSource{fakeSource: newFakeSource(t), actions: make(chan daemonapi.ReviewAction, 8)}
	app := New(fs)
	tt := ui.NewTester(app.View, 1200, 800)
	focusComposer(t, app, tt)
	tt.Type("/review")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if len(fs.actions) != 0 || !tt.HasText("开始评审") {
		t.Fatal("expected reviewer picker before dispatch")
	}
	tt.Key(0, ui.KeyEnter)
	app.watching.Wait()
	check := func(action, scope string) {
		t.Helper()
		select {
		case p := <-fs.actions:
			if p.Key != "m:a" || p.Action != "loop-"+action || p.Request.Instruction != scope {
				t.Fatalf("action=%+v", p)
			}
		default:
			t.Fatalf("missing %s action; draft=%q", action, app.draft)
		}
	}
	check("start", "修复长上下文计价")
	for _, action := range []string{"status", "stop", "resume"} {
		if !app.send("/review " + action) {
			t.Fatalf("button rejected %s", action)
		}
		app.watching.Wait()
		check(action, "")
	}
	app.sendWith("/review start 只检查计价", true)
	app.watching.Wait()
	check("start", "只检查计价")
	fs.engineCatalog = []source.EngineInfo{{ID: "claude", Installed: true}, {ID: "agy", Installed: true, Models: []string{"gemini-4-neon-high"}}}
	app.engines, app.enginesLoaded, app.enginesProbed = fs.engineCatalog, true, true
	_ = fs.SetAgentDefaults("", "agy", source.AgentDefaults{Model: "gemini-4-neon-high"})
	app.send("/review agy 只看缓存")
	app.watching.Wait()
	select {
	case p := <-fs.actions:
		if p.Request.Engine != "agy" || p.Request.Model != "gemini-4-neon-high" || p.Request.Effort != "" || p.Request.Instruction != "只看缓存" {
			t.Fatalf("explicit reviewer %+v", p)
		}
	default:
		t.Fatal("explicit agent did not start")
	}
	app.send("/review")
	tt.Frame()
	if !tt.HasText("评审 · Antigravity") || !tt.HasText("gemini-4-neon-high") {
		t.Fatal("last reviewer not selected")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if tt.HasText("开始评审") || len(fs.actions) > 0 {
		t.Fatal("cancel launched review")
	}
	if _, _, ok := slashCommandAt(app.conversationSlashCommands(), "/review main"); ok {
		t.Fatal("intercepted agent review arguments")
	}
}

func TestReviewChoiceUsesSelectedModel(t *testing.T) {
	fs := &fakeReviewSource{fakeSource: newFakeSource(t), actions: make(chan daemonapi.ReviewAction, 2)}
	fs.engineCatalog = []source.EngineInfo{{ID: "claude", Installed: true}, {ID: "agy", Installed: true, Models: []string{"gemini-test"}}}
	app := New(fs)
	tt := ui.NewTester(app.View, 1200, 800)
	focusComposer(t, app, tt)
	app.send("/review")
	tt.Frame()
	for _, label := range []string{"评审 · Claude", "Antigravity", "默认", "gemini-test", "开始评审"} {
		if err := tt.Click(label); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		tt.Frame()
	}
	select {
	case p := <-fs.actions:
		if p.Request.Engine != "agy" || p.Request.Model != "gemini-test" || p.Request.Effort != "" || p.ReviewerKey != "" {
			t.Fatalf("wrong reviewer %+v", p)
		}
	default:
		t.Fatal("not started")
	}
	fs.startErr = errors.New("unavailable")
	app.send("/review claude")
	if fs.last.Engine != "agy" || fs.last.Model != "gemini-test" {
		t.Fatal("rejected start replaced saved reviewer")
	}
}

func TestReviewChooseLinkedAgent(t *testing.T) {
	fs := &fakeReviewSource{fakeSource: newFakeSource(t), actions: make(chan daemonapi.ReviewAction, 3)}
	fs.rows[0].NativeID = "src"
	peer := model.Session{Key: "peer", ManagedID: "peer", NativeID: "target", Title: "现有评审", Engine: "agy", Model: "gemini", Status: "completed", Machine: "macbook", CWD: fs.rows[0].CWD}
	fs.rows = append(fs.rows, peer)
	app := New(fs)
	tt := ui.NewTester(app.View, 1200, 800)
	focusComposer(t, app, tt)
	app.reviews.tasks = []handoff.Task{{Record: handoff.Record{Source: reviewRef(fs.rows[0], "src"), Request: handoff.Request{Machine: peer.Machine, Engine: peer.Engine}}, Child: &handoff.Child{ID: peer.ManagedID}}}
	app.send("/review")
	tt.Frame()
	for _, label := range []string{"评审 · Claude", "Antigravity · 现有评审", "开始评审"} {
		if err := tt.Click(label); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		tt.Frame()
	}
	select {
	case p := <-fs.actions:
		if p.SourceTarget == nil || p.SourceTarget.NativeID != "src" || p.SourceTarget.CWD != peer.CWD || p.ReviewerTarget == nil || p.ReviewerTarget.ManagedID != peer.ManagedID || p.ReviewerTarget.NativeID != peer.NativeID {
			t.Fatalf("missing review selection: %+v", p)
		}
		if p.ReviewerKey != peer.Key || p.Key != "m:a" || p.Request.Engine != peer.Engine || p.Request.Model != peer.Model {
			t.Fatalf("wrong peer: %+v", p)
		}
	default:
		t.Fatal("review did not start")
	}
	app.send("/review")
	if p := app.reviews.picker; p == nil || p.peer != "" || p.Engine != peer.Engine {
		t.Fatalf("should remember agent only, got %+v", p)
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

// focusComposer puts the caret in the conversation's composer through the
// model chip, the only label the test can click.
func focusComposer(t *testing.T, app *App, tt *ui.Tester) {
	t.Helper()
	app.modelChoice = "gemini-3-pro"
	tt.Frame()
	chip, ok := tt.Find("gemini-3-pro")
	if !ok {
		t.Fatal("composer model chip not found")
	}
	tt.ClickAt(chip.X+60, chip.Y-24)
	tt.Frame()
}

// TestUsageCommandShowsQuotaTip: Enter on a window command runs it and clears
// the draft instead of sending "/usage" to the agent. The answer is the
// agent's quota, shown beside the composer rather than a page away.
func TestUsageCommandShowsQuotaTip(t *testing.T) {
	fs := newFakeSource(t)
	ready := make(chan struct{})
	fs.quotaReady = ready
	app := New(fs)
	app.engines = []source.EngineInfo{{ID: "claude", Name: "Claude Code", Skills: testSkills()}}
	app.enginesLoaded, app.enginesProbed = true, true

	tt := ui.NewTester(app.View, 1200, 800)
	tt.Frame()
	focusComposer(t, app, tt)
	tt.Type("/usage")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	close(ready)
	app.watching.Wait()

	if app.draft != "" {
		t.Fatalf("draft after running /usage = %q, want empty", app.draft)
	}
	if app.settings != nil {
		t.Fatal("/usage opened the usage page")
	}
	if app.quota == nil || app.quota.loading || app.quota.err != "" {
		t.Fatalf("quota tip = %+v", app.quota)
	}
	if app.quota.name != "Claude Code" || app.quota.quota.Plan != "Max plan" {
		t.Fatalf("quota tip = %+v", app.quota)
	}
	fs.mu.Lock()
	calls := append([]quotaCall(nil), fs.quotaCalls...)
	fs.mu.Unlock()
	if len(calls) != 1 || calls[0] != (quotaCall{engine: "claude"}) {
		t.Fatalf("quota calls = %+v, want this machine's claude", calls)
	}

	tt.Frame()
	if !tt.HasText("额度") || !tt.HasText("32% 已用") || !tt.HasText("Max plan") {
		t.Fatalf("quota tip is not drawn: %v", tt.Texts())
	}

	fs.mu.Lock()
	defer fs.mu.Unlock()
	for _, event := range fs.events["m:a"] {
		if event.Text == "/usage" {
			t.Fatal("/usage was sent to the agent")
		}
	}
}

// TestSlashTabCompletesWithoutRunning: Tab fills in the command name; Enter is
// what runs it, so a side-effecting command is never one keystroke away from a
// completion.
func TestSlashTabCompletesWithoutRunning(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.engines = []source.EngineInfo{{ID: "claude", Name: "Claude Code", Skills: testSkills()}}
	app.enginesLoaded, app.enginesProbed = true, true

	tt := ui.NewTester(app.View, 1200, 800)
	tt.Frame()
	focusComposer(t, app, tt)
	tt.Type("/comp")
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	if app.draft != "/compact " {
		t.Fatalf("draft after Tab = %q, want /compact ", app.draft)
	}
	fs.mu.Lock()
	compacts := len(fs.compacts)
	fs.mu.Unlock()
	if compacts != 0 {
		t.Fatal("Tab ran /compact instead of completing it")
	}

	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	app.watching.Wait()
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.compacts) != 1 || fs.compacts[0] != "m:a" {
		t.Fatalf("compacted = %v, want m:a after Enter", fs.compacts)
	}
}

func TestSlashModelAndEffortTakeArguments(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.engines = []source.EngineInfo{{
		ID: "claude", Name: "Claude Code",
		Models:  []string{"claude-opus-5.5", "claude-sonnet-5"},
		Efforts: []string{"low", "medium", "high", "max"},
	}}

	app.slashModel("sonnet")
	if app.modelChoice != "claude-sonnet-5" {
		t.Fatalf("model = %q, want claude-sonnet-5", app.modelChoice)
	}
	if app.receipt != "模型：claude-sonnet-5" {
		t.Fatalf("receipt = %q", app.receipt)
	}
	app.slashModel("no-such-model")
	if app.modelChoice != "claude-sonnet-5" || !strings.HasPrefix(app.receipt, "没有匹配的模型") {
		t.Fatalf("unknown model changed the choice: %q, %q", app.modelChoice, app.receipt)
	}

	app.slashEffort("高")
	if app.effortChoice != "high" {
		t.Fatalf("effort = %q, want high", app.effortChoice)
	}
	if app.receipt != "推理强度：高" {
		t.Fatalf("receipt = %q", app.receipt)
	}
	app.slashEffort("没有这个")
	if app.effortChoice != "high" || !strings.HasPrefix(app.receipt, "没有匹配的推理强度") {
		t.Fatalf("unknown effort changed the choice: %q, %q", app.effortChoice, app.receipt)
	}

	// Without an argument the command opens the same picker the chip does.
	app.slashModel("")
	if app.pickOpen != "model" {
		t.Fatalf("picker = %q, want model", app.pickOpen)
	}
	app.slashEffort("")
	if app.pickOpen != "effort" {
		t.Fatalf("picker = %q, want effort", app.pickOpen)
	}
}

// TestWatchCommandPicksTheSessionToFollow: /watch asks which session to keep
// in 关注, listing this conversation's directory before the others; the words
// after the command narrow the list.
func TestWatchCommandPicksTheSessionToFollow(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)

	tt := ui.NewTester(app.View, 1200, 800)
	tt.Frame()
	focusComposer(t, app, tt)
	tt.Type("/watch")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()

	if app.pickOpen != "watch" {
		t.Fatalf("picker = %q, want watch", app.pickOpen)
	}
	if !tt.HasText("同目录 · oneAgent") || !tt.HasText("其他目录") {
		t.Fatalf("picker does not group sessions by directory: %v", tt.Texts())
	}
	if !tt.HasText("当前会话") || !tt.HasText("Pagination test") {
		t.Fatalf("picker does not list the sessions: %v", tt.Texts())
	}

	// Searching leaves one row, so Enter follows the session it names rather
	// than whatever the list happened to start on.
	tt.Type("Pagination")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()

	waitUntil(t, app, "the chosen session", func() bool {
		fs.mu.Lock()
		defer fs.mu.Unlock()
		return len(fs.followed) == 1 && fs.followed[0] == "c:codex:n2"
	})
	if app.receipt != "已关注：Pagination test" {
		t.Fatalf("receipt = %q", app.receipt)
	}
	if app.pickOpen != "" {
		t.Fatalf("picker stayed open: %q", app.pickOpen)
	}
}

// TestWatchCommandFiltersAsItOpens: words written after /watch are the
// picker's search, so "/watch 计价" starts on the matching rows.
func TestWatchCommandFiltersAsItOpens(t *testing.T) {
	app := New(newFakeSource(t))
	app.slashWatch("Pagination")
	if app.pickOpen != "watch" || app.pickQuery != "Pagination" {
		t.Fatalf("picker = %q, %q", app.pickOpen, app.pickQuery)
	}
	rows := pickOptions(pickSections(app.watchSpec(), app.pickQuery))
	if len(rows) != 1 || rows[0].value != "c:codex:n2" {
		t.Fatalf("filtered rows = %+v", rows)
	}
}

func TestCompactCommandUsesTheAgentCLI(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)

	app.compactConversation("")
	app.watching.Wait()

	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.compacts) != 1 || fs.compacts[0] != "m:a" {
		t.Fatalf("compacted = %v, want m:a", fs.compacts)
	}
	if app.receipt != "已开始压缩上下文" {
		t.Fatalf("receipt = %q", app.receipt)
	}
}

// TestCompactCommandCarriesInstructionsWhereSupported: Claude accepts a
// compaction instruction and receives it; Codex has no such channel, so the
// words are refused instead of quietly dropped.
func TestCompactCommandCarriesInstructionsWhereSupported(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)

	app.compactConversation("保留计价讨论")
	app.watching.Wait()

	fs.mu.Lock()
	if len(fs.compacts) != 1 || fs.compactNotes[0] != "保留计价讨论" {
		t.Fatalf("compacted = %v, notes = %v", fs.compacts, fs.compactNotes)
	}
	fs.mu.Unlock()

	app.openSession("c:codex:n1")
	app.compactConversation("保留计价讨论")
	app.watching.Wait()

	if !strings.HasPrefix(app.receipt, "当前 agent 不支持自定义压缩提示词") {
		t.Fatalf("receipt = %q", app.receipt)
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.compacts) != 1 {
		t.Fatalf("codex was compacted with instructions: %v", fs.compacts)
	}
}

// TestWindowCommandsOnlyRunAsTheFirstWord: a window command written after
// other words is a message for the agent, not an action on the window. The
// menu does not offer those commands there either.
func TestWindowCommandsOnlyRunAsTheFirstWord(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	commands := app.conversationSlashCommands()

	if _, _, ok := slashCommandAt(commands, "先看下 /usage"); ok {
		t.Fatal("a trailing /usage was read as a window command")
	}
	if _, matches, typing := slashMatches(slashItems(commands, testSkills()), "先看下 /us"); typing && len(matches) > 0 {
		t.Fatalf("mid-sentence window commands were offered: %v", itemNames(matches))
	}

	tt := ui.NewTester(app.View, 1200, 800)
	tt.Frame()
	focusComposer(t, app, tt)
	tt.Type("先看下 /usage")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	app.watching.Wait()

	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.quotaCalls) != 0 {
		t.Fatal("mid-sentence /usage ran in the window")
	}
	events := fs.events["m:a"]
	if len(events) == 0 || events[len(events)-2].Text != "先看下 /usage" {
		t.Fatalf("the message was not sent as text: %+v", events)
	}
}

// TestHoistSkillMovesTheChosenSkillToTheStart: the CLI only runs a skill
// command at the start of a message, so a skill picked mid-sentence is moved
// there and the sentence follows it.
func TestHoistSkillMovesTheChosenSkillToTheStart(t *testing.T) {
	skills := testSkills()
	for draft, want := range map[string]string{
		"帮我 /commit":        "/commit 帮我",
		"/commit 帮我":        "/commit 帮我",
		"先 /review main 再看": "/review 先 main 再看",
		"/unknown 帮我":       "/unknown 帮我",
		"没有命令":              "没有命令",
	} {
		if got := hoistSkill(draft, skills); got != want {
			t.Fatalf("hoist(%q) = %q, want %q", draft, got, want)
		}
	}
}

// TestSlashMenuOpensAfterMessageText: "/" is a command wherever it is typed,
// not only at the start of an empty composer. Choosing the skill mid-sentence
// keeps the sentence, and sending puts the skill first for the CLI.
func TestSlashMenuOpensAfterMessageText(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.engines = []source.EngineInfo{{ID: "claude", Name: "Claude Code", Skills: testSkills()}}
	app.enginesLoaded, app.enginesProbed = true, true

	tt := ui.NewTester(app.View, 1200, 800)
	tt.Frame()
	focusComposer(t, app, tt)
	tt.Type("看看 /comm")
	tt.Frame()
	if app.draft != "看看 /comm" {
		t.Fatalf("draft = %q", app.draft)
	}
	if !tt.HasText("/commit") {
		t.Fatalf("menu does not open after message text: %v", tt.Texts())
	}
	tt.Key(0, ui.KeyEnter)
	if app.draft != "看看 /commit " {
		t.Fatalf("draft after choosing = %q, want the text kept", app.draft)
	}
	tt.Frame()
	tt.Type("这个改动")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	app.watching.Wait()

	fs.mu.Lock()
	defer fs.mu.Unlock()
	events := fs.events["m:a"]
	if len(events) == 0 {
		t.Fatal("nothing was sent")
	}
	last := events[len(events)-2].Text
	if last != "/commit 看看 这个改动" {
		t.Fatalf("sent = %q, want the skill first", last)
	}
}

// TestSlashMenuSeparatesCommandsFromSkills: the menu is two sections, so the
// window's own commands are never mistaken for skills of the same agent.
func TestSlashMenuSeparatesCommandsFromSkills(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.engines = []source.EngineInfo{{ID: "claude", Name: "Claude Code", Skills: testSkills()}}
	app.enginesLoaded, app.enginesProbed = true, true
	app.openNewChat("/repo/oneAgent")

	tt := ui.NewTester(app.View, 1100, 800)
	tt.Frame()
	tt.Type("/")
	tt.Frame()

	commands, ok := tt.Find("指令")
	if !ok {
		t.Fatalf("menu has no 指令 section: %v", tt.Texts())
	}
	skills, ok := tt.Find("技能")
	if !ok {
		t.Fatalf("menu has no 技能 section: %v", tt.Texts())
	}
	if commands.Y >= skills.Y {
		t.Fatalf("指令 at y=%v is not above 技能 at y=%v", commands.Y, skills.Y)
	}
	for _, name := range []string{"/model", "/commit"} {
		if !tt.HasText(name) {
			t.Fatalf("menu is missing %s: %v", name, tt.Texts())
		}
	}
}

func TestNewCommandStartsASession(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.engines = []source.EngineInfo{{ID: "claude", Name: "Claude Code"}}
	app.enginesLoaded, app.enginesProbed = true, true

	app.newConversation("修一下计价", false)
	app.watching.Wait()

	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.newReqs) != 1 {
		t.Fatalf("new session requests = %d, want 1", len(fs.newReqs))
	}
	req := fs.newReqs[0]
	if req.Text != "修一下计价" || req.Engine != "claude" || req.Dir != "/repo/oneAgent" {
		t.Fatalf("started %+v, want the current agent and directory", req)
	}
	if len(fs.followed) != 0 {
		t.Fatalf("/new followed the session: %v", fs.followed)
	}
}

func TestNewAndWatchFollowsWhatItStarts(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.engines = []source.EngineInfo{{ID: "claude", Name: "Claude Code"}}
	app.enginesLoaded, app.enginesProbed = true, true

	app.newConversation("修一下计价", true)
	app.watching.Wait()

	waitUntil(t, app, "the new session to be followed", func() bool {
		fs.mu.Lock()
		defer fs.mu.Unlock()
		return len(fs.followed) == 1 && fs.followed[0] == "m:new"
	})
}

// TestNewAndWatchOnARemoteMachineWaitsForItsCatalog: a remote machine's CLIs
// arrive after the window opens. The prompt must start the turn when they do,
// on the same machine, agent, model and effort, instead of being left in a
// window that still looks new.
func TestNewAndWatchOnARemoteMachineWaitsForItsCatalog(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.detail = &model.Detail{Session: model.Session{
		Key: "r:linuxbox:claude:n1", Engine: "claude", CWD: "/repo/docs",
		Machine: "linuxbox", Remote: true, Model: "claude-sonnet-5", Effort: "high",
	}}
	app.modelChoice, app.effortChoice = "claude-sonnet-5", "high"

	app.newConversation("修一下计价", true)
	// The window starts the turn once the catalog arrives; waiting for the
	// follow also waits for the request, without the remote watch's 15s tick.
	waitUntil(t, app, "the remote session to start", func() bool {
		fs.mu.Lock()
		defer fs.mu.Unlock()
		return len(fs.newReqs) == 1 && len(fs.followed) == 1
	})

	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.newReqs) != 1 {
		t.Fatalf("remote /new-and-watch started %d sessions, want 1", len(fs.newReqs))
	}
	req := fs.newReqs[0]
	if req.Text != "修一下计价" || req.Engine != "claude" || req.Dir != "/repo/docs" ||
		req.Machine != "linuxbox" || req.Model != "claude-sonnet-5" || req.Effort != "high" {
		t.Fatalf("started %+v, want the same machine, agent, model and effort", req)
	}
	if len(fs.followed) != 1 || fs.followed[0] != "r:linuxbox:claude:new" {
		t.Fatalf("followed = %v, want the new session", fs.followed)
	}
	if app.newChat != nil {
		t.Fatal("the new-conversation window is still open after the turn started")
	}
}

// TestNewAndWatchWaitsForTheLocalCatalog: the same wait applies to this
// machine when its first probe is still running, so a slow daemon does not
// turn /new's prompt into a blank window.
func TestNewAndWatchWaitsForTheLocalCatalog(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.detail = &model.Detail{Session: model.Session{
		Key: "m:a", Engine: "claude", CWD: "/repo/oneAgent",
	}}

	app.newConversation("修一下计价", false)
	waitUntil(t, app, "the first catalog to start the turn", func() bool {
		fs.mu.Lock()
		defer fs.mu.Unlock()
		return len(fs.newReqs) == 1
	})

	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.newReqs) != 1 {
		t.Fatalf("/new started %d sessions, want 1", len(fs.newReqs))
	}
	if req := fs.newReqs[0]; req.Text != "修一下计价" || req.Engine != "claude" || req.Dir != "/repo/oneAgent" {
		t.Fatalf("started %+v, want the current agent and directory", req)
	}
}

func TestNewCommandWithoutTextOpensTheWindow(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.engines = []source.EngineInfo{{ID: "claude", Name: "Claude Code"}}
	app.enginesLoaded, app.enginesProbed = true, true

	app.newConversation("", true)
	app.watching.Wait()

	if app.newChat == nil {
		t.Fatal("/new without text did not open the new-conversation window")
	}
	if app.newChat.Draft != "" || !app.newChat.follow {
		t.Fatalf("window = %+v", app.newChat)
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.newReqs) != 0 {
		t.Fatalf("window started %d sessions, want 0", len(fs.newReqs))
	}
}

// TestNewChatModelCommandAppliesToTheWindow: a command typed with an argument
// runs on Enter after the menu has closed, without creating the session.
func TestNewChatModelCommandAppliesToTheWindow(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.engines = []source.EngineInfo{{
		ID: "claude", Name: "Claude Code",
		Models:  []string{"claude-opus-5.5", "claude-sonnet-5"},
		Efforts: []string{"low", "medium", "high", "max"},
	}}
	app.enginesLoaded, app.enginesProbed = true, true
	app.openNewChat("/repo/oneAgent")

	tt := ui.NewTester(app.View, 1100, 800)
	tt.Frame()
	tt.Type("/model sonnet")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	app.watching.Wait()

	if app.newChat == nil {
		t.Fatal("the window closed on a command")
	}
	if app.newChat.Draft != "" {
		t.Fatalf("draft after running /model = %q, want empty", app.newChat.Draft)
	}
	if app.newChat.Model != "claude-sonnet-5" {
		t.Fatalf("model = %q, want claude-sonnet-5", app.newChat.Model)
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if len(fs.newReqs) != 0 {
		t.Fatalf("/model started %d sessions, want 0", len(fs.newReqs))
	}
}

func TestReviewErrorStaysInItsComposer(t *testing.T) {
	fs := &fakeReviewSource{fakeSource: newFakeSource(t), actions: make(chan daemonapi.ReviewAction, 8), startErr: errors.New("目录已变更")}
	app := New(fs)
	tt := ui.NewTester(app.View, 1200, 800)
	focusComposer(t, app, tt)
	app.uiErr = "保存通知设置失败"
	app.send("/review claude")
	if app.sendErr != fs.startErr.Error() || app.uiErr != "保存通知设置失败" {
		t.Errorf("composer=%q sidebar=%q", app.sendErr, app.uiErr)
	}
	fs.startErr = nil
	app.send("/review claude")
	if fs.last.Engine != "claude" || app.sendErr != "" || app.uiErr != "保存通知设置失败" {
		t.Errorf("retry composer=%q sidebar=%q", app.sendErr, app.uiErr)
	}
	fs.startErr = errors.New("other")
	app.send("/review claude")
	app.openSession(fs.rows[1].Key)
	if app.sendErr != "" || app.uiErr != "保存通知设置失败" {
		t.Errorf("switch composer=%q sidebar=%q", app.sendErr, app.uiErr)
	}
}

func TestSidebarResultClearsOnlyItsOwnFailure(t *testing.T) {
	app := New(newFakeSource(t))
	app.sidebarResult("保存通知设置", errors.New("unavailable"))
	app.sidebarResult("保存外观", nil)
	app.beginWorkspaceCreate("/workspace")
	app.beginWorkspaceRename("workspace")
	app.beginSessionRename(&app.detail.Session)
	if app.uiErr == "" {
		t.Fatal("unrelated success hid the notification error")
	}
	app.setNotificationsEnabled(true)
	if app.uiErr != "" {
		t.Fatal(app.uiErr)
	}
}
