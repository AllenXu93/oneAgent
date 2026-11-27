package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// A driver joins this contract by adding a fixture. A registered driver without one
// fails the test, so a new CLI cannot skip it.
type fixture struct {
	model     string // what Result.Model should say, empty when the CLI does not report one
	rejects   bool   // the CLI's refusal of a resumed ID is recognized
	takeover  bool
	session   map[string]string // sample session files, by path relative to the root
	sessionID string
	types     string // the event types the sample gives
}

var fixtures = map[string]fixture{
	"claude": {
		model: fakeModel, rejects: true, takeover: true, sessionID: "c1", types: "user assistant",
		session: map[string]string{"projects/p/c1.jsonl": `{"type":"user","timestamp":"2024-01-01T10:00:00Z","cwd":"/work","message":{"content":"hello"}}
{"type":"assistant","timestamp":"2024-01-01T10:00:01Z","message":{"content":[{"type":"text","text":"hi"}]}}
`},
	},
	"codex": {
		model: fakeModel, rejects: true, takeover: true, sessionID: "019a0000-0000-7000-8000-000000000001", types: "user assistant",
		session: map[string]string{"sessions/2024/01/01/rollout-2024-019a0000-0000-7000-8000-000000000001.jsonl": `{"timestamp":"2024-01-01T10:00:00Z","type":"session_meta","payload":{"cwd":"/work"}}
{"timestamp":"2024-01-01T10:00:01Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"text":"hello"}]}}
{"timestamp":"2024-01-01T10:00:02Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"text":"hi"}]}}
`},
	},
	"pi": {
		model: "fake/" + fakeModel, rejects: true, takeover: true, sessionID: "pi-1", types: "user assistant tool_use tool_result assistant",
		session: map[string]string{"--work--/2024-01-01T10-00-00-000Z_pi-1.jsonl": `{"type":"session","version":3,"id":"pi-1","timestamp":"2024-01-01T10:00:00.000Z","cwd":"/work"}
{"type":"model_change","id":"a","parentId":null,"timestamp":"2024-01-01T10:00:00.100Z","provider":"fake","modelId":"m"}
{"type":"message","id":"b","parentId":"a","timestamp":"2024-01-01T10:00:00.200Z","message":{"role":"system","content":"","sections":{"preamble":"x"}}}
{"type":"message","id":"c","parentId":"b","timestamp":"2024-01-01T10:00:01.000Z","message":{"role":"user","content":[{"type":"text","text":"hello"}]}}
{"type":"message","id":"d","parentId":"c","timestamp":"2024-01-01T10:00:02.000Z","message":{"role":"assistant","content":[{"type":"text","text":"let me look"},{"type":"toolCall","id":"t1","name":"bash","arguments":{"command":"ls"}}],"stopReason":"toolUse"}}
{"type":"message","id":"e","parentId":"d","timestamp":"2024-01-01T10:00:03.000Z","message":{"role":"toolResult","toolCallId":"t1","toolName":"bash","content":[{"type":"text","text":"files"}]}}
{"type":"usage","id":"f","parentId":"e","timestamp":"2024-01-01T10:00:03.500Z","kind":"cache_warm","usage":{}}
{"type":"message","id":"g","parentId":"f","timestamp":"2024-01-01T10:00:04.000Z","message":{"role":"assistant","content":[{"type":"text","text":"done"}],"stopReason":"stop"}}
`},
	},
	"agy": {
		model: fakeModel, takeover: true, sessionID: "a1", types: "user assistant",
		session: map[string]string{"brain/a1/.system_generated/logs/transcript.jsonl": `{"source":"USER_EXPLICIT","created_at":"2024-01-01T10:00:00Z","content":"hello"}
{"source":"MODEL","created_at":"2024-01-01T10:00:01Z","content":"hi"}
`},
	},
	"grok": {
		model: fakeModel, rejects: true, takeover: true, sessionID: "g1", types: "user assistant",
		session: map[string]string{"sessions/%2Fwork/g1/chat_history.jsonl": `{"type":"user","content":[{"type":"text","text":"hello"}]}
{"type":"assistant","content":"hi","model_id":"grok-4.7"}
`},
	},
}

func TestMain(m *testing.M) {
	if kind := os.Getenv("FAKE_CLI"); kind != "" {
		if run := fakeCLIs[kind]; run != nil {
			run()
		} else if slices.Contains(os.Args, "--version") {
			os.Stdout.WriteString("fake 1.2.3\nmore\n")
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// harness runs one fake CLI.
type harness struct {
	t      *testing.T
	driver Driver
	log    string
	gate   string
	cwd    string
	env    []string
}

func newHarness(t *testing.T, d Driver, mode string) *harness {
	t.Helper()
	root := t.TempDir()
	h := &harness{t: t, driver: d, log: filepath.Join(root, "log"), gate: filepath.Join(root, "gate"), cwd: t.TempDir()}
	h.env = append(os.Environ(), "FAKE_CLI="+d.ID(), "FAKE_MODE="+mode, "FAKE_LOG="+h.log, "FAKE_GATE="+h.gate)
	return h
}

func (h *harness) request(managed bool) Request {
	h.t.Helper()
	bin, err := os.Executable()
	if err != nil {
		h.t.Fatal(err)
	}
	req := Request{Bin: bin, CWD: h.cwd, Env: h.env, Prompt: "hello", Effort: "high"}
	if managed {
		req.Dir = h.t.TempDir()
	}
	return req
}

func (h *harness) logged() string {
	data, _ := os.ReadFile(h.log)
	return string(data)
}

// outcome is what a host sees of one turn.
type outcome struct {
	mu      sync.Mutex // the takeover test reads a turn that is still running
	result  Result
	turn    *Turn
	events  []Event
	natives []string
	procs   []Proc
}

func (o *outcome) sink(onEvent func()) Sink {
	return Sink{
		Event: func(e Event) {
			o.mu.Lock()
			o.events = append(o.events, e)
			o.mu.Unlock()
			if onEvent != nil {
				onEvent()
			}
		},
		NativeID: func(id string) {
			o.mu.Lock()
			defer o.mu.Unlock()
			o.natives = append(o.natives, id)
		},
		Proc: func(p Proc) {
			o.mu.Lock()
			defer o.mu.Unlock()
			o.procs = append(o.procs, p)
		},
	}
}

func waitResult(t *testing.T, turn *Turn) Result {
	t.Helper()
	select {
	case result := <-turn.Done:
		return result
	case <-time.After(30 * time.Second):
		t.Fatal("turn did not finish")
		return Result{}
	}
}

// run gives an error from Start as Result.Err: a CLI's failure can surface either way,
// depending on whether it came before the turn began.
func (h *harness) run(req Request) *outcome {
	h.t.Helper()
	o := &outcome{}
	turn, err := h.driver.Start(context.Background(), req, o.sink(nil))
	if err != nil {
		o.result.Err = err
		return o
	}
	o.turn = turn
	o.result = waitResult(h.t, turn)
	return o
}

func (o *outcome) hasText(text string) bool {
	return slices.ContainsFunc(o.events, func(e Event) bool { return e.Type == TypeAssistant && e.Text == text })
}

// TestContract runs one table against every registered driver, attached and managed.
func TestContract(t *testing.T) {
	cases := []struct {
		name   string
		mode   string
		resume string
		check  func(t *testing.T, f fixture, h *harness, o *outcome)
	}{
		{name: "start", mode: "ok", check: func(t *testing.T, f fixture, h *harness, o *outcome) {
			if o.result.Err != nil {
				t.Fatal(o.result.Err)
			}
			if o.result.Output != fakeReply {
				t.Fatalf("Output = %q, want only the terminal result", o.result.Output)
			}
			if o.result.NativeID != fakeNewID || !slices.Contains(o.natives, fakeNewID) {
				t.Fatalf("NativeID = %q, sink got %q", o.result.NativeID, o.natives)
			}
			if o.result.Model != f.model {
				t.Fatalf("Model = %q, want %q", o.result.Model, f.model)
			}
			if o.result.Effort != "high" {
				t.Fatalf("Effort = %q", o.result.Effort)
			}
			if !o.hasText(fakeProcess) {
				t.Fatalf("events = %+v", o.events)
			}
			for _, event := range o.events {
				// A synthesized event has no one line to point at, so Raw is empty.
				if len(event.Raw) > 0 && !json.Valid(event.Raw) {
					t.Fatalf("Raw = %q", event.Raw)
				}
				data, _ := json.Marshal(event)
				event.Raw = nil
				without, _ := json.Marshal(event)
				if string(data) != string(without) {
					t.Fatalf("Raw reached the transcript: %s", data)
				}
			}
			if (h.driver.Capabilities().Steer == SteerNative) != (o.turn.Steer != nil) {
				t.Fatalf("Steer capability %q, Turn.Steer set: %v", h.driver.Capabilities().Steer, o.turn.Steer != nil)
			}
		}},
		{name: "resume", mode: "ok", resume: "old-session", check: func(t *testing.T, _ fixture, h *harness, o *outcome) {
			if o.result.Err != nil {
				t.Fatal(o.result.Err)
			}
			if o.result.NativeID != "old-session" || !strings.Contains(h.logged(), "old-session") {
				t.Fatalf("NativeID = %q, log:\n%s", o.result.NativeID, h.logged())
			}
		}},
		{name: "failure", mode: "fail", resume: "old-session", check: func(t *testing.T, _ fixture, _ *harness, o *outcome) {
			if o.result.Err == nil || !strings.Contains(o.result.Err.Error(), "boom") {
				t.Fatalf("Err = %v", o.result.Err)
			}
			if errors.Is(o.result.Err, ErrSessionInvalid) {
				t.Fatal("a failed turn must not condemn the session ID")
			}
			if o.result.Output != "" {
				t.Fatalf("Output = %q", o.result.Output)
			}
		}},
		{name: "crash keeps stderr", mode: "crash", check: func(t *testing.T, _ fixture, _ *harness, o *outcome) {
			if o.result.Err == nil || !strings.Contains(o.result.Err.Error(), "kaput") {
				t.Fatalf("Err = %v", o.result.Err)
			}
		}},
		{name: "no terminal result", mode: "noresult", check: func(t *testing.T, _ fixture, _ *harness, o *outcome) {
			if o.result.Err == nil {
				t.Fatal("a turn with no terminal result must fail")
			}
			if o.result.Output != "" {
				t.Fatalf("Output = %q, must not come from process text", o.result.Output)
			}
			if !o.hasText(fakeProcess) {
				t.Fatalf("the process text should still be an event: %+v", o.events)
			}
		}},
		{name: "rejected resume", mode: "reject", resume: "old-session", check: func(t *testing.T, f fixture, _ *harness, o *outcome) {
			if o.result.Err == nil || o.result.Output != "" {
				t.Fatalf("result = %+v", o.result)
			}
			if errors.Is(o.result.Err, ErrSessionInvalid) != f.rejects {
				t.Fatalf("Err = %v, ErrSessionInvalid expected: %v", o.result.Err, f.rejects)
			}
		}},
	}
	for _, d := range All() {
		f, ok := fixtures[d.ID()]
		if !ok {
			t.Fatalf("driver %s has no contract fixture", d.ID())
		}
		t.Run(d.ID(), func(t *testing.T) {
			for _, managed := range []bool{false, true} {
				if managed && runtime.GOOS == "windows" {
					continue
				}
				name := "attached"
				if managed {
					name = "managed"
				}
				for _, c := range cases {
					t.Run(name+"/"+c.name, func(t *testing.T) {
						h := newHarness(t, d, c.mode)
						req := h.request(managed)
						req.Resume = c.resume
						o := h.run(req)
						c.check(t, f, h, o)
						if !managed {
							if len(o.procs) != 0 {
								t.Fatalf("attached mode recorded a process: %+v", o.procs)
							}
							if entries, _ := os.ReadDir(h.cwd); len(entries) != 0 {
								t.Fatalf("attached mode left files: %v", entries)
							}
						}
					})
				}
			}
		})
	}
}

func TestContractCancelEndsTurn(t *testing.T) {
	for _, d := range All() {
		t.Run(d.ID(), func(t *testing.T) {
			h := newHarness(t, d, "hold")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			o := &outcome{}
			turn, err := d.Start(ctx, h.request(false), o.sink(cancel))
			if err != nil {
				t.Fatal(err)
			}
			if result := waitResult(t, turn); result.Err == nil || result.Output != "" {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}

func TestContractTakeover(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("managed mode is macOS and Linux only")
	}
	for _, d := range All() {
		if !fixtures[d.ID()].takeover {
			continue
		}
		t.Run(d.ID(), func(t *testing.T) {
			h := newHarness(t, d, "hold")
			req := h.request(true)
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
			procs, natives := slices.Clone(first.procs), slices.Clone(first.natives)
			first.mu.Unlock()
			if len(procs) != 1 || len(natives) == 0 {
				t.Fatalf("procs = %+v, natives = %q", procs, natives)
			}
			// A new worker takes over from what the first one saved. The first turn keeps
			// running only to reap the process, as init would after a killed worker.
			req.Adopt = &procs[0]
			req.Resume = natives[0]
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
			if result.Err != nil || result.Output != fakeReply {
				t.Fatalf("result = %+v", result)
			}
			if !second.hasText(fakeProcess) {
				t.Fatalf("the replay lost the first events: %+v", second.events)
			}
			if result.NativeID != req.Resume {
				t.Fatalf("NativeID = %q, want %q", result.NativeID, req.Resume)
			}
		})
	}
}

func TestACPImagePrompt(t *testing.T) {
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+j3ioAAAAASUVORK5CYII="
	data, err := base64.StdEncoding.DecodeString(png)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []Driver{agyDriver{}, grokDriver{}} {
		t.Run(d.ID(), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "image.png")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			h := newHarness(t, d, "ok")
			req := h.request(false)
			req.Images = []string{path}
			if err := Check(d, req); err != nil {
				t.Fatal(err)
			}
			if o := h.run(req); o.result.Err != nil {
				t.Fatal(o.result.Err)
			}
			for _, line := range strings.Split(h.logged(), "\n") {
				var rpc struct {
					Method string
					Params struct {
						Prompt []map[string]string
					}
				}
				if json.Unmarshal([]byte(strings.TrimPrefix(line, "rpc ")), &rpc) != nil || rpc.Method != "session/prompt" {
					continue
				}
				blocks := rpc.Params.Prompt
				if len(blocks) != 2 || blocks[0]["type"] != "text" || blocks[0]["text"] != req.Prompt ||
					blocks[1]["type"] != "image" || blocks[1]["mimeType"] != "image/png" || blocks[1]["data"] != png {
					t.Fatalf("prompt blocks = %+v", blocks)
				}
				return
			}
			t.Fatal("CLI received no ACP prompt")
		})
		t.Run(d.ID()+"/unsupported", func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "image.png")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			h := newHarness(t, d, "acp-no-images")
			req := h.request(false)
			req.Images = []string{path}
			if turn, err := d.Start(context.Background(), req, Sink{}); turn != nil || !errors.Is(err, ErrUnsupported) {
				t.Fatalf("Start = %v, %v", turn, err)
			}
			if log := h.logged(); !strings.Contains(log, `"method":"initialize"`) || strings.Contains(log, `"method":"session/prompt"`) {
				t.Fatalf("CLI calls:\n%s", log)
			}
		})
	}
}

func TestContractUnsupportedStartsNoCLI(t *testing.T) {
	requests := []struct {
		name      string
		supported func(Capabilities) bool
		change    func(*Request)
	}{
		{"NoTools", func(c Capabilities) bool { return c.NoTools }, func(r *Request) { r.NoTools = true }},
		{"Fork", func(c Capabilities) bool { return c.Fork }, func(r *Request) { r.Fork, r.Resume = true, "old" }},
		{"ForkAt", func(c Capabilities) bool { return c.ForkAt }, func(r *Request) { r.Fork, r.ForkAt, r.Resume = true, "m1", "old" }},
		{"SystemPrompt", func(c Capabilities) bool { return c.SystemPrompt }, func(r *Request) { r.SystemPrompt = "be brief" }},
		{"Images", func(c Capabilities) bool { return c.Images }, func(r *Request) { r.Images = []string{"a.png"} }},
	}
	for _, d := range All() {
		for _, request := range requests {
			if request.supported(d.Capabilities()) {
				continue
			}
			t.Run(d.ID()+"/"+request.name, func(t *testing.T) {
				h := newHarness(t, d, "ok")
				req := h.request(false)
				request.change(&req)
				if _, err := d.Start(context.Background(), req, Sink{}); !errors.Is(err, ErrUnsupported) {
					t.Fatalf("err = %v", err)
				}
				if h.logged() != "" {
					t.Fatalf("a CLI started:\n%s", h.logged())
				}
			})
		}
		t.Run(d.ID()+"/Fork without Resume", func(t *testing.T) {
			h := newHarness(t, d, "ok")
			req := h.request(false)
			req.Fork = true
			if _, err := d.Start(context.Background(), req, Sink{}); !errors.Is(err, ErrUnsupported) {
				t.Fatalf("err = %v", err)
			}
			if h.logged() != "" {
				t.Fatalf("a CLI started:\n%s", h.logged())
			}
		})
		t.Run(d.ID()+"/attached cannot be adopted", func(t *testing.T) {
			h := newHarness(t, d, "ok")
			req := h.request(false)
			req.Adopt = &Proc{PID: 1}
			if _, err := d.Start(context.Background(), req, Sink{}); !errors.Is(err, ErrUnsupported) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestContractDeclarations(t *testing.T) {
	for _, d := range All() {
		t.Run(d.ID(), func(t *testing.T) {
			if d.DisplayName() == "" || d.Command() == "" {
				t.Fatal("name or command is empty")
			}
			caps := d.Capabilities()
			if caps.Steer == "" || len(caps.Efforts) == 0 {
				t.Fatalf("capabilities = %+v", caps)
			}
			if catalog := d.Models(context.Background(), "", nil); catalog.Source == "" {
				t.Fatalf("catalog = %+v", catalog)
			}
		})
	}
}

func TestContractSessions(t *testing.T) {
	for _, d := range All() {
		f := fixtures[d.ID()]
		files := d.Sessions()
		if files == nil {
			continue
		}
		t.Run(d.ID(), func(t *testing.T) {
			if files.DefaultRoot() == "" {
				t.Fatal("no default root")
			}
			root := t.TempDir()
			for name, content := range f.session {
				path := filepath.Join(root, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			found, err := files.Discover(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(found) != 1 || found[0].NativeID != f.sessionID {
				t.Fatalf("found = %+v", found)
			}
			input, err := files.Open(found[0].Path)
			if err != nil {
				t.Fatal(err)
			}
			defer input.Close()
			data := make([]byte, 1<<16)
			n, _ := input.Read(data)
			var meta SessionMeta
			var types []string
			for _, line := range strings.SplitAfter(string(data[:n]), "\n") {
				events, _ := files.ParseLine([]byte(line), &meta)
				for _, event := range events {
					types = append(types, event.Type)
				}
			}
			if got := strings.Join(types, " "); got != f.types {
				t.Fatalf("types = %q, want %q", got, f.types)
			}
		})
	}
}

// A driver that declares Compact compacts the session it is given, reports how it went in
// its events, and refuses to start without one.
func TestContractCompact(t *testing.T) {
	found := 0
	for _, d := range All() {
		compactor, ok := d.(Compactor)
		if ok != d.Capabilities().Compact {
			t.Fatalf("%s: Compactor %v, Capabilities.Compact %v", d.ID(), ok, d.Capabilities().Compact)
		}
		if !ok {
			continue
		}
		found++
		for _, managed := range []bool{false, true} {
			if managed && runtime.GOOS == "windows" {
				continue
			}
			name := d.ID() + "/attached"
			if managed {
				name = d.ID() + "/managed"
			}
			t.Run(name+"/ok", func(t *testing.T) {
				h := newHarness(t, d, "ok")
				req := h.request(managed)
				req.Resume = "old-session"
				o := &outcome{}
				turn, err := compactor.Compact(context.Background(), req, o.sink(nil))
				if err != nil {
					t.Fatal(err)
				}
				result := waitResult(t, turn)
				if result.Err != nil || result.Output != "" || result.NativeID != "old-session" {
					t.Fatalf("result = %+v", result)
				}
				if turn.Steer != nil {
					t.Fatal("a compaction cannot take input")
				}
				if !slices.ContainsFunc(o.events, func(e Event) bool { return e.Type == TypeNotice && strings.Contains(e.Text, "compact") }) {
					t.Fatalf("no status event about the compaction: %+v", o.events)
				}
			})
			t.Run(name+"/failure", func(t *testing.T) {
				h := newHarness(t, d, "fail")
				req := h.request(managed)
				req.Resume = "old-session"
				turn, err := compactor.Compact(context.Background(), req, Sink{})
				if err != nil {
					t.Fatal(err)
				}
				if result := waitResult(t, turn); result.Err == nil || !strings.Contains(result.Err.Error(), "boom") {
					t.Fatalf("result = %+v", result)
				}
			})
		}
		t.Run(d.ID()+"/needs a session", func(t *testing.T) {
			h := newHarness(t, d, "ok")
			if _, err := compactor.Compact(context.Background(), h.request(false), Sink{}); !errors.Is(err, ErrUnsupported) {
				t.Fatalf("err = %v", err)
			}
			if h.logged() != "" {
				t.Fatalf("a CLI started:\n%s", h.logged())
			}
		})
	}
	if found < 3 {
		t.Fatalf("only %d drivers compact", found)
	}
}

// Claude says a compaction worked by printing a compact_boundary; a clean exit without
// one is not proof.
func TestClaudeCompactNeedsTheBoundary(t *testing.T) {
	d, _ := Lookup("claude")
	h := newHarness(t, d, "noboundary")
	req := h.request(false)
	req.Resume = "old-session"
	turn, err := d.(Compactor).Compact(context.Background(), req, Sink{})
	if err != nil {
		t.Fatal(err)
	}
	if result := waitResult(t, turn); result.Err == nil || !strings.Contains(result.Err.Error(), "compaction") {
		t.Fatalf("result = %+v", result)
	}
}
