package view

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

type speedTestSource struct {
	*fakeSource
	speeds        map[string]string
	sends         []source.SendRequest
	remoteEngines map[string][]source.EngineInfo
	queueOnly     bool
	steerErr      error
}

func (s *speedTestSource) Send(ctx context.Context, req source.SendRequest) (source.SendResult, error) {
	s.sends = append(s.sends, req)
	if s.queueOnly {
		return source.SendResult{Key: req.Key, Mode: "queued", TurnID: "t-queued"}, nil
	}
	return s.fakeSource.Send(ctx, req)
}

func (s *speedTestSource) Steer(ctx context.Context, key, turnID string) (source.SendResult, error) {
	if s.steerErr != nil {
		return source.SendResult{}, s.steerErr
	}
	return s.fakeSource.Steer(ctx, key, turnID)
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

func TestFastRequiresAKnownSupportedModel(t *testing.T) {
	info := source.EngineInfo{ID: "codex", FastModels: []string{"fast-model"}}
	if hasFastSpeed(info, "") || hasFastSpeed(info, "unlisted-model") {
		t.Fatal("Fast was offered without a known supported model")
	}
	if codexSpeed(info, "", engine.CodexStandard) != "" || codexSpeed(info, "unlisted-model", engine.CodexStandard) != "" {
		t.Fatal("unsupported model should not send an explicit service tier")
	}
	info.DefaultModel = "fast-model"
	if !hasFastSpeed(info, "") {
		t.Fatal("Fast was hidden with a supported default model")
	}
	if codexSpeed(info, "", engine.CodexStandard) != engine.CodexStandard || codexSpeed(info, "", engine.CodexFast) != engine.CodexFast {
		t.Fatal("supported default model should pass explicit speeds through")
	}
}

func TestSettingsDefaultSpeedMatchesModelCapability(t *testing.T) {
	src := &speedTestSource{fakeSource: newFakeSource(t)}
	codex := source.EngineInfo{
		ID: "codex", Name: "Codex CLI", Installed: true,
		Models:       []string{"fast-model", "standard-model"},
		DefaultModel: "fast-model",
		FastModels:   []string{"fast-model"},
	}
	src.engineCatalog = []source.EngineInfo{codex}
	if err := src.SetAgentDefaults("mac", "codex", source.AgentDefaults{Model: "standard-model"}); err != nil {
		t.Fatal(err)
	}
	app := New(src)
	app.openSettings()
	app.settings.tab = 3
	app.settings.machines = []model.Machine{{Name: "mac", Local: true, Online: true}}
	app.settings.agents = map[string][]source.EngineInfo{"mac": {codex}}
	w := ui.NewTester(app.View, 1100, 820)
	w.Frame()
	if w.HasText("默认速度") {
		t.Fatalf("settings offered 默认速度 for non-fast default model: %q", w.Texts())
	}
	if err := src.SetAgentDefaults("mac", "codex", source.AgentDefaults{Model: "fast-model"}); err != nil {
		t.Fatal(err)
	}
	w.Frame()
	if !w.HasText("默认速度") {
		t.Fatalf("settings hid 默认速度 for fast default model: %q", w.Texts())
	}
}

func TestDesktopTierSwitchSteerShowsLocalizedQueueReason(t *testing.T) {
	src := &speedTestSource{fakeSource: newFakeSource(t), speeds: map[string]string{}}
	src.engineCatalog = []source.EngineInfo{{
		ID: "codex", Name: "Codex CLI", Installed: true,
		Models: []string{"gpt-6.2-sol"}, DefaultModel: "gpt-6.2-sol",
		FastModels: []string{"gpt-6.2-sol"},
	}}
	s := src.rows[0]
	s.Engine, s.Model, s.Active, s.Status = "codex", "gpt-6.2-sol", true, "in_progress"
	src.rows[0] = s
	src.speeds[s.Key] = engine.CodexStandard
	src.queueOnly = true
	src.steerErr = errors.New("this message needs a turn of its own")

	app := New(src)
	app.loadEngines()
	app.openSession(s.Key)
	app.sending[s.Key] = true
	if !app.sendWith("switch to standard", true) {
		t.Fatalf("sendWith failed: %q", app.sendErr)
	}
	for {
		app.watching.Wait()
		if !app.drainMain() {
			break
		}
	}
	if !strings.Contains(app.sendErr, speedSteerReason) || strings.Contains(app.sendErr, "needs a turn of its own") {
		t.Fatalf("sendErr = %q, want localized tier-switch queue notice", app.sendErr)
	}
	pending := app.pendings(s.Key)
	if len(pending) != 1 || pending[0].Steerable || pending[0].SteerReason != speedSteerReason {
		t.Fatalf("pending = %+v, want non-steerable with speedSteerReason", pending)
	}

	// Once a same-tier turn starts, backend queue reports Steerable=true and clears the speed reason.
	app.applyQueued(s.Key, []store.QueuedMessage{{TurnID: pending[0].TurnID, Text: pending[0].Text, Steerable: true}})
	pending = app.pendings(s.Key)
	if len(pending) != 1 || !pending[0].Steerable || pending[0].SteerReason != "" {
		t.Fatalf("pending after same-tier active = %+v, want steerable", pending)
	}
}

type delayedFastSessionSource struct {
	*speedTestSource
}

func (s delayedFastSessionSource) NewSession(context.Context, source.NewSessionRequest) (source.SendResult, error) {
	return source.SendResult{ManagedID: "managed-1", Mode: "started"}, nil
}

func TestRemoteFastCreationSavesSpeedBeforeNativeID(t *testing.T) {
	base := &speedTestSource{fakeSource: newFakeSource(t)}
	src := delayedFastSessionSource{base}
	app := New(src)
	info := source.EngineInfo{ID: "codex", DefaultModel: "fast-model", FastModels: []string{"fast-model"}}
	nc := &newChatState{Engine: "codex", Machine: "linuxbox", Dir: "/work", ServiceTier: engine.CodexFast}
	app.startSessionShell(nc, info, "start", "start", nil, source.NewSessionRequest{
		Engine: "codex", Machine: "linuxbox", ServiceTier: engine.CodexFast,
	})
	app.watching.Wait()
	if got := src.SessionSpeed("remote-speed:linuxbox:managed-1"); got != engine.CodexFast {
		t.Fatalf("pending remote speed = %q, want priority", got)
	}
}

func TestSameDirRemoteChatInheritsMachineSpeed(t *testing.T) {
	src := &speedTestSource{fakeSource: newFakeSource(t)}
	info := source.EngineInfo{
		ID: "codex", DefaultModel: "fast-model", Models: []string{"fast-model"}, FastModels: []string{"fast-model"},
	}
	src.remoteEngines = map[string][]source.EngineInfo{"linuxbox": {{ID: "agy"}, info}}
	if err := src.SetAgentDefaults("linuxbox", "codex", source.AgentDefaults{ServiceTier: engine.CodexFast}); err != nil {
		t.Fatal(err)
	}
	app := New(src)
	app.openSameDirChat(model.Session{Remote: true, Machine: "linuxbox", CWD: "/repo", Engine: "codex", Model: "fast-model"})
	app.watching.Wait()
	app.drainMain()
	if got := app.newChat.ServiceTier; got != engine.CodexFast {
		t.Fatalf("same-directory Codex speed = %q, want priority", got)
	}
}

func TestRemoteSendKeepsSavedSpeedWhenCatalogReadFails(t *testing.T) {
	src := &speedTestSource{fakeSource: newFakeSource(t), speeds: map[string]string{}, queueOnly: true}
	row := src.rows[0]
	row.Engine, row.Model, row.Machine, row.Remote = "codex", "fast-model", "linuxbox", true
	src.rows[0] = row
	src.speeds[row.Key] = engine.CodexStandard
	app := New(src)
	app.openSession(row.Key)
	app.remoteMachine = row.Machine
	app.remoteCatalog = &reviewCatalog{err: errors.New("catalog is unavailable")}
	app.sending[row.Key] = true
	if !app.send("use standard even if the directory is unavailable") {
		t.Fatalf("send rejected: %s", app.sendErr)
	}
	app.watching.Wait()
	app.drainMain()
	if len(src.sends) != 1 || src.sends[0].ServiceTier != engine.CodexStandard {
		t.Fatalf("send dropped the saved standard tier: %+v", src.sends)
	}
}
