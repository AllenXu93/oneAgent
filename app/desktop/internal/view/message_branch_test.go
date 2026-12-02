package view

import (
	"testing"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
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
			if nc == nil || nc.forkKey != s.Key || nc.forkAt != codexBranchPoint || nc.Draft != "" ||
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
			if len(fs.forks) != 1 || fs.forks[0] != (forkCall{key: s.Key, at: codexBranchPoint, prompt: nc.Draft}) || len(fs.newReqs) != 0 {
				t.Fatalf("fork requests = %+v, new sessions = %d", fs.forks, len(fs.newReqs))
			}
		})
	}
}
