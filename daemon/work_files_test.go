//go:build darwin || linux

package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/workitem"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

func TestWorkFileRegistrationNoInventedTurn(t *testing.T) {
	m := newMachine(t, nil, "work")
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m.cfg.Work.Roots = []string{dir}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, stop := startWorkTestDaemon(t, ctx, m)
	defer stop()
	entry := filepath.Join(dir, "工作记录.md")
	if err := os.WriteFile(entry, []byte("private text never imported"), 0600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "other")
	if err := os.WriteFile(outside, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	input := store.WorkFileRequest{CWD: dir, Report: store.WorkReport{Goal: "project / example", Progress: "existing file", Outputs: []string{"工作记录.md"}}}
	first, err := c.RegisterWorkFile(ctx, input)
	if err != nil || first.ID == "" || first.Origin != "file" {
		t.Fatalf("register: %+v %v", first, err)
	}
	input.Report.Outputs = []string{entry}
	replay, err := c.RegisterWorkFile(ctx, input)
	if err != nil || first.ID != replay.ID {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	for _, path := range []string{".", "absent", "link", outside, "https://example.test/repo/issues/1"} {
		input.Report.Outputs = []string{path}
		if _, err := c.RegisterWorkFile(ctx, input); err == nil {
			t.Errorf("accepted %q", path)
		}
	}
	input.Report.Outputs = []string{entry}
	input.Report.References = []string{entry}
	if _, err := c.RegisterWorkFile(ctx, input); err == nil {
		t.Fatal("reference promoted to output")
	}
	stop()
	c, stop2 := startWorkTestDaemon(t, ctx, m)
	defer stop2()
	list, err := c.WorkList(ctx)
	if err != nil || len(list) != 1 || list[0].ID != first.ID || list[0].Origin != "file" || len(list[0].Outputs) != 1 || list[0].Outputs[0] != entry || list[0].Progress != "existing file" {
		t.Fatalf("unexpected file list: %+v %v", list, err)
	}
}

func TestWorkPrepareAndAttachThroughDaemon(t *testing.T) {
	m := newMachine(t, nil, "work")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m.cfg.Work.Roots = []string{root}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client, stop := startWorkTestDaemon(t, ctx, m)
	defer stop()

	const key = "2026-12-14-并发验收"
	ch := make(chan store.WorkPrepared, 6)
	errs := make(chan error, cap(ch))
	for range cap(ch) {
		go func() {
			out, err := client.PrepareWork(ctx, store.WorkPrepareRequest{Selector: key, Root: root})
			ch <- out
			errs <- err
		}()
	}
	first := <-ch
	for i := range cap(ch) {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
		if i != 0 {
			if next := <-ch; next != first {
				t.Fatalf("concurrent prepares gave %+v and %+v", first, next)
			}
		}
	}
	if first.Primary != filepath.Join(root, key, "工作记录.md") || first.ID == "" {
		t.Fatalf("prepared %+v", first)
	}
	if err := os.WriteFile(first.Primary, []byte("preserved"), 0600); err != nil {
		t.Fatal(err)
	}
	if next, err := client.PrepareWork(ctx, store.WorkPrepareRequest{Selector: key, Root: root}); err != nil || next != first {
		t.Fatalf("retry gave %+v %v", next, err)
	}
	if next, err := client.PrepareWork(ctx, store.WorkPrepareRequest{Selector: first.ID}); err != nil || next != first {
		t.Fatalf("reuse gave %+v %v", next, err)
	}
	content, err := os.ReadFile(first.Primary)
	if err != nil || string(content) != "preserved" {
		t.Fatalf("retry changed primary: %q %v", content, err)
	}
	other := filepath.Join(root, "example.md")
	if err := os.WriteFile(other, []byte("example"), 0600); err != nil {
		t.Fatal(err)
	}
	attach := store.WorkAttachRequest{Selector: first.ID, Path: other, Kind: "reference"}
	for range 2 {
		item, err := client.AttachWork(ctx, attach)
		if err != nil || !slices.Equal(item.References, []string{other}) || !slices.Equal(item.Outputs, []string{first.Primary}) {
			t.Fatalf("attach gave %+v %v", item, err)
		}
	}
	attach.Kind = "output"
	if _, err := client.AttachWork(ctx, attach); err == nil {
		t.Fatal("changing the existing attachment role succeeded")
	}
	outside := t.TempDir()
	link := filepath.Join(root, "escape")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	for _, selector := range []string{"escape", "../outside"} {
		if _, err := client.PrepareWork(ctx, store.WorkPrepareRequest{Selector: selector, Root: root}); err == nil {
			t.Fatalf("accepted out of scope directory %q", selector)
		}
	}
	if _, err := os.Lstat(filepath.Join(outside, "工作记录.md")); !os.IsNotExist(err) {
		t.Fatalf("prepare wrote through a symlink: %v", err)
	}
}

func TestWorkPrepareReturnsStoredRegistrationAndExplainsPrimaryFailure(t *testing.T) {
	m := newMachine(t, nil, "work")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m.cfg.Work.Roots = []string{root}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	client, stop := startWorkTestDaemon(t, ctx, m)
	defer stop()

	db, err := local.OpenWork(m.state)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	task := filepath.Join(root, "2026-12-14-已有登记")
	if err := os.Mkdir(task, 0700); err != nil {
		t.Fatal(err)
	}
	primary := filepath.Join(task, "工作记录.md")
	if err := os.WriteFile(primary, []byte("existing report"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := db.PutWorkFile(ctx, store.WorkItem{ID: "legacy-file-id", Origin: "file", Goal: "已有登记", Outputs: []string{primary}}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		out, err := client.PrepareWork(ctx, store.WorkPrepareRequest{Selector: filepath.Base(task), Root: root})
		if err != nil || out.ID != "legacy-file-id" || out.Primary != primary {
			t.Fatalf("prepare did not return the stored registration: %+v %v", out, err)
		}
	}

	svc := workitem.New(db)
	link := "https://forge.test/org/project/issues/1"
	receipt, err := svc.Report(ctx, store.WorkRequest{RequestID: "only-link", Engine: "codex", NativeID: "thread",
		Report: store.WorkReport{Goal: "URL事项", Progress: "开始", Outputs: []string{link}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Match(ctx, store.WorkMatch{Receipt: receipt.Receipt, Engine: "codex", NativeID: "thread",
		ConversationID: "codex:thread", TurnID: "first", CallID: "first"}); err != nil {
		t.Fatal(err)
	}
	req := store.WorkPrepareRequest{Selector: link}
	if _, err := client.PrepareWork(ctx, req); err == nil || !strings.Contains(err.Error(), "no unique verified primary report") {
		t.Fatalf("wrong error for missing primary identity: %v", err)
	}
	attachment := filepath.Join(root, "唯一交付.md")
	if err := os.WriteFile(attachment, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := client.AttachWork(ctx, store.WorkAttachRequest{Selector: link, Path: attachment, Kind: "output"}); err != nil {
		t.Fatal(err)
	}
	if out, err := client.PrepareWork(ctx, req); err != nil || out.Primary != attachment || out.Directory != root {
		t.Fatalf("prepare could not reuse attached primary: %+v %v", out, err)
	}
	if err := os.Remove(attachment); err != nil {
		t.Fatal(err)
	}
	if _, err := client.PrepareWork(ctx, req); err == nil || !strings.Contains(err.Error(), "missing or outside configured work roots") {
		t.Fatalf("wrong error for missing primary file: %v", err)
	}
}
