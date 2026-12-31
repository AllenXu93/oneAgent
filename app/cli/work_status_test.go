//go:build darwin || linux

package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/pkg/workitem"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

func TestWorkStatusCountsReceiptsWithoutExposingPayload(t *testing.T) {
	state := newWorkSearchTestState(t)
	db, err := local.OpenWork(state)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	svc := workitem.New(db)
	for _, id := range []string{"private-1", "private-2", "private-3"} {
		receipt, err := svc.Report(ctx, store.WorkRequest{RequestID: id, Engine: "codex", NativeID: id, Report: store.WorkReport{Goal: "sensitive-goal", Progress: "pending detail", Outputs: []string{"private-path.md"}}})
		if err != nil {
			t.Fatal(err)
		}
		if id == "private-1" {
			if err := svc.Match(ctx, store.WorkMatch{Receipt: receipt.Receipt, Engine: "codex", NativeID: id, ConversationID: "codex:" + id, TurnID: "turn", CallID: "call"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	path := filepath.Join(state, local.WorkFileName)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out, err := executeWorkCLI("", "work", "status", "--state-dir", state, "--json")
	var rows []struct {
		Engine, State string
		Count         int
		Supplement    bool
	}
	if err != nil || json.Unmarshal([]byte(out), &rows) != nil || len(rows) != 2 || rows[0].Engine != "codex" || rows[0].State != "matched" || rows[0].Count != 1 || rows[0].Supplement || rows[1].State != "received" || rows[1].Count != 2 {
		t.Fatalf("wrong receipt summary %q %v", out, err)
	}
	if strings.Contains(out, "private") || strings.Contains(out, "sensitive") || strings.Contains(out, "pending detail") {
		t.Fatal("leaked report or session data")
	}
	out, err = executeWorkCLI("", "work", "status", "--state-dir", state)
	if err != nil || !strings.Contains(out, "received") || !strings.Contains(out, "matched") {
		t.Fatalf("bad status %q %v", out, err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Fatal("work status changed the database")
	}
}

func TestWorkStatusSeparatesConflictingReportsFromConfirmedProgress(t *testing.T) {
	state := newWorkSearchTestState(t)
	db, err := local.OpenWork(state)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	svc := workitem.New(db)
	for _, goal := range []string{"first", "second"} {
		receipt, err := svc.Report(ctx, store.WorkRequest{
			RequestID: goal, Engine: "codex", NativeID: "same-session",
			Report: store.WorkReport{Goal: goal, Progress: "private progress"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := svc.Match(ctx, store.WorkMatch{
			Receipt: receipt.Receipt, Engine: "codex", NativeID: "same-session",
			ConversationID: "codex:same-session", TurnID: "same-turn", CallID: goal,
		}); err != nil {
			t.Fatal(err)
		}
	}
	out, err := executeWorkCLI("", "work", "status", "--state-dir", state, "--json")
	var rows []store.WorkReceiptCount
	if err != nil || json.Unmarshal([]byte(out), &rows) != nil || len(rows) != 1 ||
		rows[0].State != store.WorkConflicted || rows[0].Count != 2 || strings.Contains(out, "private") {
		t.Fatalf("expected a conflict without confirmed progress, got %q %v", out, err)
	}
}
