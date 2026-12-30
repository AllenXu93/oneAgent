//go:build darwin || linux

package cli

import (
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"testing"
)

func TestFleetSearchEvidence(t *testing.T) {
	r := store.Session{Ref: store.Ref{Machine: "host", Engine: "codex", NativeID: "n"}, Title: "upgrade"}
	v := fleetReadOptions{query: "upgrade", limit: 3, chars: 120}
	tr := store.Transcript{}
	if searchEvidence(v, r, tr, "issues/") != nil {
		t.Fatal("title alone is not evidence")
	}
	for i := 0; i < 12; i++ {
		tr.Events = append(tr.Events, engine.Event{Type: engine.TypeAssistant, Text: "unrelated issues/1"})
	}
	tr.Events = append(tr.Events, engine.Event{Type: engine.TypeUser, Text: "Upgrade issues/2"})
	got := searchEvidence(v, r, tr, "issues/")
	if got["matches"] != 1 || got["related"].([]fleetMessage)[0].Index != 12 || got["ref"] != "host:codex:n" {
		t.Fatal(got)
	}
}

func TestFleetSearchExcludesGeneratedReview(t *testing.T) {
	tr := store.Transcript{Events: []engine.Event{{Type: engine.TypeUser, Text: "The following is the Codex agent history whose request action you are assessing. copied prompt"}}}
	if !generatedReview(tr) {
		t.Fatal("review copy")
	}
	tr.Events = append(tr.Events, engine.Event{Type: engine.TypeUser, Text: "real question"})
	if generatedReview(tr) {
		t.Fatal("human request excluded")
	}
}
