package view

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/AllenXu93/oneAgent/pkg/turnreview"
	"github.com/egoist/mygo/ui"
)

func TestToolboxNavigation(t *testing.T) {
	src := &resultTestSource{fakeSource: newFakeSource(t)}
	src.summary = &turnreview.Summary{Version: "v1", Status: turnreview.StatusReady, FileCount: 2, Added: 28, Deleted: 7}
	s := src.rows[0]
	s.CWD, s.Engine, s.Status, s.Active, s.Remote = t.TempDir(), "claude", "completed", false, false
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	for _, dir := range []string{s.CWD, os.Getenv("CLAUDE_CONFIG_DIR")} {
		if err := os.WriteFile(filepath.Join(dir, "CLAUDE.md"), []byte("workspace instruction"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(s.CWD, "AGENTS.md"), []byte("# Project details"), 0600); err != nil {
		t.Fatal(err)
	}
	src.rows[0] = s
	src.events[s.Key] = []engine.Event{
		{Type: engine.TypeUser, TurnID: testResultTurn, Text: "修改文件", Time: time.Now()},
		{Type: engine.TypeAssistant, TurnID: testResultTurn, Text: "查看 [文件](CLAUDE.md)", Time: time.Now()},
		{Type: engine.TypeUsage, TurnID: testResultTurn, Kind: engine.ContextSnapshotKind, Input: []byte(`{"tokens":20000,"window":100000,"servers":[{"name":"test-mcp-service","status":"connected"}]}`), Time: time.Now()},
	}
	a := New(src)
	a.openSession(s.Key)
	tt := ui.NewTester(a.View, 1200, 850)
	tt.Frame()
	preloaded := a.toolbox.local
	if a.toolbox.open || preloaded == nil || len(preloaded.rules) < 3 {
		t.Fatal("environment was not prepared on session entry")
	}
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("%v %q", err, tt.Texts())
		}
		tt.Frame()
	}
	check := func(label string) {
		t.Helper()
		if !tt.HasText(label) {
			t.Fatalf("missing %s %q", label, tt.Texts())
		}
	}
	click("会话工具箱")
	check("20% 已用")
	if tt.HasText("分类按可见文本估算") {
		t.Fatal("unexpected context footer")
	}
	click("对话消息")
	check("用户消息")
	click("工具箱 · 环境")
	if a.toolbox.local != preloaded {
		t.Fatal("switching tabs reloaded the workspace")
	}
	click("收起工具箱")
	click("会话工具箱")
	if a.toolbox.local != preloaded {
		t.Fatal("reopening the toolbox reloaded the workspace")
	}
	click("刷新环境")
	if a.toolbox.local == preloaded {
		t.Fatal("manual environment refresh did not run")
	}
	click("会话信息")
	click("Connector")

	check("test-mcp-service")
	if !a.toolbox.expanded[boxEnvironment]["会话信息"] || !a.toolbox.expanded[boxEnvironment]["Connector"] || a.toolbox.dialog {
		t.Fatal("connector did not expand inline")
	}
	click("Connector")
	if !a.toolbox.expanded[boxEnvironment]["会话信息"] || tt.HasText("test-mcp-service") {
		t.Fatal("closing a connector changed another section")
	}
	click("指令")
	check("项目指令")
	check("全局指令")
	check("AGENTS.md")
	check("CLAUDE.md")
	click("AGENTS.md")
	check("Project details")
	if tt.HasText("# Project details") {
		t.Fatal("raw Markdown heading")
	}
	click("全局指令")
	if a.toolbox.viewer.scope != 1 || tt.HasText("Project details") {
		t.Fatal("scope did not switch")
	}
	click("项目指令")
	check("Project details")
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if a.toolbox.dialog || !a.toolbox.open {
		t.Fatal("expected escape to dismiss just the dialog")
	}
	click("工具箱 · 上下文")
	check("用户消息")
	click("工具箱 · 文件")
	check("改动文件 · 2 个文件")
	check("+28")
	check("−7")

	check("会话文件 · 1")
	click("改动文件")
	if tt.HasText("app.go") || !tt.HasText("CLAUDE.md") {
		t.Fatal("collapsing changes affected session files")
	}
	click("会话文件")
	if tt.HasText("CLAUDE.md") {
		t.Fatal("session file did not collapse")
	}
	click("改动文件")
	if tt.HasText("CLAUDE.md") || !tt.HasText("app.go") {
		t.Fatal("file sections not independent")
	}
	click("会话文件")
	click("app.go")
	if !a.toolbox.open || a.results.panel == nil || a.results.panel.patch == nil {
		t.Fatalf("diff not opened %q", tt.Texts())
	}
	click("展开或收起改动列表")
	if !a.toolbox.open || a.toolbox.preview == a.results.panel || !a.results.panel.listCollapsed {
		t.Fatal("right pane disturbed toolbox")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if !a.toolbox.open || a.results.panel != nil || a.toolbox.tab != boxFiles {
		t.Fatalf("files tab not restored %q", tt.Texts())
	}
	click("会话文件 · " + filepath.Join(s.CWD, "CLAUDE.md"))
	if !a.toolbox.open || a.filePane == nil || a.filePane.preview == nil || !a.filePane.listCollapsed || a.filePane.dir != nil {
		t.Fatal("file did not open")
	}
	click("关闭预览")
	click("工具箱 · 上下文")
	a.draft = "已有草稿"
	tt.Frame()
	click("填入 /compact，发送后执行")
	if a.draft != "已有草稿" || !a.toolbox.open {
		t.Fatal("lost draft")
	}
	a.draft = ""
	tt.Frame()
	click("填入 /compact，发送后执行")
	if a.draft != "/compact " || a.toolbox.open {
		t.Fatalf("compact prefill %q", a.draft)
	}
	click("会话工具箱")
	click("会话工具箱")
	if a.toolbox.open {
		t.Fatal("anchor did not dismiss popover")
	}
	click("会话工具箱")
	tt.ClickAt(470, 320)
	tt.Frame()
	if a.toolbox.open {
		t.Fatal("outside click did not dismiss popover")
	}
	click("会话工具箱")
	click("收起工具箱")
	if a.toolbox.open {
		t.Fatal("popover still open")
	}
}

func TestToolboxEnvironment(t *testing.T) {
	g := parseToolboxStatus("# branch.head feature\n# branch.upstream origin/feature\n# branch.ab +4 -2\n1 M. x\n1 .M y\n2 RM z\n? new\n")
	if g.branch != "feature" || g.upstream != "origin/feature" || g.sync != "领先 4 · 落后 2" || g.changed != 4 || g.staged != 2 || g.unstaged != 3 {
		t.Fatalf("unexpected Git status %+v", g)
	}
	s := model.Session{Remote: true, Engine: "codex", CWD: t.TempDir()}
	t.Setenv("CODEX_HOME", s.CWD)
	if err := os.WriteFile(filepath.Join(s.CWD, "AGENTS.md"), []byte("local"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.CWD, "MEMORY.md"), []byte("local"), 0600); err != nil {
		t.Fatal(err)
	}
	if info := inspectToolbox(context.Background(), s); len(info.rules)+len(info.memory) != 0 {
		t.Fatal("remote workspace read local documents")
	}
	s.Remote = false
	if info := inspectToolbox(context.Background(), s); len(info.rules) == 0 || len(info.memory) != 1 {
		t.Fatal("missing documents")
	}
}

func TestToolboxContextEstimate(t *testing.T) {
	now := time.Now()
	d := &model.Detail{Context: engine.ContextSnapshot{Tokens: 200}, ContextAt: now, Turns: []*model.Turn{{Blocks: []*model.Block{
		{Kind: model.BlockUser, Text: "before"},
		{Kind: model.BlockCompact},
		{Kind: model.BlockUser, Text: "中文abcd"},
		{Kind: model.BlockTool, Tool: &model.Tool{Name: "mcp__docs__search", Input: "abcd", Output: "结果"}},
		{Kind: model.BlockAssistant, Text: "streaming", Streaming: true},
		{Kind: model.BlockUser, Text: "future", Time: now.Add(time.Second)},
	}}}}
	groups, tools := estimateInventory(d, engine.ContextInventory{}, d.Context.Tokens, d.ContextAt)
	if len(groups) != 3 || groups[0].tokens != 3 || groups[1].tokens != 3 || groups[2].tokens != 194 || len(tools) != 1 {
		t.Fatalf("groups %+v tools %v", groups, tools)
	}
}

type toolboxRulesSource struct {
	*fakeSource
	request daemonapi.WorkspaceRulesAction
}

func (s *toolboxRulesSource) WorkspaceRules(_ context.Context, action daemonapi.WorkspaceRulesAction) (handoff.WorkspaceRulesVersion, error) {
	s.request = action
	return handoff.WorkspaceRulesVersion{WorkspaceRules: handoff.WorkspaceRules{Shared: "shared", CLI: map[string]string{"codex": "codex only", "claude": "other"}}}, nil
}

func TestToolboxWorkspaceRulesPreview(t *testing.T) {
	src := &toolboxRulesSource{fakeSource: newFakeSource(t)}
	a := New(src)
	a.toolbox.loadLocal(a, model.Session{Remote: true, Engine: "codex", WorkspaceGroupID: "team"})
	if r := src.request; r.PreviewID != "team" || r.ID != "" || r.Save != nil {
		t.Fatalf("expected read only request %+v", r)
	}
	if d := a.toolbox.local; d == nil || len(d.rules) != 1 || d.rules[0].text != "shared\n\ncodex only" {
		t.Fatalf("wrong workspace instructions %+v", d)
	}
}

func TestToolboxSymlinkedWorkspace(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	root := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	if err := exec.Command("git", "-C", root, "init", "-q").Run(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("project rules"), 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "workspace")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	s := model.Session{Engine: "codex", CWD: alias}
	d := inspectToolbox(context.Background(), s)
	if len(d.rules) != 1 || d.rules[0].text != "project rules" || d.git.branch == "" {
		t.Fatalf("symlinked workspace %+v", d)
	}
}

func TestToolboxDirectoryAndCleanTurn(t *testing.T) {
	src := &resultTestSource{fakeSource: newFakeSource(t), summary: &turnreview.Summary{Status: turnreview.StatusReady, Version: "v1"}}
	s := src.rows[0]
	s.CWD, s.Engine, s.Status, s.Active, s.Remote = t.TempDir(), "codex", "completed", false, false
	t.Setenv("CODEX_HOME", t.TempDir())
	src.rows[0] = s
	src.events[s.Key] = []engine.Event{{Type: engine.TypeUser, TurnID: testResultTurn, Text: "hello", Time: time.Now()}}
	a := New(src)
	a.openSession(s.Key)
	w := ui.NewTester(a.View, 1120, 760)
	w.Frame()
	click := func(label string) {
		t.Helper()
		if err := w.Click(label); err != nil {
			t.Fatalf("%v %q", err, w.Texts())
		}
		w.Frame()
	}
	click("会话工具箱")
	click("工具箱 · 文件")
	if w.HasText("本轮改动") || w.HasText("暂无可查看的改动") {
		t.Fatal("empty change block")
	}
	click("工具箱 · 环境")
	click("路径")
	if !a.toolbox.open || a.filePane != nil {
		t.Fatal("copy opened the file panel")
	}
	click("展开工作目录")
	if a.toolbox.open || a.filePane == nil || a.filePane.dir == nil || a.filePane.dir.path != s.CWD || a.filePane.listCollapsed || a.fileSplit != fileSplitDefault || a.fileSplit <= 50 {
		t.Fatalf("path action failed %+v", a.filePane)
	}
	clickAccess(t, w, "展开或收起文件栏")
	if a.filePane != nil {
		t.Fatal("header did not close directory")
	}
}

func TestToolboxHistoricalContextWithoutDaemonSnapshot(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CODEX_HOME", root)
	dir := filepath.Join(root, "sessions", "2026", "12", "16")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	rows := `{"type":"world_state","payload":{"full":true,"state":{"host_skills":{"entries":{"review":{"shown":true}},"usage":{"tokens":280}},"tools":{"mcp__docs":"search docs"}}}}
{"timestamp":"2026-12-16T12:00:00Z","type":"event_msg","payload":{"type":"token_count","info":{"model_context_window":100000,"last_token_usage":{"input_tokens":20000,"output_tokens":1000}}}}
`
	if err := os.WriteFile(filepath.Join(dir, "rollout-test.jsonl"), []byte(rows), 0600); err != nil {
		t.Fatal(err)
	}
	src := newFakeSource(t)
	s := src.rows[0]
	s.Engine, s.NativeID, s.Remote = "codex", "test", false
	src.rows[0] = s
	src.events[s.Key] = []engine.Event{{Type: engine.TypeUser, Text: "hello"}}
	a := New(src)
	a.openSession(s.Key)
	w := ui.NewTester(a.View, 1120, 760)
	w.Frame()
	if !w.HasText("21%") {
		t.Fatalf("missing context pill %q", w.Texts())
	}
	for _, label := range []string{"会话工具箱", "技能", "MCP 工具"} {
		if err := w.Click(label); err != nil {
			t.Fatal(err)
		}
		w.Frame()
		if label == "技能" && (!w.HasText("review") || !w.HasText("技能清单 · 实测")) {
			t.Fatal("skill list not visible")
		}
	}
	if !w.HasText("mcp__docs") || !w.HasText("review") {
		t.Fatal("MCP and skill details should both remain visible")
	}
	if err := w.Click("技能"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if w.HasText("review") || !w.HasText("mcp__docs") {
		t.Fatal("collapsing skills also changed MCP")
	}
}

func TestToolboxUnreportedWindow(t *testing.T) {
	src := newFakeSource(t)
	s := src.rows[0]
	s.Engine, s.NativeID, s.Remote = "agy", "local-test", false
	src.rows[0] = s
	src.events[s.Key] = []engine.Event{{Type: engine.TypeUser, Text: "hello"}, {Type: engine.TypeUsage, Usage: &engine.TokenUsage{Input: 2500, CacheRead: 90000, Output: 314}}}
	a := New(src)
	a.openSession(s.Key)
	w := ui.NewTester(a.View, 1120, 760)
	w.Frame()
	if err := w.Click("会话工具箱"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if !w.HasText("92814 tokens") || !w.HasText("最近一次调用") || !w.HasText("Antigravity 记录了用量，但未提供窗口上限，无法计算占用比例。") {
		t.Fatalf("missing usage or explanation: %q", w.Texts())
	}
}

func TestContextBudgetAndColors(t *testing.T) {
	inv := engine.ContextInventory{SkillTokens: 20, SkillMeasured: true, Text: engine.ContextText{User: 45, Output: 600, Arguments: 8}}
	groups, _ := estimateInventory(&model.Detail{}, inv, 100, time.Time{})
	var n int64
	for _, g := range groups {
		n += g.tokens
		if g.name == "技能" && g.tokens != 20 {
			t.Fatal("measured inventory was rescaled")
		}
		var parts int64
		for _, p := range g.parts {
			parts += p.tokens
		}
		if parts != g.tokens {
			t.Fatalf("breakdown does not match: %+v", g)
		}
	}
	if n != 100 || len(groups) != 3 {
		t.Fatalf("unexpected budget %+v", groups)
	}
	if contextUsageColor(.3) == contextUsageColor(.82) || contextUsageColor(.82) == contextUsageColor(.96) {
		t.Fatal("missing usage warning colors")
	}
}

func TestToolboxImportedWorktree(t *testing.T) {
	dir := t.TempDir()
	if err := exec.Command("git", "-C", dir, "init", "-q").Run(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "example.go"), []byte("package example\n"), 0600); err != nil {
		t.Fatal(err)
	}
	src := newFakeSource(t)
	s := src.rows[0]
	s.Engine, s.NativeID, s.Remote, s.CWD = "codex", "", false, dir
	s.Status, s.Active = "completed", false
	src.rows[0] = s
	src.events[s.Key] = []engine.Event{{Type: engine.TypeUser, Text: "hello"}}
	a := New(src)
	a.openSession(s.Key)
	w := ui.NewTester(a.View, 1200, 850)
	w.Frame()
	if p := a.toolbox.preview; p == nil || p.worktree == nil || len(p.files) != 1 || a.toolbox.open {
		t.Fatal("Git was not prefetched on entry")
	}
	first := a.toolbox.preview
	env := a.toolbox.local
	if env == nil || env.git.changed != 1 {
		t.Fatal("Git status was not prepared on entry")
	}
	a.detail.Session.Status, a.detail.Session.Active = "in_progress", true
	w.Frame()
	if err := os.WriteFile(filepath.Join(dir, "example.go"), []byte("package example\n// updated\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("# updated"), 0600); err != nil {
		t.Fatal(err)
	}
	a.detail.Session.Status, a.detail.Session.Active = "completed", false
	w.Frame()
	if a.toolbox.local == env || a.toolbox.local.git.changed != 2 || len(a.toolbox.local.rules) == 0 {
		t.Fatal("environment was not refreshed on completion")
	}
	if a.toolbox.preview == first || a.toolbox.preview.summary.Review.Summary.Added != 3 || first.ctx.Err() == nil {
		t.Fatal("Git was not refreshed on completion")
	}
	warm := a.toolbox.preview
	click := func(name string) {
		t.Helper()
		if err := w.Click(name); err != nil {
			t.Fatal(err)
		}
		w.Frame()
	}
	click("会话工具箱")
	click("工具箱 · 文件")
	if a.toolbox.preview != warm || !w.HasText("改动文件 · 2 个文件") || !w.HasText("+3") {
		t.Fatalf("missing Git changes %v", w.Texts())
	}
	click("example.go")
	if a.results.panel == nil || a.results.panel.diff == nil || a.results.panel.worktree == nil {
		t.Fatal("no local diff")
	}
	w.Key(0, ui.KeyEscape)
	w.Frame()
	if !a.toolbox.open || a.toolbox.tab != boxFiles {
		t.Fatal("did not restore files")
	}
	if err := os.Remove(filepath.Join(dir, "example.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	click("收起工具箱")
	click("会话工具箱")
	if w.HasText("改动文件 · 2 个文件") || w.HasText("改动文件 · 1 个文件") {
		t.Fatal("stale changes after reopening")
	}
	old := a.toolbox.preview
	oldEnv := a.toolbox.environment
	a.openSession(src.rows[1].Key)
	w.Frame()
	if old.ctx.Err() == nil || a.toolbox.environment == oldEnv || a.toolbox.scope.key != src.rows[1].Key {
		t.Fatal("previous workspace was retained after switching sessions")
	}
}

func TestToolboxFilesStayStableUntilRefresh(t *testing.T) {
	src := newFakeSource(t)
	s := src.rows[0]
	s.Engine, s.NativeID, s.Remote = "codex", "", true
	src.rows[0] = s
	src.events[s.Key] = []engine.Event{{Type: engine.TypeUser, Text: "[one](/dir/first-file-with-a-very-long-name-and-extension.example.go)"}}
	a := New(src)
	a.openSession(s.Key)
	w := ui.NewTester(a.View, 1200, 850)
	w.Frame()
	clickAccess(t, w, "会话工具箱")
	clickAccess(t, w, "工具箱 · 文件")
	if len(a.toolbox.files) != 1 {
		t.Fatal("missing file")
	}
	orig := a.toolbox.files[0]
	before, ok := w.Access("会话文件 · " + orig.Path)
	if !ok {
		t.Fatal("missing original row")
	}
	for i := 0; i < 6; i++ {
		a.detail.ContextAt = time.Now()
		a.detail.Turns[0].Blocks = append(a.detail.Turns[0].Blocks, &model.Block{Kind: model.BlockAssistant, Text: "[file](/dir/new.go)"})
		w.Frame()
		after, ok := w.Access("会话文件 · " + orig.Path)
		if !ok || after.Bounds != before.Bounds || len(a.toolbox.files) != 1 || a.toolbox.files[0] != orig {
			t.Fatal("row moved during message updates")
		}
	}
	clickAccess(t, w, "刷新文件列表")
	if len(a.toolbox.files) != 2 {
		t.Fatalf("refresh did not pick up new files: %+v", a.toolbox.files)
	}
}

func TestConnectorServiceCounts(t *testing.T) {
	b := sessionToolbox{engine: "claude", native: &nativeContext{data: engine.ContextInventory{MCP: []string{"docs", "mcp__docs__list", "mcp__docs__search", "mcp__docs__list"}}}, tools: []string{"mcp__docs__list", "mcp:git:status", "mcp.git.status"}}
	rows := b.connectorRows([]engine.ContextServer{{Name: "docs", Status: "connected"}})
	if len(rows) != 2 || rows[0].name != "docs" || rows[0].status != "connected" || len(rows[0].tools) != 2 || len(rows[0].calls) != 1 || len(rows[1].calls) != 1 || len(rows[1].tools) != 0 {
		t.Fatalf("%+v", rows)
	}
	root := t.TempDir()
	path := filepath.Join(root, "cache", "codex_apps_tools")
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "catalog"), []byte(`{"tools":[{"server_name":"codex_apps","tool_namespace":"codex_apps__drive","tool_name":"read","connector_name":"Drive"},{"server_name":"codex_apps","tool_namespace":"codex_apps__drive","tool_name":"read","connector_name":"Drive"},{"server_name":"codex_apps","tool_namespace":"codex_apps__extra","tool_name":"read","connector_name":"Extra"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	b = sessionToolbox{engine: "codex", native: &nativeContext{data: engine.ContextInventory{MCP: []string{"mcp__codex_apps__drive", "mcp__grafana"}}}, local: &toolboxLocal{catalog: readAppCatalog(root)}}
	rows = b.connectorRows(nil)
	if len(rows) != 2 || rows[0].name != "Drive" || rows[0].cached != 1 || len(rows[1].tools) != 0 {
		t.Fatalf("unexpected catalog %+v", rows)
	}
}

func TestToolboxAgyContextWindow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".gemini", "antigravity-cli", "conversations")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "conv-1.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{
		`CREATE TABLE gen_metadata (idx integer PRIMARY KEY, data blob)`,
		`CREATE TABLE executor_metadata (idx integer PRIMARY KEY, data blob)`,
		`CREATE TABLE steps (idx integer PRIMARY KEY, step_type integer, metadata blob)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	varint := func(v uint64) []byte {
		var out []byte
		for {
			b := byte(v & 0x7f)
			v >>= 7
			if v != 0 {
				b |= 0x80
			}
			out = append(out, b)
			if v == 0 {
				return out
			}
		}
	}
	fVar := func(num int, v uint64) []byte { return append(varint(uint64(num<<3)), varint(v)...) }
	fBytes := func(num int, b []byte) []byte {
		return append(append(varint(uint64(num<<3|2)), varint(uint64(len(b)))...), b...)
	}
	group := func(name string, kind, tokens uint64, kids ...[2]any) []byte {
		var g []byte
		g = append(g, fBytes(1, []byte(name))...)
		g = append(g, fVar(2, kind)...)
		g = append(g, fVar(4, tokens)...)
		for _, k := range kids {
			c := append(fBytes(1, []byte(k[0].(string))), fVar(3, uint64(k[1].(int)))...)
			g = append(g, fBytes(5, c)...)
		}
		return fBytes(1, g)
	}
	var bd []byte
	bd = append(bd, group("System Prompt", 1, 3126, [2]any{"identity", 99}, [2]any{"artifacts", 1177})...)
	bd = append(bd, group("Tools", 2, 8614, [2]any{"edit_file", 949}, [2]any{"run_command", 691})...)
	bd = append(bd, group("Skills", 5, 6196, [2]any{"skills", 6196})...)
	bd = append(bd, group("Chat Messages", 7, 165797, [2]any{"0: USER_INPUT", 1800}, [2]any{"1: PLANNER_RESPONSE", 120997}, [2]any{"2: GENERIC", 42000}, [2]any{"3: SYSTEM_MESSAGE", 1000})...)
	ctxMeta := append(append(fVar(1, 183733), fBytes(3, bd)...), fVar(4, 512000)...)
	genBlob := fBytes(1, append(fBytes(9, fBytes(10, ctxMeta)), fBytes(19, []byte("gemini-4-neon"))...))
	if _, err := db.Exec(`INSERT INTO gen_metadata VALUES (1, ?)`, genBlob); err != nil {
		t.Fatal(err)
	}
	execBlob := fBytes(18, fBytes(1, fBytes(3, []byte("/skills/code-review/SKILL.md"))))
	if _, err := db.Exec(`INSERT INTO executor_metadata VALUES (1, ?)`, execBlob); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := db.Exec(`INSERT INTO steps VALUES (1, 15, ?)`, fBytes(1, fVar(1, uint64(now.Unix())))); err != nil {
		t.Fatal(err)
	}

	s := model.Session{
		Key: "agy-1", Engine: "agy", NativeID: "conv-1", Title: "Antigravity Context",
		Model: "gemini-4-neon-high", CWD: t.TempDir(), Updated: now,
	}
	src := newFakeSource(t)
	src.rows = []model.Session{s}
	src.events[s.Key] = []engine.Event{
		{Type: engine.TypeUser, Text: "hi", Time: now.Add(-2 * time.Second)},
		{Type: engine.TypeUsage, Usage: &engine.TokenUsage{Model: "gemini-4-neon-high", Input: 100000, Output: 2000, CacheRead: 81733}, Time: now},
	}
	a := New(src)
	a.openSession(s.Key)
	w := ui.NewTester(a.View, 1200, 850)
	w.Frame()
	if !w.HasText("36%") {
		t.Fatalf("expected 36%% pill on toolbox anchor, got %q", w.Texts())
	}
	clickAccess(t, w, "会话工具箱")
	for _, want := range []string{"36% 已用", "184k / 512k tokens", "剩余 328k tokens", "系统工具", "技能", "实测窗口", "Antigravity · gemini-4-neon"} {
		if !w.HasText(want) {
			t.Fatalf("missing %q in toolbox texts %q", want, w.Texts())
		}
	}
	if w.HasText("未提供窗口上限") {
		t.Fatalf("unexpected unknown-window note in %q", w.Texts())
	}
	clickAccess(t, w, "系统工具")
	for _, want := range []string{"2", "edit_file", "949", "run_command", "691"} {
		if !w.HasText(want) {
			t.Fatalf("missing measured tool detail %q in %q", want, w.Texts())
		}
	}
	clickAccess(t, w, "系统提示")
	for _, want := range []string{"系统与开发者消息", "identity", "artifacts"} {
		if !w.HasText(want) {
			t.Fatalf("missing system prompt detail %q in %q", want, w.Texts())
		}
	}
	clickAccess(t, w, "技能")
	if !w.HasText("技能清单 · 实测") || w.HasText("skills") {
		t.Fatalf("skills wrapper should keep localized label, got %q", w.Texts())
	}
}

func TestAgyToolboxUsesNativeBreakdownForMatchingLiveSample(t *testing.T) {
	at := time.Date(2026, 12, 17, 10, 34, 0, 0, time.UTC)
	sample := engine.ContextSnapshot{Model: "gemini-4-neon", Tokens: 380000, Window: 512000}
	inv := engine.ContextInventory{At: at, Sample: sample, Text: engine.ContextText{User: 300000}}
	b := sessionToolbox{native: &nativeContext{data: inv}}
	d := &model.Detail{
		Session: model.Session{Engine: "agy", Model: sample.Model},
		Context: sample, ContextAt: at.Add(time.Second),
	}
	b.syncData(d)
	for _, group := range b.sections {
		if group.name == "对话消息" && group.tokens == 300000 {
			return
		}
	}
	t.Fatalf("matching sample should show 300000 conversation tokens, got %+v", b.sections)
}

func TestAgyToolboxDoesNotReuseStaleMatchingSample(t *testing.T) {
	liveAt := time.Date(2026, 12, 17, 10, 34, 0, 0, time.UTC)
	sample := engine.ContextSnapshot{Model: "gemini-4-neon", Tokens: 380000, Window: 512000}
	inv := engine.ContextInventory{At: liveAt.Add(-time.Minute), Sample: sample, Text: engine.ContextText{User: 300000}, ToolDefinitions: 1200}
	b := sessionToolbox{native: &nativeContext{data: inv}}
	d := &model.Detail{Session: model.Session{Engine: "agy"}, Context: sample, ContextAt: liveAt}
	_, got, _ := b.contextSample(d)
	if !got.Equal(liveAt) {
		t.Fatalf("matching counters reused an older call's composition: %v", got)
	}
	b.syncData(d)
	for _, group := range b.sections {
		if group.name == "系统工具" {
			t.Fatalf("live sample still shows the older tool counters: %+v", group)
		}
	}
}

func TestToolboxWindowFallback(t *testing.T) {
	for _, tc := range []struct {
		driver, id string
		want       int64
	}{
		{"agy", "gemini-helium-xhigh", 512000}, {"agy", "google/gemini-4-neon-medium", 512000},
		{"codex", "openai/gpt-6.3-astra", 1050000}, {"pi", "deepseek/DeepSeek-V4.1-Flash-1214", 1000000},
		{"pi", "gemini-4-neon", 0}, {"agy", "unknown", 0},
	} {
		d := &model.Detail{Session: model.Session{Engine: tc.driver, Model: tc.id, Remote: true}}
		var b sessionToolbox
		s, _, hint := b.contextSample(d)
		if s.Window != tc.want || hint != (tc.want > 0) || s.Tokens != 0 || d.Context.Window != 0 {
			t.Errorf("%s: %+v %v", tc.id, s, hint)
		}
		d.Context = engine.ContextSnapshot{Tokens: 123, Window: 999}
		if s, _, hint := b.contextSample(d); s.Window != 999 || hint {
			t.Fatal("replaced measured window")
		}
	}
	d := &model.Detail{Session: model.Session{Engine: "agy"}, Context: engine.ContextSnapshot{Model: "gemini-helium", Tokens: 2000}, ContextAt: time.Now()}
	b := sessionToolbox{native: &nativeContext{data: engine.ContextInventory{Sample: engine.ContextSnapshot{Model: "other", Tokens: 2000, Window: 999}}}}
	if s, _, hint := b.contextSample(d); s.Window != 512000 || !hint {
		t.Fatal("different model, same token count", s)
	}
}
