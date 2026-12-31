package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/AllenXu93/oneAgent/pkg/workitem"
	"github.com/AllenXu93/oneAgent/store"
)

func TestWorkFilesUpgrade(t *testing.T) {
	dir := t.TempDir()
	w, err := OpenWork(dir)
	if err != nil {
		t.Fatal(err)
	}
	id := w.SourceID()
	_, err = w.db.Exec("DROP TABLE work_attachments; DROP TABLE work_files; PRAGMA user_version = 1")
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	w, err = OpenWork(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if w.SourceID() != id {
		t.Fatal("source changed during additive upgrade")
	}
	item := store.WorkItem{Origin: "file", ID: "file-demo", Outputs: []string{filepath.Join(dir, "demo.md")}}
	ctx := context.Background()
	if err = w.PutWorkFile(ctx, item); err != nil {
		t.Fatal(err)
	}
	files, err := w.WorkFiles(ctx)
	if err != nil || len(files) != 1 || files[0].ID != item.ID {
		t.Fatalf("upgraded files %v %v", files, err)
	}
}

func TestWorkV2AttachmentUpgradePreservesRegistration(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := OpenWork(root)
	if err != nil {
		t.Fatal(err)
	}
	const registered = "legacy-file"
	primary := filepath.Join(root, "legacy.md")
	if err := db.PutWorkFile(ctx, store.WorkItem{Origin: "file", ID: registered, Outputs: []string{primary}}); err != nil {
		t.Fatal(err)
	}
	source := db.SourceID()
	if _, err := db.db.Exec("DROP TABLE work_attachments; PRAGMA user_version = 2"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reader, err := OpenWorkReadOnly(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	files, err := reader.WorkFiles(ctx)
	if err != nil || len(files) != 1 || files[0].ID != registered || reader.SourceID() != source {
		t.Fatalf("legacy view %+v %v", files, err)
	}
	if attachments, err := reader.WorkAttachments(ctx); err != nil || len(attachments) != 0 {
		t.Fatalf("legacy attachments %+v %v", attachments, err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := OpenWork(root)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	attachment := store.WorkAttachment{ItemID: registered, Path: filepath.Join(root, "reference.md"), Kind: "reference"}
	if err := upgraded.PutWorkAttachment(ctx, attachment); err != nil {
		t.Fatal(err)
	}
	if attachments, err := upgraded.WorkAttachments(ctx); err != nil || len(attachments) != 1 || attachments[0] != attachment ||
		upgraded.SourceID() != source {
		t.Fatalf("upgraded attachments %+v %v", attachments, err)
	}
}

func TestWorkV2ExplicitPathsAreResolvedWithoutWritingTheDatabase(t *testing.T) {
	ctx := t.Context()
	state := t.TempDir()
	if err := os.Chmod(state, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Preserve the v2 payload form observed in local history. Use fixture
	// paths, synthetic progress and identifiers.
	primary := filepath.Join(root, "OneAgent事项", "工作记录.md")
	relative := "docs/历史草稿.md"
	reference := filepath.Join(root, "reference.md")
	unregistered := filepath.Join(root, "云发布", "工作记录.md")
	newUnchecked := filepath.Join(root, "unchecked.md")
	db, err := OpenWork(state)
	if err != nil {
		t.Fatal(err)
	}
	registered := store.WorkItem{ID: "file-v2", Origin: "file", Goal: "文件登记", Outputs: []string{primary}}
	if err := db.PutWorkFile(ctx, registered); err != nil {
		t.Fatal(err)
	}
	seed := func(id, source string, payload []byte) {
		t.Helper()
		_, err := db.db.ExecContext(ctx, `INSERT INTO work_reports
			(receipt, request_id, request_digest, report_digest, payload, goal, locators, state, created_at,
			engine, native_id, managed_id, supplement, source_id, conversation_id, turn_id, call_id, observed_at, item_id)
			VALUES (?, ?, '', '', ?, ?, 'null', 'matched', 1, 'codex', 'native', '', 0, ?, 'codex:native', ?, 'call', 1, ?)`,
			"receipt-"+id, "request-"+id, payload, "历史验收", source, "turn-"+id, id)
		if err != nil {
			t.Fatal(err)
		}
	}
	payload := func(outputs, refs []string) []byte {
		t.Helper()
		body, err := json.Marshal(store.WorkReport{Goal: "历史验收", Progress: "已完成", Outputs: outputs, References: refs})
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	seed("V2-SESSION-ID", db.SourceID(), payload([]string{primary, relative, reference}, []string{reference}))
	seed("v2-no-register", db.SourceID(), payload([]string{unregistered}, nil))
	seed("different-source", "another-source", payload([]string{primary}, nil))
	service := workitem.New(db)
	receipt, err := service.Report(ctx, store.WorkRequest{RequestID: "unchecked", Engine: "codex", NativeID: "unchecked",
		Report: store.WorkReport{Goal: "当前未核对", Progress: "声明路径", Outputs: []string{newUnchecked}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Match(ctx, store.WorkMatch{Receipt: receipt.Receipt, Engine: "codex", NativeID: "unchecked",
		ConversationID: "codex:unchecked", TurnID: "unchecked", CallID: "unchecked"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.Exec("DROP TABLE work_attachments; PRAGMA user_version = 2"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(state, WorkFileName)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := OpenWorkReadOnly(ctx, state)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	service = workitem.New(reader)
	for selector, want := range map[string]string{primary: registered.ID, "V2-SESSION-ID": registered.ID, unregistered: "v2-no-register"} {
		item, err := service.Resolve(ctx, selector)
		if err != nil || item.ID != want {
			t.Errorf("resolve %q got %+v %v; want %s", selector, item, err, want)
		}
	}
	query, err := workitem.NewSearchQuery([]string{"v2-session-id"}, workitem.DefaultSearchLimit)
	if err != nil {
		t.Fatal(err)
	}
	if items, err := service.Search(ctx, query); err != nil || len(items) != 1 || items[0].ID != registered.ID {
		t.Fatalf("case-insensitive source ID search got %+v %v", items, err)
	}
	for _, path := range []string{relative, filepath.Join(root, relative), reference, newUnchecked} {
		if _, err := service.Resolve(ctx, path); !errors.Is(err, store.ErrWorkNotFound) {
			t.Errorf("unverified or reference-only path %q resolved: %v", path, err)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("read-only history resolution changed the v2 database: %v", err)
	}
}
