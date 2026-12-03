package view

import (
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/turnview"
	"github.com/egoist/mygo/ui"
)

const codexBranchPoint = "codex-turn:019c1111-2222-7333-8444-555555555555"

func TestCodexMessageBranchOnlyOffersCompletedFinalReplies(t *testing.T) {
	for _, tc := range []struct {
		name, kind, point, turnStatus, sessionStatus string
		streaming, intermediate, want                bool
	}{
		{name: "completed reply", kind: model.BlockAssistant, point: codexBranchPoint, want: true},
		{name: "older reply while next turn runs", kind: model.BlockAssistant, point: codexBranchPoint, sessionStatus: "in_progress", intermediate: true, want: true},
		{name: "no native checkpoint", kind: model.BlockAssistant},
		{name: "oneAgent turn is not native", kind: model.BlockAssistant, point: "turn:2"},
		{name: "empty checkpoint", kind: model.BlockAssistant, point: "codex-turn:"},
		{name: "malformed native checkpoint", kind: model.BlockAssistant, point: "codex-turn:not-a-turn-id"},
		{name: "prompt", kind: model.BlockUser, point: codexBranchPoint},
		{name: "streaming", kind: model.BlockAssistant, point: codexBranchPoint, streaming: true},
		{name: "running", kind: model.BlockAssistant, point: codexBranchPoint, sessionStatus: "in_progress"},
		{name: "failed", kind: model.BlockAssistant, point: codexBranchPoint, turnStatus: "failed"},
		{name: "incomplete", kind: model.BlockAssistant, point: codexBranchPoint, turnStatus: "incomplete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &model.Block{Kind: tc.kind, NativeID: tc.point, Streaming: tc.streaming}
			turn := &model.Turn{ID: "managed-turn", Status: tc.turnStatus, Blocks: []*model.Block{b}}
			d := &model.Detail{Session: model.Session{Key: "c:codex:source", Engine: "codex", Status: tc.sessionStatus}, Turns: []*model.Turn{turn}}
			if tc.intermediate {
				d.Turns = append(d.Turns, &model.Turn{ID: "later-turn"})
			}
			v := transcriptView{detail: d, turn: turn, branches: forkPoints(d)}
			app := &App{}
			if got := app.messageBranchable(v, b); got != tc.want {
				t.Fatalf("branch action = %v, want %v", got, tc.want)
			}
		})
	}
	// A final checkpoint on a commentary cannot authorize a fork after that
	// commentary if the same turn contains another assistant reply.
	commentary := &model.Block{Kind: model.BlockAssistant, NativeID: codexBranchPoint}
	final := &model.Block{Kind: model.BlockAssistant}
	turn := &model.Turn{Blocks: []*model.Block{commentary, final}}
	d := &model.Detail{Session: model.Session{Engine: "codex"}, Turns: []*model.Turn{turn}}
	v := transcriptView{detail: d, turn: turn, branches: forkPoints(d)}
	if (&App{}).messageBranchable(v, commentary) || (&App{}).messageBranchable(v, final) {
		t.Fatal("commentary checkpoint authorized an imprecise branch")
	}
}

func TestCodexBranchButtonOpensComposerAndOnlyForksOnSend(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(map[bool]string{false: "local", true: "remote"}[remote], func(t *testing.T) {
			fs := newFakeSource(t)
			fs.engineCatalog = []source.EngineInfo{{ID: "codex", Name: "Codex", Installed: true,
				Models: []string{"gpt-6.1-sol"}, Efforts: []string{"high"}}}
			app := New(fs)
			defer app.watching.Wait()
			s := model.Session{Key: "c:codex:original", Engine: "codex", Title: "原会话",
				CWD: "/repo/worktree", Model: "gpt-6.1-sol", Effort: "high", Remote: remote}
			if remote {
				s.Machine = "cloud"
			}
			b := &model.Block{Kind: model.BlockAssistant, Text: "这个方向的结论", NativeID: codexBranchPoint}
			turn := &model.Turn{ID: "oneagent-turn", Blocks: []*model.Block{b}}
			d := &model.Detail{Session: s, Turns: []*model.Turn{turn}}
			app.selected, app.detail = s.Key, d
			v := transcriptView{detail: d, turn: turn, branches: forkPoints(d)}
			window := ui.NewTester(func(c *ui.Context) {
				app.messageMeta(c, v, b, "", false, b.Text, "")
			}, 500, 80)
			window.Frame()
			if err := window.Click("分支到新聊天"); err != nil {
				t.Fatal(err)
			}
			app.watching.Wait()
			nc := app.newChat
			if nc == nil || nc.forkKey != s.Key || nc.forkAt.Target.ID != codexBranchPoint || nc.Draft != "" ||
				nc.Engine != s.Engine || nc.Dir != s.CWD || nc.Model != s.Model || nc.Effort != s.Effort || nc.Machine != s.Machine {
				t.Fatalf("branch composer lost source or checkpoint: %+v", nc)
			}
			if len(fs.forks) != 0 || app.selected != s.Key || app.detail != d {
				t.Fatal("opening a branch changed or resumed the original")
			}
			if app.createSession() {
				t.Fatal("empty follow-up unexpectedly started a branch")
			}
			nc.Draft = "换个方向继续"
			if !app.createSession() {
				t.Fatalf("branch not sent: %s", nc.Err)
			}
			app.watching.Wait()
			fs.mu.Lock()
			defer fs.mu.Unlock()
			if len(fs.forks) != 1 || fs.forks[0] != (forkCall{key: s.Key, at: engine.ForkTarget{Kind: engine.ForkNative, ID: codexBranchPoint}, prompt: nc.Draft}) || len(fs.newReqs) != 0 {
				t.Fatalf("fork requests = %+v, new sessions = %d", fs.forks, len(fs.newReqs))
			}
		})
	}
}

// The summary can truncate two different replies to the same preview. Clicking
// the copy button must carry the exact reply's durable ID through the composer.
func TestAgyCopyFromSummaryUsesSelectedReplyID(t *testing.T) {
	fs := newFakeSource(t)
	fs.engineCatalog = []source.EngineInfo{{ID: "agy", Name: "Agy", Installed: true}}
	app := New(fs)
	defer app.watching.Wait()
	s := model.Session{Key: "c:agy:original", NativeID: "original", Engine: "agy", Title: "Agy 测试", CWD: "/repo"}
	events := []engine.Event{
		{TurnID: "t1", Type: engine.TypeAssistant, Text: strings.Repeat("长", 220) + "1", MessageID: "first"},
		{TurnID: "t2", Type: engine.TypeAssistant, Text: strings.Repeat("长", 220) + "2", MessageID: "second"},
	}
	d := &model.Detail{Session: s}
	for _, row := range turnview.Summarize(turnview.Build(events, "", "")) {
		d.Turns = append(d.Turns, turnview.SummaryTurn(row))
	}
	if len(d.Turns) != 2 {
		t.Fatal("expected two summary turns")
	}
	b := finalReply(d.Turns[0])
	if b == nil || b.Text != finalReply(d.Turns[1]).Text {
		t.Fatal("expected identical reply previews")
	}
	v := transcriptView{detail: d, turn: d.Turns[0], branches: forkPoints(d)}
	app.selected, app.detail = s.Key, d
	tt := ui.NewTester(func(c *ui.Context) { app.messageMeta(c, v, b, "", false, b.Text, "") }, 480, 80)
	tt.Frame()
	if err := tt.Click("复制到新 Agy 聊天"); err != nil {
		t.Fatal(err)
	}
	app.watching.Wait()
	nc := app.newChat
	if nc == nil || nc.forkKey != s.Key || nc.forkAt.Target != (engine.ForkTarget{Kind: engine.ForkAfter, ID: "first"}) || nc.Draft != "" || len(fs.forks) != 0 {
		t.Fatalf("wrong copy boundary or premature send: %+v", nc)
	}
	b.MessageID = ""
	v.branches = forkPoints(d)
	if app.messageBranchable(v, b) {
		t.Fatal("a preview without a durable message ID offered a branch")
	}
}
