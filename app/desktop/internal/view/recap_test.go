package view

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/egoist/mygo/ui"
)

type recapPagedSource struct {
	*fakeSource
	latest, older source.SummaryWindow
}

func (s *recapPagedSource) ReadSummary(_ context.Context, _ string, before int64, _ int, _ bool) (source.SummaryWindow, error) {
	if before == 0 {
		return s.latest, nil
	}
	if before == s.latest.Previous {
		return s.older, nil
	}
	return source.SummaryWindow{}, fmt.Errorf("unexpected cursor %d", before)
}

func (s *recapPagedSource) ReadTurn(context.Context, string, string) (*turnview.Turn, error) {
	return nil, fmt.Errorf("unexpected full turn read")
}

func TestRecapJumpReadsEarlierSummariesInTheSameSession(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.Local)
	old := now.Add(-48 * time.Hour)
	fs := &recapPagedSource{
		fakeSource: &fakeSource{rows: []model.Session{{Key: "m:long", CWD: "/repo/long", Updated: now}}},
		latest:     source.SummaryWindow{HasEarlier: true, Previous: 42},
		older:      source.SummaryWindow{Turns: []turnview.TurnView{{ID: "older", User: "older question", Started: old}}},
	}
	for i := range recapPage {
		fs.latest.Turns = append(fs.latest.Turns, turnview.TurnView{ID: fmt.Sprint(i), User: "recent question", Started: now.Add(-time.Duration(i) * time.Minute)})
	}
	app := New(fs)
	app.openRecap()
	app.watching.Wait()
	if got := len(app.recap.entries); got != recapPage || app.recap.exhausted {
		t.Fatalf("first page: %d rows, exhausted=%v", got, app.recap.exhausted)
	}
	app.recapJump(old, old)
	app.watching.Wait()
	if got := len(app.recap.entries); got != recapPage+1 || app.recap.jumpPending || app.recap.entries[0].turnID != "older" {
		t.Fatalf("jump: %d rows, pending=%v, first=%+v", got, app.recap.jumpPending, app.recap.entries[0])
	}
}

// TestRecapReadsTurnsInTimeOrder: the review is every user message the
// stores hold, oldest at the top so the newest sits at the end the page opens
// on. A session's model, reply preview and token counts come with it.
func TestRecapReadsTurnsInTimeOrder(t *testing.T) {
	now := time.Now()
	fs := &fakeSource{events: map[string][]engine.Event{}}
	fs.rows = []model.Session{
		{Key: "m:new", Title: "new", Engine: "claude", Model: "claude-sonnet-5.5",
			CWD: "/repo/new", Updated: now},
		{Key: "m:old", Title: "old", Engine: "codex", Model: "gpt-6.1",
			CWD: "/repo/old", Updated: now.Add(-3 * time.Hour)},
	}
	fs.events["m:new"] = []engine.Event{
		{Time: now.Add(-10 * time.Minute), Turn: 1, TurnID: "n1", Type: engine.TypeUser, Text: "newer question"},
		{Time: now.Add(-9 * time.Minute), Turn: 1, TurnID: "n1", Type: engine.TypeAssistant, Text: "newer answer",
			UsageID: "u1", Usage: &engine.TokenUsage{Model: "claude-sonnet-5.5", Input: 1200, Output: 300}},
	}
	fs.events["m:old"] = []engine.Event{
		{Time: now.Add(-3 * time.Hour), Turn: 1, TurnID: "o1", Type: engine.TypeUser, Text: "older question"},
		{Time: now.Add(-3*time.Hour + time.Minute), Turn: 1, TurnID: "o1", Type: engine.TypeAssistant, Text: "older answer"},
	}

	app := New(fs)
	app.openRecap()
	app.watching.Wait()

	entries := app.recap.entries
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}
	if entries[0].user != "older question" || entries[1].user != "newer question" {
		t.Fatalf("order = %q then %q", entries[0].user, entries[1].user)
	}
	if entries[0].session.Key != "m:old" || entries[1].session.Key != "m:new" {
		t.Fatalf("sessions = %q then %q", entries[0].session.Key, entries[1].session.Key)
	}
	if entries[1].reply != "newer answer" {
		t.Fatalf("reply = %q", entries[1].reply)
	}
	if entries[1].cost.Input != 1200 || entries[1].cost.Output != 300 {
		t.Fatalf("cost = %+v", entries[1].cost)
	}
	if entries[1].model != "claude-sonnet-5.5" {
		t.Fatalf("model = %q", entries[1].model)
	}
}

// TestRecapPageOpensFromSidebar: the navigation row opens the review in the
// main pane, with the day heading and the reader's own words.
func TestRecapPageOpensFromSidebar(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.detail.Session.Title = "对齐测试会话"
	app.detail.Session.CWD, app.detail.Session.Workspace = "", ""
	tt := ui.NewTester(app.View, 1200, 900)
	tt.SetTitleBar(ui.TitleBar{Height: 30, Left: 76})
	tt.Frame()

	session, ok := tt.AccessByRole(ui.RoleHeading, "对齐测试会话")
	if !ok {
		t.Fatal("session title is missing")
	}
	if !tt.HasText("时间轴") {
		t.Fatalf("sidebar has no review row: %v", tt.Texts())
	}
	if err := tt.Click("时间轴"); err != nil {
		t.Fatalf("click review: %v", err)
	}
	app.watching.Wait()
	tt.Frame()

	if app.recap == nil {
		t.Fatal("review did not open")
	}
	timeline, ok := tt.AccessByRole(ui.RoleHeading, "时间轴")
	if !ok || timeline.Bounds.X != session.Bounds.X || timeline.Bounds.Y != session.Bounds.Y ||
		timeline.Bounds.H != session.Bounds.H {
		t.Fatalf("timeline title %+v does not align with session title %+v", timeline.Bounds, session.Bounds)
	}
	if !tt.HasText("按时间看你说过的每一句话") || !tt.HasText("修复长上下文计价") {
		t.Fatalf("review is not drawn: %v", tt.Texts())
	}
	if !tt.HasText("今天") {
		t.Fatalf("missing day heading: %v", tt.Texts())
	}
	if !tt.HasText("oneAgent") {
		t.Fatalf("missing project label: %v", tt.Texts())
	}
}

// TestRecapFiltersNarrowTheLine: the workspace and agent menus drop sessions
// before their transcripts are read, and the model menu drops turns, since a
// session can change models between turns.
func TestRecapFiltersNarrowTheLine(t *testing.T) {
	now := time.Now()
	fs := &fakeSource{events: map[string][]engine.Event{}}
	fs.rows = []model.Session{
		{Key: "m:a", Title: "a", Engine: "claude", Model: "claude-sonnet-5.5",
			CWD: "/repo/alpha", Workspace: "alpha", Updated: now},
		{Key: "m:b", Title: "b", Engine: "codex", Model: "gpt-6.1",
			CWD: "/repo/beta", Workspace: "beta", Updated: now.Add(-time.Hour)},
	}
	fs.events["m:a"] = []engine.Event{
		{Time: now.Add(-20 * time.Minute), Turn: 1, TurnID: "a1", Type: engine.TypeUser, Text: "alpha question"},
		{Time: now.Add(-19 * time.Minute), Turn: 1, TurnID: "a1", Type: engine.TypeAssistant, Text: "alpha answer",
			UsageID: "ua", Usage: &engine.TokenUsage{Model: "claude-sonnet-5.5", Input: 10, Output: 5}},
	}
	fs.events["m:b"] = []engine.Event{
		{Time: now.Add(-90 * time.Minute), Turn: 1, TurnID: "b1", Type: engine.TypeUser, Text: "beta question"},
		{Time: now.Add(-89 * time.Minute), Turn: 1, TurnID: "b1", Type: engine.TypeAssistant, Text: "beta answer",
			UsageID: "ub", Usage: &engine.TokenUsage{Model: "gpt-6.1", Input: 10, Output: 5}},
	}

	app := New(fs)
	app.openRecap()
	app.watching.Wait()
	if len(app.recap.entries) != 2 {
		t.Fatalf("unfiltered entries = %d, want 2", len(app.recap.entries))
	}
	if got := app.recap.workspaces; len(got) != 3 || got[0] != recapAllWorkspaces {
		t.Fatalf("workspace options = %v", got)
	}

	app.recap.workspace = "alpha"
	app.recapApplyFilters()
	app.watching.Wait()
	if len(app.recap.entries) != 1 || app.recap.entries[0].session.Key != "m:a" {
		t.Fatalf("workspace filter entries = %+v", app.recap.entries)
	}

	app.recap.workspace = recapAllWorkspaces
	app.recap.engine = "Codex"
	app.recapApplyFilters()
	app.watching.Wait()
	if len(app.recap.entries) != 1 || app.recap.entries[0].session.Key != "m:b" {
		t.Fatalf("agent filter entries = %+v", app.recap.entries)
	}

	app.recap.engine = recapAllEngines
	app.recap.model = "gpt-6.1"
	app.recapApplyFilters()
	app.watching.Wait()
	if len(app.recap.entries) != 1 || app.recap.entries[0].user != "beta question" {
		t.Fatalf("model filter entries = %+v", app.recap.entries)
	}

	app.recapClearFilters()
	app.watching.Wait()
	if len(app.recap.entries) != 2 {
		t.Fatalf("cleared entries = %d, want 2", len(app.recap.entries))
	}
}

func TestRecapFiltersDirectoriesWithinTheSelectedWorkspace(t *testing.T) {
	now := time.Now()
	fs := &fakeSource{events: map[string][]engine.Event{}}
	for i, dir := range []string{"/repo/alpha/src", "/repo/alpha/worktree/src", "/repo/beta/docs"} {
		key := fmt.Sprintf("m:%d", i)
		workspace := "alpha"
		if i == 2 {
			workspace = "beta"
		}
		fs.rows = append(fs.rows, model.Session{
			Key: key, Title: "title " + key, ProjectName: "project " + key, Engine: "claude", Model: "m",
			CWD: dir, Workspace: workspace, Updated: now.Add(-time.Duration(i) * time.Hour),
		})
		fs.events[key] = []engine.Event{
			{Time: now.Add(-time.Duration(i) * time.Hour), Turn: 1, TurnID: "t",
				Type: engine.TypeUser, Text: "question " + key},
			{Time: now.Add(-time.Duration(i)*time.Hour + time.Second), Turn: 1, TurnID: "t",
				Type: engine.TypeAssistant, Text: "answer " + key},
		}
	}
	app := New(fs)
	app.openRecap()
	app.watching.Wait()
	// The sidebar has workspace chips with the same names as the popup rows.
	tt := ui.NewTester(app.recapView, 900, 760)
	tt.Frame()

	if tt.HasText(recapAllDirs) {
		t.Fatal("directory menu shown before selecting a workspace")
	}
	if err := tt.Click(recapAllWorkspaces); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("alpha"); err != nil {
		t.Fatal(err)
	}
	app.watching.Wait()
	tt.Frame()

	if app.recap.workspace != "alpha" || len(app.recap.entries) != 2 || len(app.recap.dirs) != 3 {
		t.Fatalf("workspace = %q, entries = %d, dirs = %v", app.recap.workspace, len(app.recap.entries), app.recap.dirs)
	}
	if err := tt.Click(recapAllDirs); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click(recapDirLabel("/repo/alpha/worktree/src")); err != nil {
		t.Fatal(err)
	}
	app.watching.Wait()
	tt.Frame()
	if len(app.recap.entries) != 1 || app.recap.entries[0].session.Key != "m:1" {
		t.Fatalf("directory filter entries = %+v", app.recap.entries)
	}
	if err := tt.Click("alpha"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("beta"); err != nil {
		t.Fatal(err)
	}
	app.watching.Wait()
	tt.Frame()
	if app.recap.dir != recapAllDirs || len(app.recap.entries) != 1 || app.recap.entries[0].session.Key != "m:2" {
		t.Fatalf("directory after changing workspace = %q, entries = %+v", app.recap.dir, app.recap.entries)
	}
}

// TestRecapDayChipJumpsToThatMorning: 今天 and 昨天 move the line to the first
// entry of the day and mark the chip, leaving the rest of the line intact.
func TestRecapDayChipJumpsToThatMorning(t *testing.T) {
	now := time.Now()
	fs := &fakeSource{events: map[string][]engine.Event{}}
	for i := 0; i < 6; i++ {
		key := fmt.Sprintf("m:d%d", i)
		at := now.Add(-time.Duration(i) * 20 * time.Hour)
		fs.rows = append(fs.rows, model.Session{
			Key: key, Title: key, Engine: "claude", Model: "m", CWD: "/repo/" + key, Updated: at,
		})
		fs.events[key] = []engine.Event{
			{Time: at, Turn: 1, TurnID: "t", Type: engine.TypeUser, Text: "q" + strconv.Itoa(i)},
			{Time: at.Add(time.Second), Turn: 1, TurnID: "t", Type: engine.TypeAssistant, Text: "a"},
		}
	}

	app := New(fs)
	app.openRecap()
	app.watching.Wait()

	app.recapJumpDay(now, "today")
	app.watching.Wait()
	if app.recap.jumpPreset != "today" {
		t.Fatalf("preset = %q, want today", app.recap.jumpPreset)
	}
	if app.recap.jumpPending {
		t.Fatal("jump never settled")
	}
	if app.recap.list.FollowEnd {
		t.Fatal("a jump should stop following the newest")
	}
	row := app.recapJumpRow(app.recap.jumpTarget)
	if row < 0 {
		t.Fatal("jump found no row")
	}

	app.recapBackToLatest()
	if app.recap.jumpPreset != "" || !app.recap.list.FollowEnd {
		t.Fatalf("back to latest left preset=%q follow=%v",
			app.recap.jumpPreset, app.recap.list.FollowEnd)
	}
}

// TestRecapJumpReadsBackToItsTime: a jump to an old moment reads the pages
// above the ones shown until it reaches that moment, rather than filtering
// the line.
func TestRecapJumpReadsBackToItsTime(t *testing.T) {
	fs := &fakeSource{events: map[string][]engine.Event{}}
	base := time.Now().Add(-40 * time.Hour)
	var times []time.Time
	for i := 0; i < 30; i++ {
		key := fmt.Sprintf("m:s%d", i)
		at := base.Add(time.Duration(i) * time.Hour)
		times = append(times, at)
		fs.rows = append(fs.rows, model.Session{
			Key: key, Title: key, Engine: "claude", Model: "m", CWD: "/repo/" + key,
			Updated: at,
		})
		fs.events[key] = []engine.Event{
			{Time: at, Turn: 1, TurnID: "t1", Type: engine.TypeUser, Text: "q" + strconv.Itoa(i)},
			{Time: at.Add(time.Second), Turn: 1, TurnID: "t1", Type: engine.TypeAssistant, Text: "a" + strconv.Itoa(i)},
		}
	}

	app := New(fs)
	app.openRecap()
	app.watching.Wait()
	if got := len(app.recap.entries); got != recapPage {
		t.Fatalf("first page = %d entries, want %d", got, recapPage)
	}

	target := times[2]
	app.recapJump(target, target)
	app.watching.Wait()

	if app.recap.jumpPending {
		t.Fatal("jump never settled")
	}
	if got := len(app.recap.entries); got != 30 {
		t.Fatalf("entries after jump = %d, want 30", got)
	}
	row := app.recapJumpRow(target)
	if row < 0 || row >= len(recapRows(app.recap.entries, time.Now())) {
		t.Fatalf("jump row = %d", row)
	}
	rowItem := recapRows(app.recap.entries, time.Now())[row]
	if rowItem.entry == nil || !rowItem.entry.started.Equal(target) {
		t.Fatalf("jump landed on %+v, want %v", rowItem, target)
	}
}

// TestRecapDayHeaderCountsItsEntries: each day says how many entries it
// holds, so the line can be judged before it is read.
func TestRecapDayHeaderCountsItsEntries(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.Local)
	yesterday := time.Date(2026, 12, 5, 0, 0, 0, 0, time.Local)
	entries := []*recapEntry{
		{key: "a", started: yesterday.Add(9 * time.Hour)},
		{key: "b", started: yesterday.Add(15 * time.Hour)},
		{key: "c", started: now.Add(-2 * time.Hour)},
	}
	rows := recapRows(entries, now)
	if rows[0].header == "" || rows[0].count != 2 {
		t.Fatalf("first day = %+v, want 2 entries", rows[0])
	}
	if rows[3].header == "" || rows[3].count != 1 {
		t.Fatalf("second day = %+v, want 1 entry", rows[3])
	}
}

// TestRecapReplyPreviewReadsLikeProse: the folded reply drops the Markdown a
// model writes, so the preview reads as text rather than source.
func TestRecapReplyPreviewReadsLikeProse(t *testing.T) {
	got := recapReplyPreview("## 结果\n\n- 长上下文按档计价\n- `测试`通过\n见 [文档](https://example.com)。")
	want := "结果 长上下文按档计价 测试通过 见 文档。"
	if got != want {
		t.Fatalf("preview = %q, want %q", got, want)
	}
}

// TestRecapExpandedShowsWholeTurn: opening an entry reads the turn's blocks
// and shows the whole reply, not only the summary's preview.
func TestRecapExpandedShowsWholeTurn(t *testing.T) {
	fs := newFakeSource(t)
	app := New(fs)
	app.openRecap()
	app.watching.Wait()

	if len(app.recap.entries) == 0 {
		t.Fatal("no entries to open")
	}
	entry := app.recap.entries[0]
	app.toggleRecapEntry(entry)
	app.watching.Wait()

	if app.recap.full[entry.key] == nil {
		t.Fatalf("full turn not read: %v", app.recap.turnErr)
	}
	_, output := recapTurnTexts(entry.session.Engine, app.recap.full[entry.key])
	if output == "" || !strings.Contains(output, "长上下文按档计价") || !strings.Contains(output, "测试通过") {
		t.Fatalf("full output = %q", output)
	}
	if !app.recap.expanded[entry.key] {
		t.Fatal("entry did not stay open")
	}

	tt := ui.NewTester(app.View, 1200, 900)
	tt.Frame()
	if !tt.HasText("完整输入") || !tt.HasText("完整输出") {
		t.Fatalf("expanded card is not drawn: %v", tt.Texts())
	}
	if tt.HasText("正在读取完整输出…") {
		t.Fatal("the card still says the full output is loading")
	}
}

func TestRecapEnterConversationWithOtherVisibleCards(t *testing.T) {
	fs := newFakeSource(t)
	now := time.Now()
	fs.events["c:codex:n1"] = []engine.Event{
		{Type: engine.TypeUser, Text: "another timeline card", TurnID: "later", Time: now},
		{Type: engine.TypeAssistant, Text: "done", TurnID: "later", Time: now.Add(time.Second)},
	}
	app := New(fs)
	app.openRecap()
	app.watching.Wait()
	entry := app.recap.entries[0]
	if len(app.recap.entries) < 2 {
		t.Fatal("the list needs multiple visible cards")
	}
	app.toggleRecapEntry(entry)
	app.watching.Wait()
	tester := ui.NewTester(app.View, 1200, 1100)
	tester.Frame()
	if err := tester.Click("进入对话 →"); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	if app.recap != nil || app.selected != entry.session.Key || app.detail == nil {
		t.Fatalf("timeline did not open the conversation: selection=%q", app.selected)
	}
	if app.completions.target.Session != "" {
		t.Fatal("conversation did not locate its target turn")
	}
}
