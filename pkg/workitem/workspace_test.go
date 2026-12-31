package workitem_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/workitem"
	"github.com/AllenXu93/oneAgent/store"
)

func TestRegisteredReportAndSessionHaveOnePortableEntry(t *testing.T) {
	ctx := context.Background()
	project := t.TempDir()
	original := filepath.Join(project, "工作记录.md")
	if err := os.WriteFile(original, []byte("# 调度验收\n"), 0600); err != nil {
		t.Fatal(err)
	}
	primary, err := filepath.EvalSymlinks(original)
	if err != nil {
		t.Fatal(err)
	}
	_, svc := openWork(t, t.TempDir())
	file, err := svc.RegisterFile(ctx, store.WorkReport{Goal: "调度验收", Progress: "登记报告", Outputs: []string{primary}}, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	req := store.WorkRequest{RequestID: "report", CWD: project, Engine: "codex", NativeID: "thread", Report: store.WorkReport{
		Goal: "调度验收", Progress: "通过回归", Outputs: []string{"工作记录.md"}}}
	match(t, svc, req, store.WorkMatch{ConversationID: "codex:thread", TurnID: "turn", CallID: "call"})
	first, err := svc.Resolve(ctx, primary)
	if err != nil || len(first.Sources) != 2 {
		t.Fatalf("initial report has no session source: %+v %v", first, err)
	}
	originalSessionID := first.Sources[0].ID
	req.RequestID, req.NativeID = "continue", "thread-2"
	req.Report.Progress, req.Report.Outputs = "复验通过", []string{primary}
	match(t, svc, req, store.WorkMatch{ConversationID: "codex:thread-2", TurnID: "continued", CallID: "call"})
	t.Chdir(t.TempDir())
	query, err := workitem.NewSearchQuery([]string{"调度验收"}, 5)
	if err != nil {
		t.Fatal(err)
	}
	items, err := svc.Search(ctx, query)
	if err != nil || len(items) != 1 || items[0].ID != file.ID || items[0].Progress != "复验通过" ||
		!slices.Equal(items[0].Outputs, []string{primary}) {
		t.Fatalf("search from a different directory got %+v, %v; want one entry with registered ID, session progress, and portable output %q", items, err, primary)
	}
	if resolved, err := svc.Resolve(ctx, primary); err != nil || resolved.ID != file.ID ||
		!slices.ContainsFunc(resolved.Sources, func(s store.WorkSource) bool { return s.ConversationID == "codex:thread" }) ||
		!slices.ContainsFunc(resolved.Sources, func(s store.WorkSource) bool {
			return s.ConversationID == "codex:thread-2" && s.ID == originalSessionID
		}) {
		t.Fatalf("continued item lost its entry or history: %+v %v", resolved, err)
	}
}

func TestResolveRetainsLegacyAndMergedIdentities(t *testing.T) {
	ctx := context.Background()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	primary := filepath.Join(root, "工作记录.md")
	if err := os.WriteFile(primary, nil, 0600); err != nil {
		t.Fatal(err)
	}
	_, svc := openWork(t, t.TempDir())
	session := func(id, cwd, goal string, refs []string) {
		match(t, svc, store.WorkRequest{RequestID: id, Engine: "codex", NativeID: id, CWD: cwd,
			Report: store.WorkReport{Goal: goal, Progress: "来自会话 " + id, Outputs: []string{"工作记录.md", "other.md"}, References: refs}},
			store.WorkMatch{ConversationID: "codex:" + id, TurnID: "turn", CallID: "call"})
	}
	session("checked", root, "同名事项", nil)
	sessionID := list(t, svc, 1)[0].ID
	file, err := svc.RegisterFile(ctx, store.WorkReport{Goal: "登记", Progress: "文件", Outputs: []string{primary}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	session("legacy", "", "同名事项", nil)
	session("reference-only", root, "同名事项", []string{primary})
	t.Chdir(root) // Today's working directory cannot repair a legacy relative path.
	items := list(t, svc, 3)
	for _, selector := range []string{primary, file.ID, sessionID} {
		item, err := svc.Resolve(ctx, selector)
		if err != nil || item.ID != file.ID || !slices.Contains(item.OriginalOutputs, "工作记录.md") ||
			!slices.ContainsFunc(item.Sources, func(source store.WorkSource) bool {
				return source.ID == sessionID && source.ConversationID == "codex:checked"
			}) {
			t.Fatalf("resolve %q: %+v %v; list: %+v", selector, item, err, items)
		}
	}
	if _, err := svc.Resolve(ctx, "工作记录.md"); !errors.Is(err, store.ErrWorkNotFound) {
		t.Fatalf("relative selector returned %v", err)
	}
	session("conflicting", root, "另一个目标", nil)
	list(t, svc, 5)
	if _, err := svc.Resolve(ctx, primary); !errors.Is(err, workitem.ErrAmbiguousWork) {
		t.Fatalf("conflicting claims returned %v", err)
	}
}

func TestWorkPathClaimsKeepAmbiguityWithoutSplittingOneConversation(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{filepath.Join(root, "first.md"), filepath.Join(root, "second.md"), filepath.Join(root, "third.md")}
	for _, path := range paths {
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	_, svc := openWork(t, t.TempDir())
	send := func(conversation, turn string, outputs ...string) {
		match(t, svc, store.WorkRequest{RequestID: turn, CWD: root, Engine: "codex", NativeID: conversation,
			Report: store.WorkReport{Goal: "同一目标", Progress: turn, Outputs: outputs}},
			store.WorkMatch{ConversationID: conversation, TurnID: turn, CallID: turn})
	}
	send("first", "first-turn", paths[0])
	id := list(t, svc, 1)[0].ID
	send("first", "second-turn", paths[1])
	if item := list(t, svc, 1)[0]; item.ID != id || !slices.Equal(item.LocalOutputs, paths[:2]) {
		t.Fatalf("new output split one conversation: %+v", item)
	}
	send("second", "another-thread", paths[2])
	send("third", "ambiguous-thread", paths[0], paths[2])
	list(t, svc, 3)
	for _, path := range []string{paths[0], paths[2]} {
		if _, err := svc.Resolve(t.Context(), path); !errors.Is(err, workitem.ErrAmbiguousWork) {
			t.Fatalf("multiple candidates for %q returned %v", path, err)
		}
	}
}

func TestWorkAttachmentRolesAndResolveMissingOutputThroughAncestorAlias(t *testing.T) {
	ctx := t.Context()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, svc := openWork(t, t.TempDir())
	target := filepath.Join(root, "real")
	subdir := filepath.Join(target, "artifacts")
	if err := os.MkdirAll(subdir, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "alias")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	primary, reference := filepath.Join(subdir, "output.md"), filepath.Join(root, "reference.md")
	for _, path := range []string{primary, reference} {
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	report := func(conversation, id string, outputs ...string) {
		match(t, svc, store.WorkRequest{RequestID: id, Engine: "codex", NativeID: conversation, CWD: root,
			Report: store.WorkReport{Goal: "交接", Progress: id, Outputs: outputs}},
			store.WorkMatch{ConversationID: conversation, TurnID: id, CallID: id})
	}
	report("thread", "url", "https://forge.test/org/project/issues/10")
	item := list(t, svc, 1)[0]
	if err := svc.Attach(ctx, item, primary, "output"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Attach(ctx, item, reference, "reference"); err != nil {
		t.Fatal(err)
	}
	report("thread", "later", reference)
	item = list(t, svc, 1)[0]
	if item.Primary != primary || !slices.Equal(item.LocalOutputs, []string{primary}) ||
		slices.Contains(item.Outputs, reference) || !slices.Equal(item.References, []string{reference}) {
		t.Fatalf("attachment role or inferred primary is inconsistent: %+v", item)
	}
	if _, err := svc.Resolve(ctx, reference); !errors.Is(err, store.ErrWorkNotFound) {
		t.Fatalf("explicit reference resolved as an output: %v", err)
	}
	report("other", "other-thread", reference)
	list(t, svc, 2)
	resolved, err := svc.Resolve(ctx, reference)
	if err != nil || resolved.ID == item.ID {
		t.Fatalf("new delivery was joined to the reference-only item: %+v, %v", resolved, err)
	}
	if err := os.Remove(primary); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(subdir); err != nil {
		t.Fatal(err)
	}
	if found, err := svc.Resolve(ctx, filepath.Join(link, "artifacts", "output.md")); err != nil || found.ID != item.ID {
		t.Fatalf("resolve across symlink and missing directory: %+v %v", found, err)
	}
}
