package workitem_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/workitem"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

func openWork(t *testing.T, dir string) (*local.WorkStore, *workitem.Service) {
	t.Helper()
	db, err := local.OpenWork(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, workitem.New(db)
}

func accept(t *testing.T, svc *workitem.Service, req store.WorkRequest) store.WorkReceipt {
	t.Helper()
	receipt, err := svc.Report(context.Background(), req)
	if err != nil || receipt.State != store.WorkReceived || receipt.Receipt == "" {
		t.Fatalf("Report got %+v, %v", receipt, err)
	}
	return receipt
}

func match(t *testing.T, svc *workitem.Service, req store.WorkRequest, identity store.WorkMatch) {
	t.Helper()
	identity.Receipt = accept(t, svc, req).Receipt
	identity.Engine = req.Engine
	identity.NativeID = req.NativeID
	identity.ManagedID = req.ManagedID
	if err := svc.Match(context.Background(), identity); err != nil {
		t.Fatal(err)
	}
}

func list(t *testing.T, svc *workitem.Service, count int) []store.WorkItem {
	t.Helper()
	items, err := svc.List(context.Background())
	if err != nil || len(items) != count {
		t.Fatalf("List got %d items %+v, %v, want %d", len(items), items, err, count)
	}
	return items
}

func TestWorkReportsSurviveRestartAndReconcileOnce(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, svc := openWork(t, dir)
	req := store.WorkRequest{RequestID: "submission", Engine: "codex", NativeID: "native", ManagedID: "managed",
		CWD: "/private/scope", Report: store.WorkReport{Goal: "Write template", Progress: "Draft written", Next: "Review draft",
			Outputs: []string{"docs/template.md", " old-design.md "}, References: []string{"old-design.md"}}}
	original := accept(t, svc, req)
	list(t, svc, 0)
	originalSource := db.SourceID()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, svc = openWork(t, dir)
	if db.SourceID() != originalSource {
		t.Fatal("source identity changed after reopening")
	}
	if existing := accept(t, svc, req); existing != original {
		t.Fatalf("retry got %+v, want %+v", existing, original)
	}
	pending, err := svc.Pending(ctx)
	if err != nil || len(pending) != 1 || pending[0].Receipt != original.Receipt || pending[0].CWD != "" {
		t.Fatalf("unexpected pending: %+v, %v", pending, err)
	}
	identity := store.WorkMatch{Receipt: original.Receipt, Engine: "codex", NativeID: "different", ManagedID: "managed",
		ConversationID: "conversation", TurnID: "turn", CallID: "call"}
	if err := svc.Match(ctx, identity); !errors.Is(err, store.ErrWorkConflict) {
		t.Fatalf("mismatched source: %v", err)
	}
	identity.NativeID = req.NativeID
	identity.ManagedID = "wrong-managed"
	if err := svc.Match(ctx, identity); !errors.Is(err, store.ErrWorkConflict) {
		t.Fatalf("mismatched managed identity: %v", err)
	}
	identity.ManagedID = req.ManagedID
	for range 2 {
		if err := svc.Match(ctx, identity); err != nil {
			t.Fatal(err)
		}
	}
	first := list(t, svc, 1)[0]
	if !reflect.DeepEqual(first.Outputs, []string{"docs/template.md"}) || !reflect.DeepEqual(first.References, []string{"old-design.md"}) || first.Next != "Review draft" {
		t.Fatalf("unexpected evidence: %+v", first)
	}
	req.RequestID, identity.CallID = "submission-copy", "another-call"
	match(t, svc, req, identity)
	if second := list(t, svc, 1)[0]; !reflect.DeepEqual(first, second) {
		t.Fatalf("duplicate report changed item: %+v", second)
	}
	pending, err = svc.Pending(ctx)
	if err != nil || len(pending) != 0 {
		t.Fatalf("unexpected pending after match: %+v, %v", pending, err)
	}
	info, err := os.Stat(filepath.Join(dir, local.WorkFileName))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("unexpected work database permissions: %v, %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(dir, local.FileName)); !os.IsNotExist(err) {
		t.Fatalf("opening work store touched the session database: %v", err)
	}
}

func TestFullLocatorScopesAndLateProgress(t *testing.T) {
	_, svc := openWork(t, t.TempDir())
	base := time.Now().UTC().Truncate(time.Second)
	first := "https://forge.example/org/first/-/merge_requests/64"
	second := "https://forge.example/org/second/-/merge_requests/64"
	record := func(id, conversation, source, progress, output string, at time.Time) {
		req := store.WorkRequest{RequestID: id, Engine: "codex", NativeID: conversation,
			Report: store.WorkReport{Goal: "Review patch", Progress: progress, Outputs: []string{output}}}
		match(t, svc, req, store.WorkMatch{SourceID: source, ConversationID: conversation, TurnID: id, CallID: id, ObservedAt: at})
	}
	record("latest", "thread-1", "source-1", "Latest", first, base)
	original := list(t, svc, 1)[0]
	record("earlier", "thread-2", "source-1", "Late evidence", first, base.Add(-time.Hour))
	if item := list(t, svc, 1)[0]; item.ID != original.ID || item.Progress != "Latest" || !item.UpdatedAt.Equal(base) {
		t.Fatalf("late evidence changed active progress or item identity: %+v", item)
	}
	record("other-repo", "thread-1", "source-1", "Separate repository", second, base)
	record("other-source", "thread-2", "source-2", "Separate source", first, base)
	req := store.WorkRequest{RequestID: "reference-only", Engine: "claude", NativeID: "thread-3", Report: store.WorkReport{
		Goal: "Review patch", Progress: "Referenced earlier patch", Outputs: []string{"docs/new-template.md", strings.Replace(first, "forge.example", "FORGE.example", 1)}, References: []string{first + "/"}}}
	match(t, svc, req, store.WorkMatch{SourceID: "source-1", ConversationID: "thread-3", TurnID: "turn", CallID: "call"})
	items := list(t, svc, 4)
	for _, item := range items {
		if item.ID == original.ID && !reflect.DeepEqual(item.Outputs, []string{first}) {
			t.Fatalf("different repository leaked into existing item: %+v", item)
		}
	}
}

func TestConflictingTurnWithdrawsItsOwnAttribution(t *testing.T) {
	_, svc := openWork(t, t.TempDir())
	req := store.WorkRequest{RequestID: "first", Engine: "codex", NativeID: "native", Report: store.WorkReport{
		Goal: "Patch", Progress: "Uncontested change", Outputs: []string{"good.go"}}}
	m := store.WorkMatch{ConversationID: "conversation", TurnID: "prior", CallID: "prior", ObservedAt: time.Now().Add(-time.Hour)}
	match(t, svc, req, m)
	original := list(t, svc, 1)[0]
	m.TurnID, m.CallID, m.ObservedAt = "contested", "first-call", time.Now()
	req.RequestID, req.Report.Progress, req.Report.Outputs = "second", "Contested progress", []string{"unclear.go"}
	match(t, svc, req, m)
	if current := list(t, svc, 1)[0]; current.Progress != "Contested progress" {
		t.Fatalf("invalid setup: %+v", current)
	}
	req.RequestID, req.Report.Goal, m.CallID = "third", "Other goal", "second-call"
	match(t, svc, req, m)
	if current := list(t, svc, 1)[0]; !reflect.DeepEqual(current, original) {
		t.Fatalf("contested turn changed unrelated attribution: %+v, want %+v", current, original)
	}
}

func TestSupplementAndContinuousWork(t *testing.T) {
	ctx := context.Background()
	_, svc := openWork(t, t.TempDir())
	req := store.WorkRequest{RequestID: "auto", Engine: "claude", NativeID: "native", Report: store.WorkReport{
		Goal: "Write design", Progress: "File write observed", Outputs: []string{"design.md"}}}
	identity := store.WorkMatch{Engine: "claude", NativeID: "native", ConversationID: "conversation", TurnID: "first", CallID: "write"}
	for range 2 {
		if err := svc.Supplement(ctx, req, identity); err != nil {
			t.Fatal(err)
		}
	}
	list(t, svc, 1)
	req.RequestID, req.Report.Progress, identity.CallID = "cli", "Sections drafted", "report"
	req.Report.Outputs = nil
	match(t, svc, req, identity)
	list(t, svc, 0)
	req.RequestID, req.Report.Progress, identity.TurnID, identity.CallID = "next", "Sections reviewed", "second", "report"
	match(t, svc, req, identity)
	if item := list(t, svc, 1)[0]; item.Progress != "Sections reviewed" || len(item.Outputs) != 0 {
		t.Fatalf("supplement or prior report overrode explicit progress: %+v", item)
	}
}

func TestConcurrentWorkRequestOnSeparateConnections(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	_, first := openWork(t, dir)
	_, second := openWork(t, dir)
	req := store.WorkRequest{RequestID: "same-id", Engine: "codex", NativeID: "thread",
		Report: store.WorkReport{Goal: "Build", Progress: "Drafted", Outputs: []string{"work.md"}}}
	results := make(chan store.WorkReceipt, 2)
	errs := make(chan error, 2)
	start := make(chan struct{})
	for _, svc := range []*workitem.Service{first, second} {
		go func() {
			<-start
			receipt, err := svc.Report(ctx, req)
			results <- receipt
			errs <- err
		}()
	}
	close(start)
	if a, b := <-results, <-results; a != b || a.Receipt == "" {
		t.Errorf("concurrent retries did not share a receipt: %+v %+v", a, b)
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	req.Report.Progress = "Conflicting replay"
	if _, err := second.Report(ctx, req); !errors.Is(err, store.ErrWorkConflict) {
		t.Fatalf("request ID accepted different content: %v", err)
	}
}

func TestInvalidReportsNeverReachWorkDB(t *testing.T) {
	ctx := context.Background()
	_, svc := openWork(t, t.TempDir())
	for i, value := range []string{"Authorization: Bearer example-key", "MODEL_VIRTUAL_KEY=secretvalue", "postgres://user:secret@host/db",
		"https://service/path?token=example-token", "-----BEGIN PRIVATE KEY-----", "line\nraw log", "\xff", strings.Repeat("x", 2049)} {
		req := store.WorkRequest{RequestID: fmt.Sprint(i), Engine: "codex", NativeID: "thread",
			Report: store.WorkReport{Goal: "Build", Progress: value}}
		if out, err := svc.Report(ctx, req); !errors.Is(err, workitem.ErrInvalidReport) || out.Receipt != "" || strings.Contains(err.Error(), value) {
			t.Fatalf("invalid input %d yielded %v, %v", i, out, err)
		}
	}
	pending, err := svc.Pending(ctx)
	if err != nil || len(pending) != 0 {
		t.Fatalf("invalid reports reached storage: %d, %v", len(pending), err)
	}
}

func TestDiscardAndExpiryRemoveOnlyUnmatchedPayloads(t *testing.T) {
	ctx := context.Background()
	db, svc := openWork(t, t.TempDir())
	req := store.WorkRequest{RequestID: "discard", Engine: "codex", NativeID: "thread",
		Report: store.WorkReport{Goal: "Build", Progress: "Drafted", Outputs: []string{"work.md"}}}
	discard := accept(t, svc, req)
	req.RequestID = "match"
	consumed := accept(t, svc, req)
	if err := svc.Match(ctx, store.WorkMatch{Receipt: consumed.Receipt, Engine: req.Engine, NativeID: req.NativeID,
		ConversationID: "conversation", TurnID: "turn", CallID: "call"}); err != nil {
		t.Fatal(err)
	}
	req.RequestID = "expired"
	expired := store.WorkPending{WorkRequest: req, WorkReceipt: store.WorkReceipt{Receipt: "expired-receipt", State: store.WorkReceived},
		CreatedAt: time.Now().Add(-25 * time.Hour)}
	if err := db.Transact(ctx, func(tx store.WorkTx) error {
		return tx.Insert(ctx, store.WorkRecord{WorkPending: expired})
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{discard.Receipt, consumed.Receipt, discard.Receipt} {
		if err := svc.Discard(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	pending, err := svc.Pending(ctx)
	if err != nil || len(pending) != 0 {
		t.Fatalf("unexpected pending records: %+v, %v", pending, err)
	}
	if err := db.Transact(ctx, func(tx store.WorkTx) error {
		for _, id := range []string{discard.Receipt, expired.Receipt} {
			if _, err := tx.ByReceipt(ctx, id); !errors.Is(err, store.ErrWorkNotFound) {
				return fmt.Errorf("discarded or expired payload still accessible: %v", err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	list(t, svc, 1)
}
