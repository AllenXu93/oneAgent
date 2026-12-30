package engine

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

const testPNG = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAusB9Wl6l9sAAAAASUVORK5CYII="

func TestNativeImageInputsSurviveTrim(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	uri := "data:image/png;base64," + testPNG
	path, err := SaveImageDataURI(uri)
	if err != nil {
		t.Fatal(err)
	}
	image := `{"type":"input_image","image_url":"` + uri + `"}`
	for _, text := range []string{"look at this", ""} {
		raw := `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"` + text + `"},` + image + `]}}`
		events, _ := (codexSessions{}).ParseLine([]byte(raw), &SessionMeta{})
		if len(events) != 1 || events[0].Type != TypeUser {
			t.Fatalf("image input disappeared: %+v", events)
		}
		got := Trim(events[0]).Text
		if !strings.Contains(got, path) || !strings.Contains(got, text) || strings.Contains(got, "base64") {
			t.Fatalf("trimmed message = %q", got)
		}
	}
	data, err := os.ReadFile(path)
	want, _ := base64.StdEncoding.DecodeString(testPNG)
	if err != nil || !bytes.Equal(data, want) {
		t.Fatalf("cached image = %d bytes, %v", len(data), err)
	}
	again, err := SaveImageDataURI(uri)
	if err != nil || again != path {
		t.Fatalf("repeated image = %q, %v", again, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("image permissions: %v, %v", info, err)
	}
}

func TestSaveImageRestoresModifiedContentAddressedFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	data, err := base64.StdEncoding.DecodeString(testPNG)
	if err != nil {
		t.Fatal(err)
	}
	path, err := SaveImage(data, "image/png")
	if err != nil {
		t.Fatal(err)
	}
	// Equal length also catches caches that only check size or the digest in the name.
	if err := os.WriteFile(path, bytes.Repeat([]byte{0}, len(data)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveImage(data, "image/png"); err != nil {
		t.Fatal(err)
	}
	restored, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(restored, data) {
		t.Fatalf("cached image differs from the saved original: %v", err)
	}
}

func TestClaudeAndPiImageInputs(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	source := `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + testPNG + `"}}`
	rows := []struct {
		files SessionFiles
		row   string
	}{
		{claudeSessions{}, `{"type":"user","message":{"content":[{"type":"text","text":"look"},` + source + `]}}`},
		{claudeSessions{}, `{"type":"user","message":{"content":[` + source + `,{"type":"text","text":"look"}]}}`},
		{piSessions{}, `{"type":"message","message":{"role":"user","content":[{"type":"text","text":"look"},{"type":"image","mimeType":"image/png","data":"` + testPNG + `"}]}}`},
	}
	for _, tc := range rows {
		events, _ := tc.files.ParseLine([]byte(tc.row), &SessionMeta{})
		if len(events) != 1 || events[0].Type != TypeUser || !strings.Contains(events[0].Text, "![图片]") || !strings.Contains(events[0].Text, "look") {
			t.Fatalf("%T: %+v", tc.files, events)
		}
	}
}

func TestToolMediaAndFilesSurviveTrim(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	raw := json.RawMessage(`{"content":[{"type":"text","text":"created"},{"type":"image","mimeType":"image/png","data":"` + testPNG + `"},{"type":"resource_link","name":"report.pdf","uri":"file:///tmp/report.pdf"}]}`)
	text := Trim(Event{Type: TypeToolResult, Output: flexibleText(raw)}).Output
	if !strings.Contains(text, "created") || !strings.Contains(text, "![图片]") || !strings.Contains(text, "report.pdf") || strings.Contains(text, testPNG) {
		t.Fatal(text)
	}
	direct, _ := json.Marshal(`{"image_url":"data:image/png;base64,` + testPNG + `"}`)
	if text := flexibleText(direct); !strings.Contains(text, "![图片]") || strings.Contains(text, testPNG) {
		t.Fatal(text)
	}
	wrapped, _ := json.Marshal(string(raw))
	if flexibleText(wrapped) != flexibleText(raw) {
		t.Fatal("JSON-wrapped MCP output lost its media")
	}
}

func TestCodexLiveGeneratedFiles(t *testing.T) {
	var got []Event
	ct := &codexTurn{sink: Sink{Event: func(e Event) { got = append(got, e) }}, threadID: "t", turnID: "u", ready: true}
	for _, item := range []string{
		`{"id":"image","type":"imageGeneration","savedPath":"/tmp/output.png","status":"completed"}`,
		`{"id":"patch","type":"fileChange","changes":[{"path":"main.go","kind":{"type":"add"},"diff":"code"}],"status":"completed"}`,
		`{"id":"dynamic","type":"dynamicToolCall","tool":"draw","status":"completed","contentItems":[{"type":"inputImage","imageUrl":"/tmp/dynamic.png"}]}`,
	} {
		ct.notify(codexNotification{method: "item/completed", params: json.RawMessage(`{"threadId":"t","turnId":"u","item":` + item + `}`)})
	}
	if len(got) != 4 || got[0].Type != TypeAssistant || !strings.Contains(got[0].Text, "output.png") || got[1].Type != TypeToolUse || !strings.Contains(string(got[1].Input), "main.go") || !strings.Contains(got[3].Output, "dynamic.png") {
		t.Fatalf("events: %+v", got)
	}
}

func TestCodexRolloutRestoresGeneratedImageFromExtension(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	line := []byte(`{"timestamp":"2026-12-13T16:43:46Z","type":"event_msg","payload":{
		"type":"item_completed","thread_id":"thread","turn_id":"turn","item":{
			"type":"Extension","kind":"image_gen.generation","status":"completed",
			"savedPath":"/gone/image.png","result":"` + testPNG + `"}}}`)
	if !CodexRolloutNeedsReplay(line, 4) || CodexRolloutNeedsReplay(line, CodexRolloutVersion) {
		t.Fatal("expected only older collectors to replay the generation")
	}
	f := codexSessions{}
	events, _ := f.ParseLine(line, &SessionMeta{NativeID: "thread"})
	if len(events) != 1 || events[0].Type != TypeAssistant {
		t.Fatalf("generated image events = %+v", events)
	}
	_, sources := MessageParts(events[0].Text)
	if len(sources) != 1 || sources[0].Source == "/gone/image.png" {
		t.Fatalf("generated image sources = %+v", sources)
	}
	want, _ := base64.StdEncoding.DecodeString(testPNG)
	got, err := os.ReadFile(sources[0].Source)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("cached image = %d bytes, %v", len(got), err)
	}
	if events, _ = f.ParseLine(line, &SessionMeta{NativeID: "other"}); len(events) != 0 {
		t.Fatalf("copied image from a different thread: %+v", events)
	}
}

func TestMessagePartsDoNotTreatCodeAsAnAttachment(t *testing.T) {
	text := "inline `![example](a.png)`\n\n```md\n![example](b.png)\n```\n\n![shown](c.png)\n\nrest"
	parts, images := MessageParts(text)
	if len(parts) != 3 || len(images) != 1 || images[0].Source != "c.png" || images[0].Alt != "shown" ||
		!strings.Contains(parts[0].Text, "![example](a.png)") || !strings.Contains(parts[0].Text, "![example](b.png)") ||
		!strings.Contains(parts[2].Text, "rest") {
		t.Fatalf("parts: %+v; sources: %+v", parts, images)
	}
}

func TestMessagePartsRetainsAltText(t *testing.T) {
	text := "![Before](latest.png) ![After](<file:///tmp/my latest.png>) ![](empty.png) [图片无法读取]"
	_, images := MessageParts(text)
	if len(images) != 4 {
		t.Fatalf("expected 4 images, got %+v", images)
	}
	want := []struct{ alt, src string }{
		{"Before", "latest.png"},
		{"After", "file:///tmp/my latest.png"},
		{"", "empty.png"},
		{"", ""},
	}
	for i, w := range want {
		if images[i].Alt != w.alt || images[i].Source != w.src {
			t.Fatalf("image[%d] = %+v, want alt=%q src=%q", i, images[i], w.alt, w.src)
		}
	}
}

func TestCodexAnnotatedImagesAndInputFiles(t *testing.T) {
	if got := CodexTitle("# Files mentioned by the user:\n\n## notes.md: /tmp/notes.md\n\n## My request:\n"); got != "notes.md" {
		t.Fatal(got)
	}
	if !CodexRolloutNeedsReplay([]byte(`[{"type":"input_text","text":"<image>"},{"type":"input_image"},{"type":"input_text","text":"</image>"}]`), 5) {
		t.Fatal("plain image tags need replay")
	}
	t.Setenv("HOME", t.TempDir())
	line := []byte(`{"type":"response_item","payload":{"type":"message","role":"user","content":[
		{"type":"input_text","text":"before"},
		{"type":"input_text","text":"<image name=[Image #1] path=/wrong.png>"},
		{"type":"input_image","image_url":"data:image/png;base64,` + testPNG + `"},
		{"type":"input_text","text":"</image>"},
		{"type":"input_text","text":"after"},
		{"type":"input_file","filename":"quote.pdf","file_data":"data:application/pdf;base64,SECRET"}
	]}}`)
	if !CodexRolloutNeedsReplay(line, 5) || CodexRolloutNeedsReplay(line, CodexRolloutVersion) {
		t.Fatal("incorrect rollout migration")
	}
	ev, _ := (codexSessions{}).ParseLine(line, &SessionMeta{})
	if len(ev) != 1 {
		t.Fatal(ev)
	}
	text := ev[0].Text
	parts, images := MessageParts(text)
	if len(parts) != 3 || len(images) != 1 || !strings.Contains(parts[0].Text, "before") || !strings.Contains(parts[2].Text, "after") || !strings.Contains(text, "quote.pdf") || strings.Contains(text, "SECRET") || strings.Contains(text, "wrong.png") || strings.Contains(text, "</image>") {
		t.Fatal(text, parts)
	}
	if got := codexMessageText(json.RawMessage(`[{"type":"input_text","text":"<image>"},{"type":"input_text","text":"example"},{"type":"input_text","text":"</image>"}]`)); got != "<image>example</image>" {
		t.Fatal(got)
	}
}

func TestNativeMediaBlocksAcrossDrivers(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, tc := range []struct {
		driver                SessionFiles
		input, role, expected string
	}{
		{grokSessions{}, `{"type":"user","content":[{"type":"text","text":"first"},{"type":"image_url","image_url":{"url":"data:image/png;base64,` + testPNG + `"}},{"type":"text","text":"last"}]}`, TypeUser, "![图片]"},
		{claudeSessions{}, `{"type":"user","message":{"content":[{"type":"text","text":"first"},{"type":"document","title":"paper.pdf","source":{"type":"base64","data":"SECRET","media_type":"application/pdf"}},{"type":"text","text":"last"}]}}`, TypeUser, "paper.pdf"},
		{piSessions{}, `{"type":"message","message":{"role":"assistant","content":[{"type":"image","mimeType":"image/png","data":"` + testPNG + `"}]}}`, TypeAssistant, "![图片]"},
		{claudeSessions{}, `{"type":"user","message":{"content":[{"type":"tool_result","content":[{"type":"resource","resource":{"uri":"file:///tmp/file.pdf","mimeType":"application/pdf","blob":"SECRET"}}]}]}}`, TypeToolResult, "[file.pdf](<file:///tmp/file.pdf>)"},
	} {
		got, _ := tc.driver.ParseLine([]byte(tc.input), &SessionMeta{})
		if len(got) != 1 || got[0].Type != tc.role {
			t.Fatalf("%T: %+v", tc.driver, got)
		}
		text := got[0].MediaText()
		if !strings.Contains(text, tc.expected) || strings.Contains(text, "SECRET") || strings.Contains(text, testPNG) {
			t.Fatalf("%T: %q", tc.driver, text)
		}
		if tc.role == TypeUser && (!strings.HasPrefix(text, "first") || !strings.HasSuffix(text, "last")) {
			t.Fatal(text)
		}
	}
}

func TestClaudeSendsNativeImageBlocks(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path, err := SaveImageDataURI("data:image/png;base64," + testPNG)
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, claudeForTest(t), "ok")
	req := h.request(true)
	req.Prompt, req.Images = "look", []string{path, path}
	if o := h.run(req); o.result.Err != nil {
		t.Fatal(o.result.Err)
	}
	raw := h.logged()
	if strings.Count(raw, testPNG) != 2 || !strings.Contains(raw, `"media_type":"image/png"`) || strings.Contains(raw, path) {
		t.Fatalf("native input: %s", raw)
	}
}

func TestClaudeLiveMedia(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	events, _ := new(claudeParser).Feed([]byte(`{"type":"assistant","message":{"content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + testPNG + `"}},{"type":"document","title":"notes.pdf","source":{"type":"base64","data":"SECRET"}}]}}`))
	if len(events) != 2 || !strings.Contains(events[0].Text, "![图片]") || !strings.Contains(events[1].Text, "notes.pdf") || strings.Contains(events[1].Text, "SECRET") {
		t.Fatal(events)
	}
}
