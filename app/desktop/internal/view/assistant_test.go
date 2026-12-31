package view

import (
	"context"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/egoist/mygo/ui/markdown"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
	"github.com/egoist/mygo/ui"
)

type assistantFixture struct{ *fakeSource }

func (f *assistantFixture) Assistant(_ context.Context, p gatewayapi.AssistantRequest) (gatewayapi.AssistantSnapshot, error) {
	out := gatewayapi.AssistantSnapshot{Name: "贾维斯", Enabled: true, Threads: []gatewayapi.AssistantThread{
		{ID: "alpha", Title: "分析同步延迟"}, {ID: "beta", Title: "检查发布状态", Avatar: 22},
	}}
	if p.Op == "open" {
		out.ThreadID = p.ThreadID
		out.Messages = []gatewayapi.AssistantMessage{{ID: "reply", Text: "问题", Reply: "来自 " + p.ThreadID}}
	}
	if p.Op == "settings" {
		out.Settings = &gatewayapi.AssistantSettings{Name: out.Name, Model: "k3", KeySet: true, Enabled: true}
	}
	return out, nil
}

func TestAssistantNavigation(t *testing.T) {
	app := New(&assistantFixture{newFakeSource(t)})
	tt := ui.NewTester(app.View, 1200, 900)
	tt.Frame()
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("%s: %v %v", label, err, tt.Texts())
		}
		app.watching.Wait()
		tt.Frame()
		tt.Frame()
	}
	click("助理")
	click("分析同步延迟")
	if !tt.HasText("来自 alpha") {
		t.Fatalf("first thread: %v", tt.Texts())
	}
	*app.assistant.drafts["alpha"] = "未发草稿"
	click("切换")
	click("检查发布状态")
	if !tt.HasText("来自 beta") || tt.HasText("来自 alpha") || *app.assistant.drafts["beta"] != "" {
		t.Fatalf("mixed threads: %v", tt.Texts())
	}
	clickAccess(t, tt, "返回助理列表")
	click("分析同步延迟")
	if *app.assistant.drafts["alpha"] != "未发草稿" {
		t.Fatal("draft lost")
	}
	app.openAssistant("settings")
	app.watching.Wait()
	tt.Frame()
	if !tt.HasText("API Key") || !tt.HasText("启用助理") || app.assistant.edit.APIKey != "" {
		t.Fatalf("settings: %v", tt.Texts())
	}
	click("时间轴")
	if app.assistant != nil {
		t.Fatal("assistant stayed active")
	}
}

func TestAssistantMarkdownAndComposer(t *testing.T) {
	app := New(&assistantFixture{newFakeSource(t)})
	st := &assistantState{drafts: map[string]*string{}}
	app.assistant = st
	raw := "## 运行情况\n\n- **服务在线**\n- [文档](https://example.org)\n\n| 机器 | 状态 |\n| --- | --- |\n| cloud | 正常 |\n\n```sh\necho hello\n```"
	st.apply(gatewayapi.AssistantRequest{Op: "open"}, gatewayapi.AssistantSnapshot{
		Name: "助理", Enabled: true, ThreadID: "alpha", Threads: []gatewayapi.AssistantThread{{ID: "alpha", Title: "集群状态"}},
		Messages: []gatewayapi.AssistantMessage{{ID: "m1", Text: "看看", Reply: raw}},
	})
	tt := ui.NewTester(app.View, 1120, 800)
	tt.Frame()
	tt.Frame()
	if tt.HasText(raw) || !tt.HasText("运行情况") || !tt.HasText("服务在线") || !tt.HasText("cloud") || !tt.HasText("文档") {
		t.Fatalf("unexpected markdown: %v", tt.Texts())
	}
	tt.Type("第一行")
	tt.Key(ui.Shift, ui.KeyEnter)
	tt.Type("第二行")
	tt.Frame()
	if got := *st.drafts["alpha"]; got != "第一行\n第二行" || st.busy {
		t.Fatalf("multiline draft %q busy=%t", got, st.busy)
	}
	tt.Key(0, ui.KeyEnter)
	app.watching.Wait()
	tt.Frame()
	if *st.drafts["alpha"] != "" || st.busy {
		t.Fatalf("sent draft %q", *st.drafts["alpha"])
	}
}

func TestAssistantScrollbackSurvivesPoll(t *testing.T) {
	type message = gatewayapi.AssistantMessage
	type page = gatewayapi.AssistantSnapshot
	st := assistantState{data: page{ThreadID: "a", More: true, Messages: []message{{ID: "two", Seq: 2}, {ID: "three", Seq: 3, Pending: true}}}}
	st.apply(gatewayapi.AssistantRequest{Op: "open", ThreadID: "a", Before: 2}, page{ThreadID: "a", Messages: []message{{ID: "one", Seq: 1}}})
	st.apply(st.refresh(), page{ThreadID: "a", More: true, Messages: []message{{ID: "three", Seq: 3, Reply: "ok"}, {ID: "four", Seq: 4}}})
	if m := st.data.Messages; len(m) != 4 || m[0].ID != "one" || m[2].Reply != "ok" || st.data.More {
		t.Fatalf("history after poll: %+v", st.data)
	}
	st.apply(gatewayapi.AssistantRequest{Op: "open", ThreadID: "b"}, page{ThreadID: "b", Messages: []message{{ID: "other", Seq: 5}}})
	if len(st.data.Messages) != 1 || st.data.Messages[0].ID != "other" {
		t.Fatal("messages leaked across sessions")
	}
}

func TestAssistantEventAndPendingProgress(t *testing.T) {
	app := New(&assistantFixture{newFakeSource(t)})
	st := &assistantState{drafts: map[string]*string{}}
	app.assistant = st
	st.apply(gatewayapi.AssistantRequest{Op: "open"}, gatewayapi.AssistantSnapshot{
		Enabled: true, Local: true, ThreadID: "events", Threads: []gatewayapi.AssistantThread{{ID: "events"}},
		Messages: []gatewayapi.AssistantMessage{{ID: "watch:1", Text: "监听 W1 · 轮次完成", Reply: "**完成**"}, {ID: "timer:3:4", Text: "定时查询 E3", Pending: true, Reply: "正在汇总已核实的结果"}}})
	tt := ui.NewTester(app.View, 1024, 720)
	tt.Frame()
	tt.Frame()
	if !tt.HasText("监听 W1 · 轮次完成") || !tt.HasText("完成") || !tt.HasText("正在汇总已核实的结果") {
		t.Fatal(tt.Texts())
	}
}

func TestAssistantRuntimeSnapshot(t *testing.T) {
	app := New(&assistantFixture{newFakeSource(t)})
	st := &assistantState{drafts: map[string]*string{}}
	app.assistant = st
	st.apply(gatewayapi.AssistantRequest{Op: "open"}, gatewayapi.AssistantSnapshot{
		Enabled: true, ThreadID: "alpha", Threads: []gatewayapi.AssistantThread{{ID: "alpha", ActiveRuns: 2, WaitingRuns: 1}},
		Messages: []gatewayapi.AssistantMessage{
			{ID: "agent/12", Text: "internal agent prompt", Reply: "**已核对**"},
			{ID: "m1", Pending: true, Status: "running", Stage: "正在检查第 2 页"},
			{ID: "m2", Pending: true, Status: "queued", Ahead: 1},
			{ID: "m3", Status: "failed", Reply: "请稍后重试"},
		},
	})
	tt := ui.NewTester(app.View, 1160, 980)
	tt.Frame()
	tt.Frame()
	for _, want := range []string{"分身处理中 2 · 等你回答 1", "查看分身", "分身回报", "已核对", "正在检查第 2 页", "排队中 · 前面还有 1 条", "处理失败"} {
		if !tt.HasText(want) {
			t.Fatalf("missing %q: %v", want, tt.Texts())
		}
	}
	if tt.HasText("internal agent prompt") {
		t.Fatal("internal prompt leaked")
	}
	if assistantNotice(gatewayapi.AssistantMessage{Kind: "agent", ID: "opaque"}) != "分身回报" {
		t.Fatal("missing opaque event")
	}
	if assistantNotice(gatewayapi.AssistantMessage{Kind: "user", Text: "watch:123"}) != "" {
		t.Fatal("ordinary user message misclassified")
	}
}

func TestAssistantOverview(t *testing.T) {
	app := New(&assistantFixture{newFakeSource(t)})
	st := &assistantState{drafts: map[string]*string{}}
	app.assistant = st
	page := gatewayapi.AssistantSnapshot{Enabled: true, ThreadID: "a", Threads: []gatewayapi.AssistantThread{{ID: "a"}}, Overview: &gatewayapi.AssistantOverview{
		Tasks:  gatewayapi.AssistantOverviewGroup{Count: 1, Items: []gatewayapi.AssistantOverviewItem{{ID: "G2", Label: "核对发布", State: "review"}}},
		Runs:   gatewayapi.AssistantOverviewGroup{Count: 1, Items: []gatewayapi.AssistantOverviewItem{{ID: "R2", Label: "检查测试", State: "waiting"}}},
		Alarms: gatewayapi.AssistantOverviewGroup{Count: 6, Items: []gatewayapi.AssistantOverviewItem{{ID: "E1", Label: "查询进展", State: "once", Due: 1700000000000}}},
	}}
	st.apply(gatewayapi.AssistantRequest{Op: "open"}, page)
	tt := ui.NewTester(app.View, 920, 760)
	tt.Frame()
	tt.Frame()
	if !tt.HasText("8") || tt.HasText("闹钟") || tt.HasText("查询进展") {
		t.Fatal(tt.Texts())
	}
	if err := tt.Click("8"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	if !tt.HasText("任务") || !tt.HasText("闹钟") || tt.HasText("查询进展") {
		t.Fatal(tt.Texts())
	}
	for _, pair := range [][2]string{{"分身", "检查测试"}, {"闹钟", "查询进展"}, {"任务", "核对发布"}} {
		if err := tt.Click(pair[0]); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		tt.Frame()
		if !tt.HasText(pair[1]) || st.busy || len(st.data.Messages) != 0 {
			t.Fatal(tt.Texts())
		}
	}
	if !tt.HasText("待验收") || tt.HasText("查询进展") {
		t.Fatal(tt.Texts())
	}
	st.apply(gatewayapi.AssistantRequest{Op: "open"}, page)
	if st.overviewTab != "任务" {
		t.Fatal("poll collapsed preview")
	}
	page.ThreadID = "b"
	st.apply(gatewayapi.AssistantRequest{Op: "open"}, page)
	if st.overviewTab != "" {
		t.Fatal("preview followed another conversation")
	}
}

func TestAssistantReadableReports(t *testing.T) {
	app := New(&assistantFixture{newFakeSource(t)})
	st := &assistantState{drafts: map[string]*string{}}
	app.assistant = st
	th := gatewayapi.AssistantThread{ID: "a", Title: "进度", Preview: "Mooncake 测试通过", Attention: 1, TodoCount: 2}
	st.data = gatewayapi.AssistantSnapshot{Enabled: true, Threads: []gatewayapi.AssistantThread{th, {ID: "b", Title: "另一项"}}}
	st.search = "mooncake"
	if rows := st.visibleThreads(); len(rows) != 1 || rows[0].ID != "a" {
		t.Fatal(rows)
	}
	st.search = ""
	st.attentionOnly = true
	if len(st.visibleThreads()) != 1 {
		t.Fatal("wrong attention filter")
	}
	st.data.ThreadID = "a"
	msg := gatewayapi.AssistantMessage{ID: "response", Text: "进展如何", Reply: "history_msg_abcdef012345", Reading: "## 发布验证\n\n- **测试通过**\n\n> 仍在压测\n\n```sh\necho hello\n```", Operations: []gatewayapi.AssistantOperation{{Label: "读取会话", Status: "completed", Detail: "8 条消息 · 节选"}}}
	st.data.Messages = []gatewayapi.AssistantMessage{msg}
	tt := ui.NewTester(app.View, 1050, 886)
	tt.Frame()
	tt.Frame()
	if !tt.HasText("发布验证") || !tt.HasText("测试通过") || !tt.HasText("仍在压测") || tt.HasText(msg.Reply) || tt.HasText("读取会话") {
		t.Fatal(tt.Texts())
	}
	for _, pair := range [][2]string{{"查看 1 步操作", "读取会话"}, {"查看原文与引用", msg.Reply}, {"返回易读版", "发布验证"}} {
		if err := tt.Click(pair[0]); err != nil {
			t.Fatal(err, tt.Texts())
		}
		tt.Frame()
		tt.Frame()
		if !tt.HasText(pair[1]) {
			t.Fatal(pair, tt.Texts())
		}
	}
	st.traceID = ""
	st.data.Messages[0].Pending = true
	tt.Frame()
	tt.Frame()
	if !tt.HasText("读取会话") || tt.HasText("发布验证") {
		t.Fatal(tt.Texts())
	}
}

func TestAssistantSourceLinks(t *testing.T) {
	app := New(&assistantFixture{newFakeSource(t)})
	dir := t.TempDir()
	target := filepath.Join(dir, "report.md")
	if err := os.WriteFile(target, []byte("# Summary"), 0600); err != nil {
		t.Fatal(err)
	}
	s := model.Session{Key: "m:local", Machine: "mac", Engine: "codex", NativeID: "same", Title: "发布验证", CWD: dir}
	app.sessions = []model.Session{{Key: "r:other", Machine: "other", Engine: "codex", NativeID: "same", Remote: true}, s}
	if got, ok := app.assistantSourceSession("mac:codex:same"); !ok || got.Key != s.Key {
		t.Fatal(got)
	}
	if _, ok := app.assistantSourceSession("unknown:codex:same"); ok {
		t.Fatal("borrowed wrong origin")
	}
	st := &assistantState{drafts: map[string]*string{}}
	st.data = gatewayapi.AssistantSnapshot{Enabled: true, ThreadID: "a", Threads: []gatewayapi.AssistantThread{{ID: "a"}}, Messages: []gatewayapi.AssistantMessage{{ID: "test-source", Reply: "[文档](" + target + ")", Sources: []gatewayapi.AssistantSource{{Ref: "mac:codex:same"}}}}}
	app.assistant = st
	st.quote("第一行\n第二行")
	if *st.drafts["a"] != "> 第一行\n> 第二行\n\n" || app.draft != "" {
		t.Fatal("quote left assistant")
	}
	tt := ui.NewTester(app.View, 1160, 900)
	tt.Frame()
	tt.Frame()
	if !tt.HasText("发布验证") || !tt.HasText("右侧预览 ›") {
		t.Fatal(tt.Texts())
	}
	var opts markdown.Options
	app.configureMarkdownFor(&opts, s)
	if opts.CodeLink == nil {
		t.Fatal("missing file lookup")
	}
	if d, ok := opts.CodeLink("report.md"); !ok || d == "" {
		t.Fatal("missing inline link")
	}
	link := "文档"
	for _, label := range tt.Texts() {
		if strings.HasSuffix(label, "文档") {
			link = label
			break
		}
	}
	bounds, ok := tt.Find(link)
	if !ok {
		t.Fatal(tt.Texts())
	}
	tt.ClickAt(bounds.X+24, bounds.Y+bounds.H/2)
	app.watching.Wait()
	tt.Frame()
	tt.Frame()
	if app.filePane == nil || app.filePane.assistantThread != "a" || app.filePane.origin.Key != s.Key {
		t.Fatal("wrong file preview scope", bounds, app.filePane != nil, tt.Texts())
	}
	app.filePane = nil
	tt.Frame()
	tt.Frame()
	if err := tt.Click("发布验证"); err != nil {
		t.Fatal(err, tt.Texts())
	}
	app.watching.Wait()
	tt.Frame()
	tt.Frame()
	if app.assistant != st || st.peerKey != s.Key || !tt.HasText("只读预览") || app.selected == s.Key {
		t.Fatal("assistant was replaced", tt.Texts())
	}
	if *st.drafts["a"] == "" {
		t.Fatal("lost draft")
	}
	if err := tt.Click("收起预览"); err != nil || st.peerKey != "" {
		t.Fatal("failed to close preview", err)
	}
	tt.Frame()
	if err := tt.Click("右侧预览 ›"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	app.watching.Wait()
	tt.Frame()
	if err := tt.Click("切换到主区"); err != nil {
		t.Fatal(err)
	}
	app.watching.Wait()
	if app.selected != s.Key || app.assistantReturn != st {
		t.Fatal("did not jump to source", app.selected)
	}
	app.openAssistant("list")
	app.watching.Wait()
	if app.assistant != st || st.data.ThreadID != "a" {
		t.Fatal("failed to resume")
	}
}

func TestAssistantSourceTitleNavigation(t *testing.T) {
	const title = "调研智能体驱动的 K8S 运维平台"
	const ref = "macbook:codex:demo"
	for _, body := range []string{
		"**macbook · codex** —「" + title + "」",
		"**K8s Agent 工作台（" + title + "）**今天有实质进展。",
	} {
		t.Run(body, func(t *testing.T) {
			app := New(&assistantFixture{newFakeSource(t)})
			s := model.Session{Machine: "macbook", Engine: "codex", NativeID: "demo", Key: "m:target", Title: title}
			app.sessions = []model.Session{s}
			msg := gatewayapi.AssistantMessage{ID: "a-1", Text: "K8s Agent 工作台如何了", Reply: body, Sources: []gatewayapi.AssistantSource{{Title: title, Ref: ref}}}
			st := &assistantState{drafts: map[string]*string{}}
			st.data = gatewayapi.AssistantSnapshot{Enabled: true, ThreadID: "a", Threads: []gatewayapi.AssistantThread{{ID: "a"}}, Messages: []gatewayapi.AssistantMessage{msg}}
			app.assistant = st
			tt := ui.NewTester(app.View, 1200, 820)
			tt.Frame()
			tt.Frame()
			var label string
			for _, line := range tt.Texts() {
				if strings.Contains(line, title) && line != title {
					label = line
					break
				}
			}
			r, ok := tt.Find(label)
			if label == "" || !ok {
				t.Fatal(tt.Texts())
			}
			st.busy = true
			tt.ClickAt(r.X+190, r.Y+r.H/2)
			tt.Frame()
			app.watching.Wait()
			tt.Frame()
			if app.assistant != st || st.peerKey != s.Key || !tt.HasText("只读预览") {
				t.Fatal("body link", r, tt.Texts())
			}
			if err := tt.Click("收起预览"); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
			if st.peerKey != "" {
				t.Fatal("toggle not closed")
			}
			if err := tt.Click("macbook · codex"); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
			app.watching.Wait()
			tt.Frame()
			if st.peerKey != s.Key || !tt.HasText("只读预览") {
				t.Fatal("card machine", tt.Texts())
			}
			if st.data.Messages[0].Reply != body {
				t.Fatal("mutated raw reply")
			}
		})
	}
}

func TestAssistantSourceTitleIsolation(t *testing.T) {
	a := &App{}
	r := gatewayapi.AssistantSource{Title: "验证发布", Ref: "mac:codex:abc"}
	other := gatewayapi.AssistantSource{Title: r.Title, Ref: "cloud:codex:def"}
	if got := a.sourceLinks([]gatewayapi.AssistantSource{r, other}).render(r.Title); got != r.Title {
		t.Fatal(got)
	}
	links := a.sourceLinks([]gatewayapi.AssistantSource{r})
	if _, ok := fileTarget(links.title[r.Title], "/demo"); ok {
		t.Fatal("source treated as file")
	}
	for _, s := range []string{"[验证发布](https://example.org/验证发布)", "![验证发布](image.png)", "`验证发布`", "~~~sh\n验证发布\n~~~"} {
		if got := links.render(s); got != s {
			t.Fatal(got)
		}
	}
}

func TestAssistantNarrowOpenAndReturn(t *testing.T) {
	app := New(&assistantFixture{newFakeSource(t)})
	app.sessions = []model.Session{{Machine: "mac", Engine: "codex", NativeID: "abc", Key: "m:target", Title: "验证发布"}}
	draft := "未发内容"
	st := &assistantState{drafts: map[string]*string{"alpha": &draft}}
	st.data = gatewayapi.AssistantSnapshot{Enabled: true, ThreadID: "alpha", Threads: []gatewayapi.AssistantThread{{ID: "alpha"}}, Messages: []gatewayapi.AssistantMessage{{ID: "row", Text: "进度如何", Reply: "验证发布", Sources: []gatewayapi.AssistantSource{{Ref: "mac:codex:abc"}}}}}
	app.assistant = st
	tt := ui.NewTester(app.View, 720, 820)
	tt.Frame()
	tt.Frame()
	if err := tt.Click("打开会话 ›"); err != nil {
		t.Fatal(err, tt.Texts())
	}
	app.watching.Wait()
	if app.selected != "m:target" || app.assistantReturn != st || st.peerKey != "" {
		t.Fatal("narrow click didn't promote", app.selected)
	}
	app.openAssistant("list")
	app.watching.Wait()
	tt.Frame()
	if app.assistant != st || st.data.ThreadID != "alpha" || *st.drafts["alpha"] != "未发内容" {
		t.Fatal("narrow return lost draft")
	}
}

func TestAssistantWatchCardStampAndExcerpt(t *testing.T) {
	app := New(&assistantFixture{newFakeSource(t)})
	s := model.Session{Key: "test", Title: "运维工作台", Machine: "mac", Engine: "codex", NativeID: "session"}
	app.sessions = []model.Session{s}
	st := &assistantState{drafts: map[string]*string{}}
	app.assistant = st
	now := time.Now()
	msg := gatewayapi.AssistantMessage{ID: "watch:3", Kind: "watch", At: now.UnixMilli(), Text: "监听 W1 · 有新进展", Reply: "最新回复节选\n\n    这是普通文字 [link](file:///var/sample)", Sources: []gatewayapi.AssistantSource{{Ref: "mac:codex:session", TurnID: "t1"}}}
	st.data = gatewayapi.AssistantSnapshot{Enabled: true, ThreadID: "a", Threads: []gatewayapi.AssistantThread{{ID: "a"}}, Messages: []gatewayapi.AssistantMessage{msg}}
	w := ui.NewTester(app.View, 1200, 800)
	w.Frame()
	w.Frame()
	if !w.HasText(clock(now)) || !w.HasText(msg.Text) || !w.HasText(s.Title) || !w.HasText("这是普通文字 [link](file:///var/sample)") || w.HasText("Copy") {
		t.Fatal(w.Texts())
	}
	if err := w.Click("右侧预览 ›"); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if st.peerKey != s.Key || st.peerTurn != "t1" {
		t.Fatal("lost the source turn")
	}
	app.promoteAssistantSource(s.Key)
	if app.completions.target.TurnID != "t1" || app.selected != s.Key {
		t.Fatal("wrong history target")
	}
}

func TestAssistantHeaderMatchesSession(t *testing.T) {
	for _, size := range desktopLayoutSizes {
		t.Run(sizeName(size), func(t *testing.T) {
			app, w := newDesktopLayoutTester(t, size[0], size[1])
			normal, ok := w.AccessByRole(ui.RoleHeading, "")
			if !ok {
				t.Fatal("missing session heading")
			}
			st := &assistantState{drafts: map[string]*string{}}
			app.assistant = st
			st.apply(gatewayapi.AssistantRequest{Op: "open"}, gatewayapi.AssistantSnapshot{
				Enabled: true, ThreadID: "alpha",
				Threads:  []gatewayapi.AssistantThread{{ID: "alpha", Title: "跟进", Avatar: 9}, {ID: "beta", Title: "日报"}},
				Messages: []gatewayapi.AssistantMessage{{ID: "turn", Text: "今天有什么进展？", Reply: "已整理会话进展。"}},
				Overview: &gatewayapi.AssistantOverview{},
			})
			w.Frame()
			w.Frame()
			title, ok := w.AccessByRole(ui.RoleHeading, "跟进")
			if !ok || title.Bounds.Y != normal.Bounds.Y || title.Bounds.H != normal.Bounds.H {
				t.Fatalf("assistant heading %+v, want same top and height as session %+v", title.Bounds, normal.Bounds)
			}
			toolbox, found := w.Find("助理工具箱")
			prompt, ok := w.Find("今天有什么进展？")
			if !found || !ok || prompt.Y < toolbox.Y+toolbox.H {
				t.Fatalf("first prompt %+v must clear the floating toolbox %+v", prompt, toolbox)
			}
			for _, label := range []string{"返回助理列表", "切换", "创建助理"} {
				r, ok := w.Find(label)
				if !ok || r.Y >= testTitleBarHeight {
					t.Fatalf("assistant control %q outside title bar: %+v", label, r)
				}
			}
		})
	}
}

func TestAssistantMachineSwitchPreservesDraftOnlyOnOrigin(t *testing.T) {
	original := "only on Mini"
	st := assistantState{hostID: "host-mini", drafts: map[string]*string{"same": &original}, cwd: "/project", directory: &gatewayapi.AssistantDirectory{}, allSessions: true, data: gatewayapi.AssistantSnapshot{ThreadID: "same"}, retry: gatewayapi.AssistantRequest{ID: "previous"}}
	st.selectHost("host-pro")
	if st.cwd != "" || st.directory != nil || st.allSessions || st.data.ThreadID != "" || st.retry.ID != "" || st.drafts["same"] != nil {
		t.Fatal("carried state across hosts")
	}
	st.selectHost("host-mini")
	if st.drafts["same"] != &original {
		t.Fatal("draft lost")
	}
	opts, ok := assistantBanner("stream001", gatewayapi.AssistantAlert{HostID: "host-mini", ID: 2, Thread: "thread001", Kind: "report"})
	req, valid := assistantDestination(opts.ID)
	if !ok || !valid || req.HostID != "host-mini" || req.ThreadID != "thread001" {
		t.Fatal("lost notification host")
	}
}

type modelPickerSource struct {
	*fakeSource
	request gatewayapi.AssistantRequest
}

func (f *modelPickerSource) Assistant(_ context.Context, p gatewayapi.AssistantRequest) (gatewayapi.AssistantSnapshot, error) {
	f.request = p
	out := gatewayapi.AssistantSnapshot{Host: &gatewayapi.AssistantHost{ID: "here", Local: true}}
	switch p.Op {
	case "settings":
		out.Settings = &gatewayapi.AssistantSettings{URL: "https://model.test/v1", Model: "custom", KeySet: true}
	case "models":
		out.Models = []string{"k3", "k3.1-pro", "other"}
	case "save":
		out.Settings = &gatewayapi.AssistantSettings{Model: p.Config.Model, KeySet: true}
	}
	return out, nil
}

func TestAssistantModelPicker(t *testing.T) {
	s := &modelPickerSource{fakeSource: newFakeSource(t)}
	a := New(s)
	a.assistant = &assistantState{hostID: "here"}
	a.openAssistant("settings")
	a.watching.Wait()
	tt := ui.NewTester(a.View, 1030, 780)
	tt.Frame()
	tt.Frame()
	cfg := a.assistant.edit
	cfg.APIKey = "draft-key"
	click := func(name string) {
		t.Helper()
		if err := tt.Click(name); err != nil {
			t.Fatalf("%v %v", err, tt.Texts())
		}
		a.watching.Wait()
		tt.Frame()
		tt.Frame()
	}
	click("检查模型")
	if s.request.Op != "models" || s.request.Config.URL != cfg.URL || s.request.Config.APIKey != "draft-key" || a.assistant.edit != cfg || cfg.Model != "custom" || !tt.HasText("other") {
		t.Fatalf("missing choices or draft changed: %v", tt.Texts())
	}
	tt.Type("pro")
	tt.Frame()
	if tt.HasText("other") || !tt.HasText("k3.1-pro") {
		t.Fatalf("search: %v", tt.Texts())
	}
	click("k3.1-pro")
	if cfg.Model != "k3.1-pro" || cfg.APIKey != "draft-key" || s.request.Op != "models" {
		t.Fatal("selection should only edit the draft")
	}
	cfg.Model = "custom-v2"
	click("保存设置")
	if s.request.Op != "save" || s.request.Config.Model != "custom-v2" || a.assistant.edit.APIKey != "" || len(a.assistant.models) != 0 {
		t.Fatal("manual override or credential reset failed")
	}
}
