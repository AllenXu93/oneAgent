package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/internal/fakemodel"
)

// These tests run the real pi against internal/fakemodel. Set ONEAGENT_REAL_PI to the
// pi binary, with node on PATH. Nothing touches the user's pi directory.
type realPi struct {
	t       *testing.T
	bin     string
	env     []string
	cwd     string
	agent   string
	driver  Driver
	started int
}

func newRealPi(t *testing.T) *realPi {
	t.Helper()
	bin := os.Getenv("ONEAGENT_REAL_PI")
	if bin == "" {
		t.Skip("ONEAGENT_REAL_PI not set")
	}
	server := httptest.NewServer((&fakemodel.Server{}).Handler())
	t.Cleanup(server.Close)
	agent := t.TempDir()
	models := fmt.Sprintf(`{"providers":{"fake":{"baseUrl":%q,"api":"openai-completions","apiKey":"x","models":[{"id":"fake-model","name":"Fake","reasoning":false,"input":["text"],"contextWindow":200000,"maxTokens":4096}]}}}`, server.URL+"/v1")
	if err := os.WriteFile(filepath.Join(agent, "models.json"), []byte(models), 0600); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "PI_CODING_AGENT_DIR="+agent, "PI_OFFLINE=1", "PI_SKIP_VERSION_CHECK=1", "PI_TELEMETRY=0")
	d, err := Lookup("pi")
	if err != nil {
		t.Fatal(err)
	}
	return &realPi{t: t, bin: bin, env: env, cwd: t.TempDir(), agent: agent, driver: d}
}

func (p *realPi) request(prompt string) Request {
	return Request{Bin: p.bin, CWD: p.cwd, Env: p.env, Model: "fake/fake-model", Effort: "low", Prompt: prompt, Dir: p.t.TempDir()}
}

func (p *realPi) turn(req Request) (*outcome, *Turn) {
	p.t.Helper()
	o := &outcome{}
	turn, err := p.driver.Start(context.Background(), req, o.sink(nil))
	if err != nil {
		// A CLI's refusal can surface here or in the result, depending on when it came.
		o.result.Err = err
		return o, nil
	}
	o.turn = turn
	o.result = waitResult(p.t, turn)
	return o, turn
}

func TestRealPiTurnsResumeAndFiles(t *testing.T) {
	p := newRealPi(t)
	first, _ := p.turn(p.request("Reply with exactly the word PONG."))
	if first.result.Err != nil || first.result.Output != "PONG" {
		t.Fatalf("first = %+v", first.result)
	}
	if first.result.NativeID == "" || first.result.Model != "fake/fake-model" || first.result.Effort != "low" {
		t.Fatalf("first = %+v", first.result)
	}
	for _, e := range first.events {
		if e.Type == "user" {
			t.Fatalf("the driver must not record the user's own message: %+v", first.events)
		}
		if !json.Valid(e.Raw) {
			t.Fatalf("Raw = %q", e.Raw)
		}
	}

	req := p.request("Run the shell command: echo TOOL-OK. Then reply FINISHED.")
	req.Resume = first.result.NativeID
	second, _ := p.turn(req)
	if second.result.Err != nil || second.result.Output != "FINISHED" || second.result.NativeID != first.result.NativeID {
		t.Fatalf("second = %+v", second.result)
	}
	var toolOutput string
	for _, e := range second.events {
		if e.Type == "tool_result" {
			toolOutput = e.Output
		}
	}
	if !strings.Contains(toolOutput, "TOOL-OK") {
		t.Fatalf("events = %+v", second.events)
	}

	// The session file pi wrote reads back as the same conversation.
	files := piSessions{}
	found, err := files.Discover(filepath.Join(p.agent, "sessions"))
	if err != nil || len(found) != 1 || found[0].NativeID != first.result.NativeID {
		t.Fatalf("found = %+v, %v", found, err)
	}
	data, err := os.ReadFile(found[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	var meta SessionMeta
	var types []string
	for _, line := range strings.SplitAfter(string(data), "\n") {
		events, _ := files.ParseLine([]byte(line), &meta)
		for _, e := range events {
			types = append(types, e.Type)
		}
	}
	if got := strings.Join(types, " "); got != "user text user tool_use tool_result text" {
		t.Fatalf("types = %q", got)
	}
	if meta.CWD != p.cwd && meta.CWD != realPath(p.cwd) {
		t.Fatalf("cwd = %q, want %q", meta.CWD, p.cwd)
	}
}

func realPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

func TestRealPiRejectsUnknownSessionAndForks(t *testing.T) {
	p := newRealPi(t)
	req := p.request("Reply with exactly the word X.")
	req.Resume = "no-such-session"
	if o, _ := p.turn(req); !errors.Is(o.result.Err, ErrSessionInvalid) {
		t.Fatalf("unknown ID: %+v", o.result)
	}
	first, _ := p.turn(p.request("Reply with exactly the word ONE."))
	req = p.request("Reply with exactly the word TWO.")
	req.Resume, req.Fork = first.result.NativeID, true
	forked, _ := p.turn(req)
	if forked.result.Err != nil || forked.result.Output != "TWO" || forked.result.NativeID == first.result.NativeID {
		t.Fatalf("fork = %+v", forked.result)
	}
}

func TestRealPiSteersRunningTurn(t *testing.T) {
	p := newRealPi(t)
	o := &outcome{}
	seen := make(chan struct{})
	turn, err := p.driver.Start(context.Background(), p.request("Run the shell command: sleep 3. Then reply FIRST"), o.sink(func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		for _, e := range o.events {
			if e.Type == "tool_use" {
				select {
				case <-seen:
				default:
					close(seen)
				}
			}
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-seen:
	case <-time.After(20 * time.Second):
		t.Fatal("the tool never started")
	}
	if err = turn.Steer(context.Background(), "Reply with exactly the word STEERED"); err != nil {
		t.Fatal(err)
	}
	if result := waitResult(t, turn); result.Err != nil || result.Output != "STEERED" {
		t.Fatalf("result = %+v", result)
	}
}

func TestRealPiReportsProviderFailure(t *testing.T) {
	p := newRealPi(t)
	// pi retries a failing provider with growing delays, so this takes a while.
	o, _ := p.turn(p.request("fail now"))
	if o.result.Err == nil || !strings.Contains(o.result.Err.Error(), "boom") || o.result.Output != "" {
		t.Fatalf("result = %+v", o.result)
	}
}

func TestRealPiModels(t *testing.T) {
	p := newRealPi(t)
	catalog := p.driver.Models(context.Background(), p.bin, p.env)
	if catalog.Source != "cli" || len(catalog.Models) != 1 || catalog.Models[0].ID != "fake/fake-model" {
		t.Fatalf("catalog = %+v", catalog)
	}
	if m := catalog.Models[0]; m.Images || len(m.Efforts) != 1 || m.Efforts[0] != "off" {
		t.Fatalf("model = %+v", m)
	}
}

func TestRealPiCompact(t *testing.T) {
	p := newRealPi(t)
	// pi refuses a session too small to compact, so give it some bulk.
	filler := strings.Repeat("padding for the context ", 1700)
	first, _ := p.turn(p.request("Reply with exactly the word ONE. " + filler))
	for i := 0; i < 5; i++ {
		req := p.request("Reply with exactly the word NEXT. " + filler)
		req.Resume = first.result.NativeID
		if next, _ := p.turn(req); next.result.Err != nil {
			t.Fatal(next.result.Err)
		}
	}

	req := p.request("")
	req.Resume = first.result.NativeID
	o := &outcome{}
	turn, err := p.driver.(Compactor).Compact(context.Background(), req, o.sink(nil))
	if err != nil {
		t.Fatal(err)
	}
	result := waitResult(t, turn)
	if result.Err != nil || result.NativeID != first.result.NativeID {
		t.Fatalf("result = %+v", result)
	}
	var status []string
	for _, e := range o.events {
		if e.Type == TypeNotice {
			status = append(status, e.Text)
		}
	}
	if len(status) != 1 || !strings.HasPrefix(status[0], "compacted: ") {
		t.Fatalf("events = %+v", o.events)
	}
	// The file pi wrote has the compaction entry.
	found, _ := piSessions{}.Discover(filepath.Join(p.agent, "sessions"))
	data, err := os.ReadFile(found[0].Path)
	if err != nil || !strings.Contains(string(data), `"type":"compaction"`) {
		t.Fatalf("no compaction entry in the session file (%v)", err)
	}
	t.Log(status[0])

	// A session that does not exist is refused, and the ID is condemned.
	req.Resume = "no-such-session"
	if _, err = p.driver.(Compactor).Compact(context.Background(), req, Sink{}); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("unknown session: %v", err)
	}
}
