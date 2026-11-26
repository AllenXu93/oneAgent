package view

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/turnresult"
	"github.com/AllenXu93/oneAgent/turnreview"
	"github.com/egoist/mygo/ui"
)

const testResultTurn = "turn_123456789abcdef12345678"

type resultTestSource struct {
	*fakeSource
	requests  []turnresult.Request
	imageData []byte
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
		res.Review.HasMore, res.Review.NextOffset = true, 1
	case req.Review.List:
		res.Review.Files = []turnreview.File{{ID: "two", Path: "second.go", Added: 1}}
		res.Review.NextOffset = 2
	case req.Review.FileID == "one":
		res.Review.Patch = &turnreview.Patch{FileID: "one", Text: "--- a/app.go\n+++ b/app.go\n@@ -1 +1 @@\n-old\n+new\n"}
	case req.AssetID == "report":
		res.Content = &turnresult.Content{Name: "report.txt", MIME: "text/plain", Data: []byte("report test")}
	default:
		res.Artifacts = []turnresult.Asset{{ID: "report", Name: "report.txt", Status: "ready", Size: 11}}
	}
	return res, nil
}

func (f *resultTestSource) TurnAttachment(_ context.Context, key, id string, thumbnail bool) (turnresult.Content, error) {
	f.requests = append(f.requests, turnresult.Request{Key: key, AssetID: id, Thumbnail: thumbnail})
	return turnresult.Content{Name: "image.png", MIME: "image/png", Data: f.imageData}, nil
}

func TestTurnResultsRequestsWholeTurnThenFilesThenOnePatch(t *testing.T) {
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
	if len(src.requests) != 0 {
		t.Fatal("render fetched an unopened turn")
	}
	if tt.HasText("本轮结果") {
		t.Fatal("unconfirmed turn showed an empty entry")
	}
	a.applyTurnResults(session.Key, []turnresult.Update{{
		TurnID: testResultTurn, Result: turnresult.Reply{Review: turnreview.Reply{
			Summary: turnreview.Summary{Status: turnreview.StatusReady, Version: "v1", FileCount: 2},
		}},
	}})
	tt.Frame()
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("%v; screen: %q", err, tt.Texts())
		}
		tt.Frame()
	}
	click("本轮结果")
	if len(src.requests) < 1 || src.requests[0] != (turnresult.Request{Key: session.Key, TurnID: testResultTurn}) {
		t.Fatalf("summary request: %+v", src.requests)
	}
	// Opening the panel loads the first page of files with the summary.
	click("加载更多文件")
	if len(src.requests) != 3 || !src.requests[1].Review.List || src.requests[1].Review.Offset != 0 ||
		src.requests[2].Review.Offset != 1 {
		t.Fatalf("file pagination requests: %+v", src.requests)
	}
	click("app.go")
	p := a.results.panel
	if len(src.requests) != 4 || src.requests[3].Review.FileID != "one" || src.requests[3].Review.Version != "v1" ||
		p.patch == nil || p.diff == nil || p.diff.Editable {
		t.Fatalf("per-file patch was not loaded as a read-only diff: %+v", src.requests)
	}
	click("返回文件清单")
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
	if !tt.HasText("1 个文件改动") {
		t.Fatal("streamed summary count did not reach the original turn")
	}
	click("关闭本轮结果")
	if a.results.panel != nil || a.results.preview != nil || p.ctx.Err() == nil {
		t.Fatal("scope change retained an open result")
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
	if err := tt.Click("查看图片"); err != nil {
		t.Fatal(err)
	}
	if len(src.requests) != 2 || src.requests[1] != (turnresult.Request{Key: s.Key, AssetID: "img-original"}) ||
		a.results.preview == nil || a.results.preview.image == nil {
		t.Fatalf("original image request: %+v", src.requests)
	}
	a.openSession(src.rows[0].Key)
	if a.results.preview != nil || a.results.thumbs != nil {
		t.Fatal("switching sessions retained the old image")
	}
}

func TestTurnResultsDrawerClosesWithEscapeAtNarrowWidth(t *testing.T) {
	a := New(&resultTestSource{fakeSource: newFakeSource(t)})
	a.openTurnResult(a.selected, testResultTurn, false)
	p := a.results.panel
	tt := ui.NewTester(a.View, 760, 520)
	tt.Frame()
	if _, ok := tt.Find("app.go"); !ok {
		t.Fatal("the result drawer did not open in the narrow window")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if a.results.panel != nil || p.ctx.Err() == nil {
		t.Fatal("closing the drawer left the turn result request alive")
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
	tt := ui.NewTester(a.View, 1300, 740)
	for _, status := range []string{turnreview.StatusEmpty, turnreview.StatusUnavailable} {
		a.applyTurnResults(row.Key, []turnresult.Update{{TurnID: testResultTurn, Result: turnresult.Reply{
			Review: turnreview.Reply{Summary: turnreview.Summary{Status: status}},
			Images: []turnresult.Asset{{ID: "img_missing_image", Status: "missing"}},
		}}})
		tt.Frame()
		if tt.HasText("本轮结果") || len(src.requests) > 0 {
			t.Fatalf("non-viewable result %q rendered or made a request", status)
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
	closeButton, ok := tt.Find("关闭本轮结果")
	tabs, foundTabs := tt.Find("文件")
	if !ok || !foundTabs || closeButton.Y > tabs.Y+tabs.H+52 {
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
