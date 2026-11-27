package engine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func piDriverForTest(t *testing.T) Driver {
	t.Helper()
	d, err := Lookup("pi")
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestPiArguments(t *testing.T) {
	h := newHarness(t, piDriverForTest(t), "ok")
	req := h.request(false)
	req.Model, req.SystemPrompt, req.NoTools = "fake/m", "be brief", true
	req.Resume, req.Fork = "old-session", true
	if o := h.run(req); o.result.Err != nil {
		t.Fatal(o.result.Err)
	}
	args := h.logged()
	for _, want := range []string{"--mode", "rpc", "--fork", "old-session", "--model", "fake/m", "--thinking", "high", "--system-prompt", "be brief", "--no-tools", "--no-extensions", "--no-skills", "--no-context-files", "--session-dir"} {
		if !strings.Contains(args, want) {
			t.Fatalf("%q missing from:\n%s", want, args)
		}
	}
	if strings.Contains(args, `"--session"`) {
		t.Fatalf("a fork must not also resume:\n%s", args)
	}
}

// A new pi session takes the name; a resumed one keeps the name it has.
func TestPiSessionName(t *testing.T) {
	h := newHarness(t, piDriverForTest(t), "ok")
	req := h.request(false)
	req.Name = "fix login"
	if o := h.run(req); o.result.Err != nil {
		t.Fatal(o.result.Err)
	}
	args := h.logged()
	if !strings.Contains(args, `"--name"`) || !strings.Contains(args, "fix login") {
		t.Fatalf("name missing from:\n%s", args)
	}

	h = newHarness(t, piDriverForTest(t), "ok")
	req = h.request(false)
	req.Name, req.Model, req.SystemPrompt, req.NoTools = "fix login", "fake/m", "be brief", true
	req.Resume = "old-session"
	if o := h.run(req); o.result.Err != nil {
		t.Fatal(o.result.Err)
	}
	if args = h.logged(); strings.Contains(args, `"--name"`) {
		t.Fatalf("a resumed session was renamed:\n%s", args)
	}
}

// A prompt that pi's extensions consumed starts no run, so nothing will settle.
func TestPiHandledPromptEndsTheTurn(t *testing.T) {
	h := newHarness(t, piDriverForTest(t), "handled")
	o := h.run(h.request(false))
	if o.result.Err != nil || o.result.Output != "" {
		t.Fatalf("result = %+v", o.result)
	}
}

func TestPiSteerReachesARunningTurn(t *testing.T) {
	h := newHarness(t, piDriverForTest(t), "hold")
	o := &outcome{}
	seen := make(chan struct{}, 1)
	turn, err := h.driver.Start(context.Background(), h.request(false), o.sink(func() {
		select {
		case seen <- struct{}{}:
		default:
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	<-seen
	if err = turn.Steer(context.Background(), "change course"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.logged(), `"type":"steer"`) {
		t.Fatalf("log:\n%s", h.logged())
	}
	if err = os.WriteFile(h.gate, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if result := waitResult(t, turn); result.Err != nil || result.Output != fakeReply {
		t.Fatalf("result = %+v", result)
	}
	if err = turn.Steer(context.Background(), "late"); err == nil {
		t.Fatal("steering a finished turn succeeded")
	}
}

func TestPiImages(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.png")
	if err := os.WriteFile(path, []byte("png"), 0600); err != nil {
		t.Fatal(err)
	}
	images, err := inlineImages("pi", []string{path})
	if err != nil || len(images) != 1 || images[0]["mimeType"] != "image/png" || images[0]["data"] != "cG5n" {
		t.Fatalf("images = %v, %v", images, err)
	}
	if _, err = inlineImages("pi", []string{filepath.Join(dir, "a.txt")}); err == nil {
		t.Fatal("text file accepted as an image")
	}
}

// The session reader follows the file, branches included, and keeps only the conversation.
func TestPiSessionReaderKeepsOnlyTheConversation(t *testing.T) {
	var meta SessionMeta
	lines := []string{
		`{"type":"session","id":"x","timestamp":"2024-01-01T10:00:00Z","cwd":"/work"}`,
		`{"type":"thinking_level_change","thinkingLevel":"high"}`,
		`{"type":"message","message":{"role":"system","content":"s"}}`,
		`{"type":"custom","customType":"x","data":{}}`,
		`{"type":"label","targetId":"a","label":"l"}`,
		`{"type":"message","timestamp":"2024-01-01T10:00:01Z","message":{"role":"user","content":"plain string"}}`,
		`{"type":"message","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hm"},{"type":"text","text":"a"},{"type":"toolCall","id":"t","name":"read","arguments":{"path":"f"}}]}}`,
		`{"type":"message","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"429"}}`,
		`{"type":"message","message":{"role":"toolResult","toolCallId":"t","toolName":"read","content":[{"type":"text","text":"body"}]}}`,
	}
	var got []string
	for _, line := range lines {
		events, _ := piSessions{}.ParseLine([]byte(line), &meta)
		for _, e := range events {
			got = append(got, e.Type)
		}
	}
	if want := "user thinking assistant tool_use error tool_result"; strings.Join(got, " ") != want {
		t.Fatalf("types = %v, want %s", got, want)
	}
	if meta.CWD != "/work" {
		t.Fatalf("meta = %+v", meta)
	}
}

// A fork's source is not its own session, even if pi does not say what is.
func TestPiForkWithoutAnIDNeverReportsItsSource(t *testing.T) {
	h := newHarness(t, piDriverForTest(t), "noid")
	req := h.request(false)
	req.Resume, req.Fork = "old-session", true
	o := h.run(req)
	if o.result.Err != nil || o.result.NativeID != "" || slices.Contains(o.natives, "old-session") {
		t.Fatalf("result = %+v, natives = %q", o.result, o.natives)
	}
}

// A worker that died before saving a fork's ID leaves the next one to ask for it, or the
// next turn would branch from the source again and lose this one.
func TestPiAdoptedForkReportsItsOwnID(t *testing.T) {
	d := piDriverForTest(t)
	h := newHarness(t, d, "hold")
	req := h.request(true)
	req.Resume, req.Fork = "old-session", true
	seen := make(chan struct{})
	first := &outcome{}
	turn, err := d.Start(context.Background(), req, first.sink(func() {
		select {
		case <-seen:
		default:
			close(seen)
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	<-seen
	first.mu.Lock()
	procs := slices.Clone(first.procs)
	first.mu.Unlock()
	req.Adopt = &procs[0]
	second := &outcome{}
	adopted, err := d.Start(context.Background(), req, second.sink(nil))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(h.gate, nil, 0600); err != nil {
		t.Fatal(err)
	}
	result := waitResult(t, adopted)
	waitResult(t, turn)
	if result.Err != nil || result.NativeID != fakeForkID {
		t.Fatalf("result = %+v", result)
	}
	second.mu.Lock()
	defer second.mu.Unlock()
	if !slices.Contains(second.natives, fakeForkID) {
		t.Fatalf("natives = %q", second.natives)
	}
}

// Every assistant message is one model call, and pi writes the call's tokens and
// response id on it; a call that produced no content of its own still counts.
func TestPiSessionUsageComesFromEachCall(t *testing.T) {
	var meta SessionMeta
	lines := []string{
		`{"type":"session","timestamp":"2024-01-01T10:00:00Z","cwd":"/work"}`,
		`{"type":"message","timestamp":"2024-01-01T10:00:01Z","message":{"role":"assistant","provider":"boss","model":"muses/glm-5.3","responseId":"resp-1","usage":{"input":100,"output":20,"cacheRead":7,"cacheWrite":3},"content":[{"type":"text","text":"hi"}]}}`,
		`{"type":"message","timestamp":"2024-01-01T10:00:02Z","message":{"role":"assistant","model":"muses/glm-5.3","responseId":"resp-2","usage":{"input":40,"output":5,"cacheRead":0,"cacheWrite":0},"content":[]}}`,
	}
	var got []Event
	for _, line := range lines {
		events, _ := piSessions{}.ParseLine([]byte(line), &meta)
		got = append(got, events...)
	}
	if len(got) != 2 {
		t.Fatalf("events = %+v", got)
	}
	want := TokenUsage{Model: "muses/glm-5.3", Input: 100, Output: 20, CacheRead: 7, CacheWrite: 3}
	if got[0].Type != TypeAssistant || got[0].Usage == nil || *got[0].Usage != want || got[0].UsageID != "resp-1" {
		t.Fatalf("first event = %+v, usage = %+v", got[0], got[0].Usage)
	}
	if got[1].Type != TypeUsage || got[1].Usage == nil || got[1].Usage.Input != 40 || got[1].UsageID != "resp-2" {
		t.Fatalf("second event = %+v, usage = %+v", got[1], got[1].Usage)
	}
}
