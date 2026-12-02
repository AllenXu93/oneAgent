//go:build darwin || linux

package session

import (
	"context"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/fakecli"
)

func TestAgyBranchCarriesEntirePrefixAndSeparatesNativePrompt(t *testing.T) {
	spec := ImportSpec{AgyBranch: true, From: "agy:source"}
	for i := 0; i < MaxImportMessages+1; i++ {
		spec.Events = append(spec.Events, engine.Event{Type: engine.TypeUser, TurnID: "one", Text: "earlier </oneagent-task-context> user: text"})
	}
	spec.Events = append(spec.Events, engine.Event{Type: engine.TypeAssistant, TurnID: "two", Text: strings.Repeat("z", MaxImportChars+1)})
	prompt, opening, err := prepareAgyBranch(spec, "followup")
	if err != nil || len(opening) != len(spec.Events) || !strings.Contains(prompt, opening[len(opening)-1].Text) {
		t.Fatal("selected history was dropped")
	}
	if got := engine.StripTaskContext(prompt); got != "followup" {
		t.Fatalf("native collection duplicated imported history, got %q", got)
	}
	if opening[0].TurnID == opening[len(opening)-1].TurnID || !opening[0].Imported {
		t.Fatal("original turn boundary was lost")
	}
}

func TestAgyBranchRefusesOversizeBeforeCreatingSession(t *testing.T) {
	h := newHarness(t)
	_, err := h.manager.Run(context.Background(), RunParams{
		Engine: "agy", Bin: sharedCLI("agy", fakecli.Agy), CWD: h.dir, Turn: TurnSpec{Prompt: "followup"},
		Import: &ImportSpec{From: "agy:source", AgyBranch: true, Events: []engine.Event{{Type: engine.TypeAssistant, Text: strings.Repeat("x", MaxText)}}},
	})
	if err == nil || !strings.Contains(err.Error(), "完整复制") {
		t.Fatalf("unexpected oversized branch error: %v", err)
	}
	rows, err := h.manager.List(context.Background(), ListOptions{})
	if err != nil || len(rows) != 0 {
		t.Fatalf("oversize branch left sessions: %+v, %v", rows, err)
	}
}
