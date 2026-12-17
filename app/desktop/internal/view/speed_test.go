package view

import (
	"context"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

type speedTestSource struct {
	*fakeSource
	speeds        map[string]string
	sends         []source.SendRequest
	remoteEngines map[string][]source.EngineInfo
}

func (s *speedTestSource) Send(ctx context.Context, req source.SendRequest) (source.SendResult, error) {
	s.sends = append(s.sends, req)
	return s.fakeSource.Send(ctx, req)
}

func (s *speedTestSource) EnginesFor(ctx context.Context, machine string) ([]source.EngineInfo, error) {
	if machine != "" {
		if list, ok := s.remoteEngines[machine]; ok {
			return list, nil
		}
	}
	return s.fakeSource.EnginesFor(ctx, machine)
}

func (s *speedTestSource) SessionSpeed(key string) string {
	return s.speeds[key]
}

func (s *speedTestSource) SetSessionSpeed(key, speed string) error {
	if s.speeds == nil {
		s.speeds = map[string]string{}
	}
	if speed == "" {
		delete(s.speeds, key)
		return nil
	}
	s.speeds[key] = speed
	return nil
}

func TestCodexFastToggleNewChatAndExistingSession(t *testing.T) {
	src := &speedTestSource{fakeSource: newFakeSource(t), speeds: map[string]string{}}
	src.engineCatalog = []source.EngineInfo{
		{
			ID: "codex", Name: "Codex CLI", Installed: true,
			Models:       []string{"gpt-6.2-sol", "standard-model"},
			DefaultModel: "gpt-6.2-sol",
			FastModels:   []string{"gpt-6.2-sol"},
			Efforts:      []string{"low", "high"},
		},
		{
			ID: "agy", Name: "Antigravity CLI", Installed: true,
			Models:       []string{"gemini-4-neon"},
			DefaultModel: "gemini-4-neon",
			Efforts:      []string{"medium", "high"},
		},
	}
	app := New(src)
	app.openNewChat(t.TempDir())
	w := ui.NewTester(app.View, 1200, 820)
	w.Frame()

	// New chat defaults to codex with Fast off.
	fastBtn, ok := w.Access("Fast")
	if !ok {
		t.Fatalf("expected Fast toggle on Codex new chat, got %q", w.Texts())
	}
	if fastBtn.Bounds.H != 32 {
		t.Fatalf("Fast button height = %.1f, want 32", fastBtn.Bounds.H)
	}
	// One click turns Fast ON.
	if err := w.Click("Fast"); err != nil {
		t.Fatalf("click Fast: %v", err)
	}
	w.Frame()
	if app.newChat.ServiceTier != engine.CodexFast {
		t.Fatalf("newChat.ServiceTier = %q, want %q", app.newChat.ServiceTier, engine.CodexFast)
	}
	app.newChat.Draft = "run fast check"
	app.newChat.Effort = "high"
	if !app.createSession() {
		t.Fatalf("createSession failed: %q", app.newChat.Err)
	}
	app.watching.Wait()
	w.Frame()

	if len(src.newReqs) != 1 || src.newReqs[0].ServiceTier != engine.CodexFast || src.newReqs[0].Effort != "high" {
		t.Fatalf("newReqs = %+v", src.newReqs)
	}
	if got := src.SessionSpeed(app.selected); got != engine.CodexFast {
		t.Fatalf("persisted session speed = %q, want %q", got, engine.CodexFast)
	}

	// Follow-up in existing session inherits Fast and toggles back to Standard on one click.
	if err := w.Click("Fast"); err != nil {
		t.Fatalf("toggle Fast off in session: %v", err)
	}
	w.Frame()
	if got := src.SessionSpeed(app.selected); got != engine.CodexStandard {
		t.Fatalf("toggled session speed = %q, want %q", got, engine.CodexStandard)
	}
	app.draft = "second turn"
	if !app.send(app.draft) {
		t.Fatalf("send failed: %q", app.sendErr)
	}
	app.watching.Wait()
	if len(src.sends) == 0 || src.sends[len(src.sends)-1].ServiceTier != engine.CodexStandard {
		t.Fatalf("sends = %+v", src.sends)
	}

	// Clicking Fast again re-enables priority.
	if err := w.Click("Fast"); err != nil {
		t.Fatalf("toggle Fast on in session: %v", err)
	}
	w.Frame()
	app.draft = "third turn"
	if !app.send(app.draft) {
		t.Fatalf("send failed: %q", app.sendErr)
	}
	app.watching.Wait()
	if got := src.sends[len(src.sends)-1].ServiceTier; got != engine.CodexFast {
		t.Fatalf("third turn ServiceTier = %q, want %q", got, engine.CodexFast)
	}

	// Non-fast model never sends priority.
	if got := codexSpeed(app.engines[0], "standard-model", engine.CodexFast); got != "" {
		t.Fatalf("non-fast model got speed %q", got)
	}
	if hasFastSpeed(app.engines[0], "standard-model") {
		t.Fatal("non-fast model should not report fast support")
	}
	if hasFastSpeed(app.engines[1], "gemini-4-neon") {
		t.Fatal("agy should not report fast support")
	}
}

func TestCodexFastRemoteAndDefaultSettings(t *testing.T) {
	src := &speedTestSource{fakeSource: newFakeSource(t), speeds: map[string]string{}}
	codex := source.EngineInfo{
		ID: "codex", Name: "Codex CLI", Installed: true,
		Models:       []string{"gpt-6.2-sol"},
		DefaultModel: "gpt-6.2-sol",
		FastModels:   []string{"gpt-6.2-sol"},
		Efforts:      []string{"low", "high"},
	}
	src.engineCatalog = []source.EngineInfo{codex}
	src.remoteEngines = map[string][]source.EngineInfo{"gpu-box": {codex}}
	if err := src.SetAgentDefaults("", "codex", source.AgentDefaults{Model: "gpt-6.2-sol", ServiceTier: engine.CodexFast}); err != nil {
		t.Fatal(err)
	}

	remote := model.Session{Key: "remote:gpu-box:codex:thr-1", Engine: "codex", Machine: "gpu-box", Remote: true, NativeID: "thr-1", Model: "gpt-6.2-sol", Status: "completed"}
	src.rows = append(src.rows, remote)
	src.events[remote.Key] = []engine.Event{{Type: engine.TypeUser, Text: "hi"}}

	app := New(src)
	app.openNewChat(t.TempDir())
	w := ui.NewTester(app.View, 1200, 820)
	w.Frame()
	if app.newChat.ServiceTier != engine.CodexFast {
		t.Fatalf("newChat did not inherit default Fast: %q", app.newChat.ServiceTier)
	}

	// Remote Codex session also shows Fast toggle and sends priority.
	app.newChat = nil
	app.openSession(remote.Key)
	w.Frame()
	app.watching.Wait()
	w.Frame()
	if err := w.Click("Fast"); err != nil {
		t.Fatalf("remote Codex session missing Fast toggle: %v (%q)", err, w.Texts())
	}
	w.Frame()
	app.draft = "remote fast"
	if !app.send(app.draft) {
		t.Fatalf("remote send failed: %q", app.sendErr)
	}
	app.watching.Wait()
	if got := src.sends[len(src.sends)-1].ServiceTier; got != engine.CodexFast {
		t.Fatalf("remote send ServiceTier = %q, want %q", got, engine.CodexFast)
	}
}

func TestCodexFastNarrowComposerLayout(t *testing.T) {
	src := &speedTestSource{fakeSource: newFakeSource(t), speeds: map[string]string{}}
	src.engineCatalog = []source.EngineInfo{{
		ID: "codex", Name: "Codex CLI", Installed: true,
		Models: []string{"gpt-6.2-sol"}, DefaultModel: "gpt-6.2-sol",
		FastModels: []string{"gpt-6.2-sol"}, Efforts: []string{"low", "high"},
	}}
	s := src.rows[0]
	s.Engine, s.Model, s.Active, s.Status = "codex", "gpt-6.2-sol", false, "completed"
	src.rows[0] = s
	app := New(src)
	app.openSession(s.Key)
	for _, size := range [][2]int{{1512, 880}, {760, 520}, {680, 520}} {
		w := ui.NewTester(app.View, size[0], size[1])
		w.Frame()
		fastBtn, ok := w.Access("Fast")
		if !ok {
			t.Fatalf("%dx%d: missing Fast button", size[0], size[1])
		}
		sendBtn, ok := w.Access("发送")
		if !ok {
			t.Fatalf("%dx%d: missing send button", size[0], size[1])
		}
		if fastBtn.Bounds.W <= 0 || fastBtn.Bounds.H != 32 {
			t.Fatalf("%dx%d: bad Fast bounds %+v", size[0], size[1], fastBtn.Bounds)
		}
		// Never overlap the send button.
		if fastBtn.Bounds.X+fastBtn.Bounds.W > sendBtn.Bounds.X && fastBtn.Bounds.Y < sendBtn.Bounds.Y+sendBtn.Bounds.H && sendBtn.Bounds.Y < fastBtn.Bounds.Y+fastBtn.Bounds.H {
			t.Fatalf("%dx%d: Fast %+v overlaps send %+v", size[0], size[1], fastBtn.Bounds, sendBtn.Bounds)
		}
	}
	_ = context.Background()
}
