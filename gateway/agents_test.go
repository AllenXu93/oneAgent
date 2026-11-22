//go:build darwin || linux

package gateway

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/store"
)

func TestChildAgentsAndOlderMainSessionUseExactReferences(t *testing.T) {
	db := memstore.New()
	main := store.Session{Ref: store.Ref{Machine: "mac", Engine: "codex", NativeID: "main"}, CWD: "/repo",
		Title: "Original main", Updated: time.Now().Add(-24 * time.Hour)}
	child := store.Session{Ref: store.Ref{Machine: "mac", Engine: "codex", NativeID: "worker"}, CWD: "/other",
		ParentThreadID: "main", WorkspaceID: "different-workspace", Updated: time.Now()}
	archived := child
	archived.NativeID, archived.Archived = "archived-worker", true
	otherMachine := child
	otherMachine.Machine, otherMachine.NativeID = "cloud", "other-machine"
	otherEngine := child
	otherEngine.Engine, otherEngine.NativeID = "claude", "other-engine"
	fork := child
	fork.NativeID, fork.ParentThreadID = "independent", ""
	for _, row := range []store.Session{main, child, archived, otherMachine, otherEngine, fork} {
		if err := db.WriteBatch(t.Context(), row, nil); err != nil {
			t.Fatal(err)
		}
	}
	f := newFixtureWithStore(t, db)
	if listed := f.request(t, http.MethodGet, "/v1/sessions?limit=1", readToken, ""); listed.Code != http.StatusOK {
		t.Fatalf("list = %d %s", listed.Code, listed.Body)
	} else {
		var page struct {
			Sessions []store.Session `json:"sessions"`
		}
		if err := json.Unmarshal(listed.Body.Bytes(), &page); err != nil || len(page.Sessions) != 1 || page.Sessions[0].Ref == main.Ref {
			t.Fatalf("recent list unexpectedly contains the main session: %+v %v", page, err)
		}
	}
	if response := f.request(t, http.MethodGet, "/v1/sessions/"+main.Ref.String(), readToken, ""); response.Code != http.StatusOK {
		t.Fatalf("old main session = %d %s", response.Code, response.Body)
	}
	res := f.request(t, http.MethodGet, "/v1/sessions/"+main.Ref.String()+"/agents", readToken, "")
	var rows []store.Session
	if err := json.Unmarshal(res.Body.Bytes(), &rows); err != nil || res.Code != http.StatusOK || len(rows) != 2 {
		t.Fatalf("main's child agents = %d %+v %v", res.Code, rows, err)
	}
	seen := map[string]bool{}
	for _, row := range rows {
		seen[row.NativeID] = true
	}
	if !seen[child.NativeID] || !seen[archived.NativeID] {
		t.Fatalf("wrong native agents: %+v", rows)
	}
	blocked := newFixtureWithStore(t, db, "cloud")
	if response := blocked.request(t, http.MethodGet, "/v1/sessions/"+main.Ref.String()+"/agents", readToken, ""); response.Code != http.StatusForbidden {
		t.Fatalf("ungranted machine = %d %s", response.Code, response.Body)
	}
}
