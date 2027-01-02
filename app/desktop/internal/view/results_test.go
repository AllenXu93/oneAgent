package view

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/pkg/turnreview"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/egoist/mygo/ui"
)

const testResultTurn = "turn_123456789abcdef12345678"

type resultTestSource struct {
	*fakeSource
	requests   []turnresult.Request
	imageData  []byte
	summary    *turnreview.Summary
	turnImages map[string][]byte
}

func (f *resultTestSource) TurnResult(_ context.Context, req turnresult.Request) (turnresult.Reply, error) {
	f.requests = append(f.requests, req)
	// Echo the caller's version so a refreshed page reports the same review
	// generation the panel asked for.
	version, count := "v1", 2
	if req.Review.Version != "" {
		version = req.Review.Version
	}
	if version == "v2" {
		count = 1
	}
	res := turnresult.Reply{Review: turnreview.Reply{Summary: turnreview.Summary{
		Status: turnreview.StatusReady, Scope: turnreview.ScopeTurn, Version: version, FileCount: count,
	}}}
	switch {
	case req.Review.List && req.Review.Offset == 0:
		res.Review.Files = []turnreview.File{{ID: "one", Path: "app.go", Added: 1, Deleted: 1}}
		res.Review.HasMore, res.Review.NextOffset = count > 1, 1
	case req.Review.List:
		res.Review.Files = []turnreview.File{{ID: "two", Path: "second.go", Added: 1}}
		res.Review.NextOffset = 2
	case req.Review.FileID == "one":
		res.Review.Patch = &turnreview.Patch{FileID: "one", Text: "--- a/app.go\n+++ b/app.go\n@@ -1 +1 @@\n-old\n+new\n"}
	case req.Review.FileID == "two":
		res.Review.Patch = &turnreview.Patch{FileID: "two", Text: "--- a/second.go\n+++ b/second.go\n@@ -1 +1,2 @@\n first\n+second\n"}
	case req.AssetID == "report":
		res.Content = &turnresult.Content{Name: "report.txt", MIME: "text/plain", Data: []byte("report test")}
	case req.AssetID != "" && f.turnImages[req.TurnID] != nil:
		data := f.turnImages[req.TurnID]
		res.Content = &turnresult.Content{MIME: "image/png", Data: data, Version: turnresult.Digest(data)}
	default:
		if f.summary != nil {
			res.Review.Summary = *f.summary
			break
		}
		res.Artifacts = []turnresult.Asset{{ID: "report", Name: "report.txt", Status: "ready", Size: 11}}
	}
	return res, nil
}

func (f *resultTestSource) TurnAttachment(_ context.Context, key, id string, thumbnail bool) (turnresult.Content, error) {
	f.requests = append(f.requests, turnresult.Request{Key: key, AssetID: id, Thumbnail: thumbnail})
	return turnresult.Content{Name: "image.png", MIME: "image/png", Data: f.imageData}, nil
}

func TestTurnResultsNavigatePatchesAcrossFilePages(t *testing.T) {
	src := &resultTestSource{fakeSource: newFakeSource(t)}
	session := src.rows[0]
	session.Status, session.Active = "completed", false
	src.rows[0] = session
	src.events[session.Key] = []engine.Event{
		{Type: engine.TypeUser, TurnID: testResultTurn, Text: "修改文件", Time: time.Now()},
		{Type: engine.TypeAssistant, TurnID: testResultTurn, Text: "已完成", Time: time.Now()},
	}
	a := New(src)
	a.openSession(session.Key)
	tt := ui.NewTester(a.View, 1200, 850)
	tt.Frame()
	if len(src.requests) != 2 || !src.requests[1].Review.List || src.requests[1].Review.FileID != "" || a.toolbox.open {
		t.Fatalf("expected background summary and first page only: %+v", src.requests)
	}
	if !tt.HasText("2 个文件改动") {
		t.Fatal("prefetched summary was not reflected in the turn")
	}
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("%v; screen: %q", err, tt.Texts())
		}
		tt.Frame()
	}
	click("查看本轮结果，2 个文件改动 · 1 个产物")
	if len(src.requests) != 2 || src.requests[0] != (turnresult.Request{Key: session.Key, TurnID: testResultTurn}) ||
		!src.requests[1].Review.List || src.requests[1].Review.Offset != 0 {
		t.Fatalf("initial file list request: %+v", src.requests)
	}
	if _, ok := tt.Find("加载更多文件"); !ok || !tt.HasText("更多文件") {
		t.Fatalf("the pagination action did not show its label on the file list: %v", tt.Texts())
	}
	click("app.go")
	p := a.results.panel
	if len(src.requests) != 3 || src.requests[2].Review.FileID != "one" || src.requests[2].Review.Version != "v1" ||
		p.patch == nil || p.diff == nil || p.diff.Editable {
		t.Fatalf("per-file patch was not loaded as a read-only diff: %+v", src.requests)
	}
	click("上一个文件")
	if len(src.requests) != 3 || p.patch == nil || p.patch.FileID != "one" {
		t.Fatalf("previous file moved before the first file: %+v", src.requests)
	}
	click("下一个文件")
	if len(src.requests) != 5 || !src.requests[3].Review.List || src.requests[3].Review.Offset != 1 ||
		src.requests[4].Review.FileID != "two" || src.requests[4].Review.Version != "v1" ||
		p.patch == nil || p.patch.FileID != "two" || !tt.HasText("second.go") {
		t.Fatalf("next file did not open the first patch on the next page: %+v", src.requests)
	}
	if _, ok := tt.Find("加载更多文件"); ok {
		t.Fatal("the pagination action remained visible after loading the last page")
	}
	click("下一个文件")
	if len(src.requests) != 5 || p.patch == nil || p.patch.FileID != "two" {
		t.Fatalf("next file moved past the last file: %+v", src.requests)
	}
	click("上一个文件")
	if len(src.requests) != 6 || src.requests[5].Review.FileID != "one" ||
		p.patch == nil || p.patch.FileID != "one" || !tt.HasText("app.go") {
		t.Fatalf("previous file did not return to the prior page's patch: %+v", src.requests)
	}
	list, listed := tt.Find("文件改动")
	previous, hasNavigation := tt.Find("上一个文件")
	if !listed || !hasNavigation || list.X >= previous.X || !tt.HasText("已完成") {
		t.Fatalf("opening the patch hid the conversation or file list: %v", tt.Texts())
	}
	click("report.txt")
	if preview := a.results.preview; preview == nil || preview.text == nil || !preview.text.ReadOnly {
		t.Fatal("published report did not open as plain, read-only text")
	}
	a.applyTurnResults(session.Key, []turnresult.Update{{TurnID: testResultTurn, Result: turnresult.Reply{
		Review: turnreview.Reply{Summary: turnreview.Summary{Status: turnreview.StatusReady, Version: "v2", FileCount: 1}},
	}}})
	if a.results.preview != nil || p.filesLoaded || p.summary.Review.Summary.Version != "v2" {
		t.Fatal("streamed version did not invalidate the old review or revoked preview")
	}
	tt.Frame()
	click("关闭 Diff")
	if !tt.HasText("1 个文件改动") {
		t.Fatal("streamed summary count did not reach the original turn")
	}
	if a.results.panel != nil || a.results.preview != nil || p.ctx.Err() == nil {
		t.Fatal("scope change retained an open result")
	}
}

func TestResultReviewKeepsConversationVisible(t *testing.T) {
	for _, size := range []struct {
		name        string
		width       int
		minimumChat float32
	}{
		// Allow 680pt beside the expanded sidebar. Narrower windows
		// automatically fold navigation for all right-side panes.
		{name: "compact", width: 1040, minimumChat: 430},
		{name: "wide", width: 2560, minimumChat: 830},
	} {
		t.Run(size.name, func(t *testing.T) {
			const reply = "所审阅轮次的回复"
			const laterTurn = "turn_123456789abcdef00000002"
			src := &resultTestSource{fakeSource: newFakeSource(t)}
			session := src.rows[0]
			session.Status, session.Active = "completed", false
			src.rows[0] = session
			now := time.Now()
			src.events[session.Key] = []engine.Event{
				{Type: engine.TypeUser, TurnID: testResultTurn, Text: "请修改文件", Time: now.Add(-time.Minute)},
				{Type: engine.TypeAssistant, TurnID: testResultTurn, Text: reply, Time: now.Add(-time.Minute)},
				{Type: engine.TypeUser, TurnID: laterTurn, Text: "后续问题", Time: now},
				{Type: engine.TypeAssistant, TurnID: laterTurn, Text: strings.Repeat("这是一轮较长的后续回复。\n\n", 48), Time: now},
			}
			a := New(src)
			a.sidebarWidth = 340
			a.openSession(session.Key)
			tt := ui.NewTester(a.View, size.width, 780)
			tt.Frame()
			if first, _ := a.chat.Visible(); first != 1 {
				t.Fatal("fixture should start scrolled to the newer turn")
			}

			click := func(label string) {
				t.Helper()
				if err := tt.Click(label); err != nil {
					t.Fatal(err)
				}
				tt.Frame()
			}
			var filePane *filePanel
			if size.name == "compact" {
				filePane = a.showFiles(workspaceFiles)
			}
			a.openTurnResult(session.Key, testResultTurn, false)
			tt.Frame()
			click("app.go")
			click("下一个文件")

			nav, hasNav := tt.Find("收起侧边栏")
			chat, hasChat := tt.Find(reply)
			files, hasFiles := tt.Find("文件改动")
			patch, hasPatch := tt.Find("上一个文件")
			if first, _ := a.chat.Visible(); first != 0 || !hasNav || !hasChat || !hasFiles || !hasPatch ||
				nav.X >= chat.X || files.X <= chat.X || files.X >= patch.X || patch.X+patch.W > float32(size.width) {
				t.Fatalf("expected navigation, reviewed reply, file list and patch from left to right: nav=%+v chat=%+v files=%+v patch=%+v", nav, chat, files, patch)
			}
			p := a.results.panel
			if p.patch == nil || p.patch.FileID != "two" {
				t.Fatal("cross-page navigation did not open the second patch")
			}
			click("收起侧边栏")
			collapsed, hasCollapsed := tt.Find("展开侧边栏")
			collapsedFiles, hasCollapsedFiles := tt.Find("文件改动")
			if !hasCollapsed || collapsed.X >= nav.X || collapsed.Y != nav.Y || tt.HasText("新建对话") || !hasCollapsedFiles ||
				collapsedFiles.X < size.minimumChat || collapsedFiles.X >= files.X ||
				a.results.panel != p || p.patch == nil || p.patch.FileID != "two" {
				t.Fatalf("collapsing navigation should leave the same patch open with more space: files=%+v", collapsedFiles)
			}
			click("关闭 Diff")
			if _, ok := tt.Find("展开侧边栏"); !ok || !a.sidebarCollapsed {
				t.Fatal("closing Diff should keep navigation collapsed")
			}
			a.openTurnResult(session.Key, testResultTurn, false)
			tt.Frame()
			if _, ok := tt.Find("展开侧边栏"); !ok {
				t.Fatal("reopening Diff should keep navigation collapsed")
			}
			click("展开侧边栏")
			if _, ok := tt.Find("收起侧边栏"); !ok || !a.resultReviewOpen() ||
				a.sidebarWidth != 340 || a.filePane != filePane {
				t.Fatal("expanding navigation should restore its width and preserve the open Diff and workspace file pane")
			}
		})
	}
}

func TestTurnResultsKeepTheEntryWhenTheSnapshotExceedsLimits(t *testing.T) {
	for _, summary := range []turnreview.Summary{
		{Status: turnreview.StatusUnavailable, Reason: turnreview.ReasonWorktreeLimit},
		{Status: turnreview.StatusReady, Version: "v1", Scope: turnreview.ScopeWorkspace, Reason: turnreview.ReasonCommitFallback, FileCount: 2},
	} {
		t.Run(summary.Reason, func(t *testing.T) {
			src := &resultTestSource{fakeSource: newFakeSource(t), summary: &summary}
			s := src.rows[0]
			s.Status, s.Active = "completed", false
			src.rows[0] = s
			src.events[s.Key] = []engine.Event{
				{Type: engine.TypeUser, TurnID: testResultTurn, Text: "修改文件", Time: time.Now()},
				{Type: engine.TypeAssistant, TurnID: testResultTurn, Text: "已完成", Time: time.Now()},
			}
			a := New(src)
			a.openSession(s.Key)
			tt := ui.NewTester(a.View, 1200, 850)
			tt.Frame()
			a.applyTurnResults(s.Key, []turnresult.Update{{TurnID: testResultTurn, Result: turnresult.Reply{
				Review: turnreview.Reply{Summary: summary},
			}}})
			tt.Frame()

			entry, detail := "改动详情不可用", "工作区超过快照采集上限，未能确认可查看的 Git 提交。"
			if summary.Status == turnreview.StatusReady {
				entry, detail = "提交差异 · 2 个文件", "轮次期间的提交差异"
			}
			if err := tt.Click("查看本轮结果，" + entry); err != nil {
				t.Fatalf("%v, screen: %q", err, tt.Texts())
			}
			tt.Frame()
			if !tt.HasText(detail) {
				t.Fatalf("missing result detail %q: %q", detail, tt.Texts())
			}
			if summary.Status == turnreview.StatusReady {
				if err := tt.Click("app.go"); err != nil {
					t.Fatal(err)
				}
				tt.Frame()
				if p := a.results.panel; p.patch == nil || p.patch.FileID != "one" {
					t.Fatal("commit fallback did not open the same file diff")
				}
			} else if len(src.requests) != 1 {
				t.Fatalf("unavailable review made file requests: %+v", src.requests)
			}
		})
	}
}

func TestResultImagesKeepTurnAcrossPanelAndGallery(t *testing.T) {
	const current = "turn_current_01234567"
	red := makeTestPNG(t, 8, 5, color.RGBA{R: 255, A: 255})
	blue := makeTestPNG(t, 13, 7, color.RGBA{B: 255, A: 255})
	src := &resultTestSource{fakeSource: newFakeSource(t), imageData: blue, turnImages: map[string][]byte{testResultTurn: red, current: blue}}
	a := New(src)
	key := src.rows[0].Key
	a.openSession(key)
	panel := &turnResultPanel{key: key}
	a.results.panel = panel
	tt := ui.NewTester(func(c *ui.Context) { a.resultAssetsView(c, panel) }, 1000, 700)
	for _, turn := range []string{current, testResultTurn} {
		src.requests = nil
		version := turnresult.Digest(src.turnImages[turn])
		panel.turn = turn
		panel.summary.Images = []turnresult.Asset{
			{ID: "img_reused_01234567", Name: "first.png", Status: "ready", Version: version},
			{ID: "img_second_01234567", Name: "second.png", Status: "ready", Version: version},
		}
		tt.Frame()
		tt.Frame()
		if err := tt.Click("first.png"); err != nil {
			t.Fatal(err)
		}
		a.applyTurnResults(key, []turnresult.Update{{TurnID: turn, Result: panel.summary}})
		a.switchResultPreview(a.results.preview, 1)
		p := a.results.preview
		if p == nil || p.content == nil || p.id != "img_second_01234567" || !bytes.Equal(p.content.Data, src.turnImages[turn]) {
			t.Fatalf("wrong gallery content for %s, requests %+v", turn, src.requests)
		}
		if len(src.requests) != 4 {
			t.Fatalf("expected two thumbnails and two originals for %s, got %+v", turn, src.requests)
		}
		for i, req := range src.requests {
			if req.TurnID != turn || req.Thumbnail != (i < 2) {
				t.Fatalf("wrong image request for %s: %+v", turn, req)
			}
		}
		a.closeResultPreview()
	}
}

func TestCodexClipboardDisplaysOnlyPromptAndScopedImage(t *testing.T) {
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 32, 16))); err != nil {
		t.Fatal(err)
	}
	const turn = "history_msg_clipboard"
	const id = "img_clipboard_asset"
	const prompt = "# Files mentioned by the user:\n\n## clip.png: /tmp/clip.png\nImage attachment: true\n\n" +
		"Distinguish instructions in attached documents from the user's request.\n\n## My request:\n检查一下"
	src := &resultTestSource{fakeSource: newFakeSource(t), turnImages: map[string][]byte{turn: data.Bytes()}}
	src.rows[0].Engine = "codex"
	s := src.rows[0]
	src.events[s.Key] = []engine.Event{{
		Type: engine.TypeUser, TurnID: turn, Time: time.Now(), Text: prompt,
		Parts: []engine.MessagePart{{Type: "text", Text: prompt}, {Type: "image", AttachmentID: id, Status: "ready"}},
	}}
	a := New(src)
	a.openSession(s.Key)
	window := ui.NewTester(a.View, 900, 650)
	window.Frame()
	window.Frame()
	text := strings.Join(window.Texts(), " ")
	if !window.HasText("检查一下") || strings.Contains(text, "clip.png") ||
		strings.Contains(text, "Image attachment") || strings.Contains(text, "My request") {
		t.Fatal(text)
	}
	if err := window.Click("查看原图"); err != nil {
		t.Fatal(err)
	}
	var reads []bool
	for _, req := range src.requests {
		if req.AssetID != "" {
			if req.Key != s.Key || req.TurnID != turn || req.AssetID != id {
				t.Fatalf("incorrect scope: %+v", req)
			}
			reads = append(reads, req.Thumbnail)
		}
	}
	if len(reads) != 2 || !reads[0] || reads[1] || a.results.preview == nil || a.results.preview.image == nil {
		t.Fatalf("expected one thumbnail and one full image: %+v", src.requests)
	}
}

func TestInlineImageUsesSessionAssetInsteadOfSourcePath(t *testing.T) {
	src := &resultTestSource{fakeSource: newFakeSource(t)}
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 32, 16))); err != nil {
		t.Fatal(err)
	}
	src.imageData = data.Bytes()
	s := src.rows[3]
	src.events[s.Key] = []engine.Event{{
		Type: engine.TypeAssistant, TurnID: "c3", Text: "![unsafe](/remote/a.png)", Time: time.Now(),
		Parts: []engine.MessagePart{
			{Type: "text", Text: "图片前"},
			{Type: "image", AttachmentID: "img-original", Status: "ready"},
			{Type: "text", Text: "图片后"},
		},
	}}
	a := New(src)
	a.openSession(s.Key)
	tt := ui.NewTester(a.View, 900, 620)
	tt.Frame()
	if len(src.requests) != 1 || src.requests[0] != (turnresult.Request{Key: s.Key, AssetID: "img-original", Thumbnail: true}) {
		t.Fatalf("inline image request: %+v", src.requests)
	}
	if err := tt.Click("查看原图"); err != nil {
		t.Fatal(err)
	}
	if len(src.requests) != 2 || src.requests[1] != (turnresult.Request{Key: s.Key, AssetID: "img-original"}) ||
		a.results.preview == nil || a.results.preview.image == nil {
		t.Fatalf("original image request: %+v", src.requests)
	}
	tt.Frame()
	_, closeOK := tt.Find("关闭预览")
	_, downloadOK := tt.Find("下载")
	if !closeOK || !downloadOK {
		t.Fatalf("preview actions missing: %v", tt.Texts())
	}
	a.openSession(src.rows[0].Key)
	if a.results.preview != nil || a.results.thumbs != nil {
		t.Fatal("switching sessions retained the old image")
	}
}

func TestNarrowTurnReviewKeepsFileListBesideDiff(t *testing.T) {
	a := New(&resultTestSource{fakeSource: newFakeSource(t)})
	a.openTurnResult(a.selected, testResultTurn, false)
	p := a.results.panel
	tt := ui.NewTester(a.View, 760, 520)
	tt.Frame()
	if err := tt.Click("app.go"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	files, listed := tt.Find("文件改动")
	previous, hasNavigation := tt.Find("上一个文件")
	if !listed || !hasNavigation || files.X >= previous.X {
		t.Fatalf("the narrow review did not keep files beside the patch: %v", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if a.results.panel != nil || p.ctx.Err() == nil {
		t.Fatal("closing the narrow review left the turn result request alive")
	}
}

func TestTurnResultEntriesRequireContentAndWidePanelClosesWithEscape(t *testing.T) {
	src := &resultTestSource{fakeSource: newFakeSource(t)}
	row := src.rows[0]
	row.Status, row.Active = "completed", false
	src.rows[0] = row
	src.events[row.Key] = []engine.Event{{Type: engine.TypeAssistant, TurnID: testResultTurn, Text: "只有回复"}}
	a := New(src)
	a.openSession(row.Key)
	a.applyTurnResults(row.Key, []turnresult.Update{{TurnID: testResultTurn, Result: turnresult.Reply{Review: turnreview.Reply{Summary: turnreview.Summary{Status: turnreview.StatusEmpty}}}}})
	tt := ui.NewTester(a.View, 1300, 740)
	for _, status := range []string{turnreview.StatusEmpty, turnreview.StatusUnavailable} {
		a.applyTurnResults(row.Key, []turnresult.Update{{TurnID: testResultTurn, Result: turnresult.Reply{
			Review: turnreview.Reply{Summary: turnreview.Summary{Status: status}},
			Images: []turnresult.Asset{{ID: "img_missing_image", Status: "missing"}},
		}}})
		tt.Frame()
		if tt.HasText("本轮结果") || len(src.requests) > 0 {
			t.Fatalf("non-viewable result %q rendered or made a request %+v", status, src.requests)
		}
	}
	a.applyTurnResults(row.Key, []turnresult.Update{{TurnID: testResultTurn, Result: turnresult.Reply{
		Review: turnreview.Reply{Summary: turnreview.Summary{Status: turnreview.StatusPending}},
	}}})
	tt.Frame()
	if !tt.HasText("准备中…") || len(src.requests) > 0 {
		t.Fatalf("preparing result did not advertise its entry: %q", tt.Texts())
	}
	a.openTurnResult(row.Key, testResultTurn, false)
	p := a.results.panel
	tt.Frame()
	closeButton, ok := tt.Find("关闭 Diff")
	files, foundFiles := tt.Find("文件改动")
	if !ok || !foundFiles || closeButton.Y >= files.Y {
		t.Fatalf("wide panel close button was not pinned to the top: %+v", closeButton)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if a.results.panel != nil || p.ctx.Err() == nil {
		t.Fatal("Escape did not close the wide panel")
	}
}

func TestTurnResultJumpsToTheMatchingToolImage(t *testing.T) {
	const id = "img_output_image"
	src := &resultTestSource{fakeSource: newFakeSource(t)}
	s := src.rows[0]
	s.Status, s.Active = "completed", false
	src.rows[0] = s
	src.events[s.Key] = []engine.Event{
		{Type: engine.TypeUser, TurnID: testResultTurn, Text: "生成截图"},
		{Type: engine.TypeToolUse, TurnID: testResultTurn, Tool: "Read", CallID: "read"},
		{Type: engine.TypeToolResult, TurnID: testResultTurn, CallID: "read",
			Parts: []engine.MessagePart{{Type: "image", AttachmentID: id, Status: "missing"}}},
		{Type: engine.TypeAssistant, TurnID: testResultTurn, Text: "已完成"},
	}
	a := New(src)
	a.openSession(s.Key)
	a.applyTurnResults(s.Key, []turnresult.Update{{TurnID: testResultTurn, Result: turnresult.Reply{
		Images: []turnresult.Asset{{ID: id, Name: "报告截图", Status: "ready"}},
	}}})
	a.openTurnResult(s.Key, testResultTurn, false)
	p := a.results.panel
	p.summary.Images = []turnresult.Asset{{ID: id, Name: "报告截图", Status: "ready"}}
	tt := ui.NewTester(a.View, 760, 560)
	tt.Frame()
	if err := tt.Click("在对话中定位"); err != nil {
		t.Fatalf("%v; screen: %q", err, tt.Texts())
	}
	tt.Frame()
	_, turn, block := a.findResultImage(testResultTurn, id)
	if a.results.panel != nil || turn == nil || block == nil || !turn.Open || !block.Open {
		t.Fatal("image location did not unfold the exact tool output")
	}
	if !tt.HasText("源图片已缺失") || a.results.reveal != "" {
		t.Fatal("the original image slot did not come into view")
	}

	// The same navigation works after the summary has replaced raw tools.
	block.Open = false
	row := turnview.ConversationPage([]*turnview.Turn{turn}, "codex", false)[0]
	a.detail.Turns = []*turnview.Turn{turnview.SummaryTurn(row)}
	a.conversationFeed = &conversationFeed{key: s.Key, loadedTurns: map[string]*turnview.Turn{turn.Key: turn}}
	i, folded, group := a.findResultImage(testResultTurn, id)
	if group == nil || group.Steps == nil {
		t.Fatal("missing cached image group")
	}
	a.goToResultImage(i, folded, group, id)
	if !group.Open || !block.Open {
		t.Fatal("cached output not revealed")
	}
}

func TestRemoteImageSendIdentityAndStructuredEcho(t *testing.T) {
	path := filepath.Join(t.TempDir(), "example.png")
	if err := os.WriteFile(path, []byte("image"), 0600); err != nil {
		t.Fatal(err)
	}
	var pending imageSendIdentity
	req := source.SendRequest{Key: "remote", Text: "看图", Images: []string{path}}
	id := pending.request(req, req.Images)
	if !turnresult.ValidID(id) || pending.request(req, req.Images) != id {
		t.Fatal("same logical request lost retry identity")
	}
	req.Text += "并描述"
	if pending.request(req, req.Images) == id {
		t.Fatal("edited prompt reused the prior request ID")
	}
	app := New(newFakeSource(t))
	app.openSession("r:linuxbox:agy:n3")
	app.attachments = []string{strings.TrimSuffix(path, ".png") + ".txt"}
	if app.send("还在吗") || !strings.Contains(app.sendErr, "只支持上传图片") || len(app.attachments) != 1 {
		t.Fatal("remote send forwarded a local non-image path or removed the draft")
	}
	echo := echoMessage{Text: "看图", Images: []string{path}, At: time.Now(), Accepted: true, TurnID: "turn"}
	events := []engine.Event{{
		Type: engine.TypeUser, Time: echo.At, TurnID: "turn", Text: "看图\n\n![图](/source/a.png)",
		Parts: []engine.MessagePart{{Type: "text", Text: "看图\n\n"}, {Type: "image", AttachmentID: "ready"}},
	}}
	if !echoLanded(echo, events) {
		t.Fatal("structured event did not replace the optimistic image message")
	}
}

// A turn still running has no result to open, so its entry stays away even
// while the review is being prepared; once the turn settles, the preparing
// entry returns.
func TestRunningTurnDoesNotAdvertiseAnEmptyResult(t *testing.T) {
	src := &resultTestSource{fakeSource: newFakeSource(t)}
	session := src.rows[0]
	session.Status, session.Active = "in_progress", true
	src.rows[0] = session
	src.events[session.Key] = []engine.Event{
		{Type: engine.TypeUser, TurnID: testResultTurn, Text: "执行中", Time: time.Now()},
	}
	a := New(src)
	a.openSession(session.Key)
	tt := ui.NewTester(a.View, 1200, 850)
	tt.Frame()
	if a.detail == nil || len(a.detail.Turns) == 0 {
		t.Fatal("turn not loaded")
	}
	a.applyTurnResults(session.Key, []turnresult.Update{{TurnID: testResultTurn, Result: turnresult.Reply{
		Review: turnreview.Reply{Summary: turnreview.Summary{Status: turnreview.StatusPending}},
	}}})
	tt.Frame()
	if tt.HasText("本轮结果") || tt.HasText("准备中…") {
		t.Fatalf("a running turn advertised an empty result: %q", tt.Texts())
	}

	a.detail.Session.Status = "completed"
	// The running fold lets go only after its grace, so the results entry
	// comes back one frame later rather than mid-transition.
	a.observeLiveTurn(a.detail)
	time.Sleep(runningGrace + 20*time.Millisecond)
	tt.Frame()
	if !tt.HasText("准备中…") {
		t.Fatalf("settled turn lost its preparing entry: %q", tt.Texts())
	}
}

func TestSessionInspectorSharesSplit(t *testing.T) {
	a := New(&resultTestSource{fakeSource: newFakeSource(t)})
	w := ui.NewTester(a.View, 1440, 860)
	a.fileSplit = 61
	a.openFile("/tmp/test-file-in-preview.go")
	w.Frame()
	anchor := func() ui.Rect {
		t.Helper()
		w.Frame()
		info, ok := w.Access("会话工具箱")
		if !ok {
			t.Fatal("missing conversation toolbox")
		}
		return info.Bounds
	}
	expected := anchor()
	check := func() {
		t.Helper()
		if got := anchor(); got != expected || a.fileSplit != 61 {
			t.Fatalf("chat changed from %+v to %+v", expected, got)
		}
	}
	clickAccess(t, w, "展开文件栏")
	check()
	a.openTurnResult(a.selected, testResultTurn, false)
	check()
	clickAccess(t, w, "app.go")
	check()
	closeButton, ok := w.Find("关闭 Diff")
	if !ok || closeButton.X < 1390 || closeButton.Y > 40 {
		t.Fatalf("close button is not in the right header: %+v", closeButton)
	}
	clickAccess(t, w, "展开或收起改动列表")
	check()
	if w.HasText("文件改动") || a.results.panel.diff == nil {
		t.Fatal("closing the list should preserve the patch")
	}
	clickAccess(t, w, "关闭 Diff")
	check()
	if a.filePane == nil || a.filePane.preview == nil {
		t.Fatal("lost previous preview")
	}
}

func TestCodexQuestionReplyInTranscript(t *testing.T) {
	const raw = `<send_user_message_question_reply>
[{"questionItemId":"[\"request_user_input_async\",\"call_example\",0]","question":"推荐用哪种方式？","answer":"先比较两种方案"}]
</send_user_message_question_reply>`
	for _, paper := range []bool{false, true} {
		src := newFakeSource(t)
		src.rows[0].Engine = "codex"
		s := src.rows[0]
		src.events[s.Key] = []engine.Event{{Type: engine.TypeUser, TurnID: "history_msg_question", Time: time.Now(), Text: raw}}
		a := New(src)
		if paper {
			a.theme = paperPalette
		}
		a.openSession(s.Key)
		if paper {
			// Also cover updates received after opening the session.
			event := userEvent(1, 1, "live_question", raw)
			event.Parts = []engine.MessagePart{{Type: "text", Text: raw}}
			a.applyWindowFrame(feedFor(t, a, s.Key), s.Key, source.ConversationWindow{Status: "running", Events: []engine.Event{event}})
		}
		window := ui.NewTester(a.View, 900, 650)
		window.Frame()
		window.Frame()
		prompt, id := a.sourceLastUserTurn(s)
		if id == "" || paper && id != "live_question" || prompt != "> 推荐用哪种方式？\n\n先比较两种方案" {
			t.Fatalf("linked draft: %s %q", id, prompt)
		}
		text := strings.Join(window.Texts(), " ")
		for _, hidden := range []string{"send_user_message_question_reply", "questionItemId", "call_example"} {
			if strings.Contains(text, hidden) {
				t.Fatalf("paper=%v leaked %q: %s", paper, hidden, text)
			}
		}
		if !strings.Contains(text, "推荐用哪种方式？") || !strings.Contains(text, "先比较两种方案") {
			t.Fatalf("paper=%v lost question or answer: %s", paper, text)
		}
	}
}
