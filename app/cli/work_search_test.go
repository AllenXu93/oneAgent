//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/workitem"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

func TestWorkSearchOfflineFindsConfirmedItems(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv(session.StateDirEnv, "")
	state, err := session.StateRoot("")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(state, 0700); err != nil {
		t.Fatal(err)
	}
	request := store.WorkReport{
		Goal: "LXCFS 重启后 /proc 可用性验证", Progress: "已登记",
		Outputs:    []string{filepath.Join(home, "missing-artifacts", "LXCFS", "report.md")},
		References: []string{"https://example.test/proc"},
	}
	registered := seedWorkSearchFile(t, state, request)
	path := filepath.Join(state, local.WorkFileName)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out, err := executeWorkCLI("", "work", "search", "lxcfs", "/PROC", "--json")
	var items []store.WorkItem
	if err != nil || json.Unmarshal([]byte(out), &items) != nil || len(items) != 1 || items[0].ID != registered.ID ||
		!slices.Equal(items[0].Outputs, request.Outputs) || !slices.Equal(items[0].References, request.References) {
		t.Fatalf("search JSON = %q, %v", out, err)
	}
	out, err = executeWorkCLI("", "work", "search", registered.ID)
	if err != nil || !strings.Contains(out, request.Outputs[0]) ||
		!strings.Contains(out, "Reference only: "+request.References[0]) {
		t.Fatalf("search text = %q, %v", out, err)
	}
	out, err = executeWorkCLI("", "work", "search", "nonexistent", "--json")
	if err != nil || strings.TrimSpace(out) != "[]" {
		t.Fatalf("zero results = %q, %v", out, err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("search changed work.db: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("search changed work.db permissions: %v, %v", info, err)
	}
	contents, err := os.ReadDir(state)
	if err != nil || len(contents) != 1 || contents[0].Name() != local.WorkFileName {
		t.Fatalf("search created state artifacts: %v, %v", contents, err)
	}
}

func TestWorkSearchPrefersRegisteredEntrypointAndHonorsStateSelection(t *testing.T) {
	state := newWorkSearchTestState(t)
	t.Setenv(session.StateDirEnv, state)
	const goal = "本地事项管理"
	registered := seedWorkSearchFile(t, state, store.WorkReport{
		Goal: goal, Progress: "已登记", Next: "跟进归属",
		Outputs: []string{filepath.Join(t.TempDir(), "工作记录.md")},
	})
	ctx := context.Background()
	db, err := local.OpenWork(state)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	work := workitem.New(db)
	for n := range 6 {
		native := fmt.Sprintf("search-fixture-%d", n)
		output := fmt.Sprintf("跨目录/%d/工作记录.md", n)
		receipt, err := work.Report(ctx, store.WorkRequest{RequestID: native, Engine: "codex", NativeID: native,
			Report: store.WorkReport{Goal: goal, Progress: "已写入", Outputs: []string{output}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := work.Match(ctx, store.WorkMatch{Receipt: receipt.Receipt, Engine: "codex", NativeID: native,
			ConversationID: "codex:" + native, TurnID: "turn", CallID: "tool", ObservedAt: time.Unix(200+int64(n), 0)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := work.Report(ctx, store.WorkRequest{RequestID: "pending", Engine: "codex", NativeID: "pending",
		Report: store.WorkReport{Goal: "尚未核实", Progress: "已写入", Outputs: []string{"private-audit.md"}}}); err != nil {
		t.Fatal(err)
	}
	results := func(args ...string) []store.WorkItem {
		t.Helper()
		out, err := executeWorkCLI("", append([]string{"work", "search", "--json"}, args...)...)
		var items []store.WorkItem
		if err != nil || json.Unmarshal([]byte(out), &items) != nil {
			t.Fatalf("search output %q, %v", out, err)
		}
		return items
	}
	items := results("本地", "事项")
	if len(items) != 5 || items[0].ID != registered.ID || items[1].Outputs[0] != "跨目录/5/工作记录.md" {
		t.Fatalf("ordered default results = %+v", items)
	}
	items = results(goal, "--limit", "1")
	if len(items) != 1 || items[0].ID != registered.ID {
		t.Fatalf("limited results = %+v", items)
	}
	if items := results("file-msg_"); len(items) != 0 {
		t.Fatalf("non-identifying ID prefix matched %d items", len(items))
	}
	if items := results(registered.ID[:17]); len(items) != 1 || items[0].ID != registered.ID {
		t.Fatalf("identifying ID prefix: %+v", items)
	}
	if items := results("尚未核实"); len(items) != 0 {
		t.Fatalf("unconfirmed receipt appeared: %+v", items)
	}
	if items := results("工作记录.md", "missing-another-term"); len(items) != 0 {
		t.Fatalf("partial word set matched: %+v", items)
	}
	out, err := executeWorkCLI("", "work", "search", "跟进归属")
	if err != nil || !strings.Contains(out, "Next: 跟进归属") {
		t.Fatalf("next search output %q, %v", out, err)
	}
	out, err = executeWorkCLI("", "work", "search", "跨目录/5/工作记录.md")
	if err != nil || !strings.Contains(out, "Output (relative path): 跨目录/5/工作记录.md") {
		t.Fatalf("relative path output %q, %v", out, err)
	}
	other := newWorkSearchTestState(t)
	otherItem := seedWorkSearchFile(t, other, store.WorkReport{
		Goal: "另外一个状态目录", Progress: "已登记", Outputs: []string{filepath.Join(other, "other.md")},
	})
	if want := results("另外一个状态", "--state-dir", other); len(want) != 1 || want[0].ID != otherItem.ID {
		t.Fatalf("explicit state search results %+v", want)
	}
}

func TestWorkSearchRejectsInvalidArgumentsAndDoesNotCreateState(t *testing.T) {
	state := filepath.Join(t.TempDir(), "private-state-marker")
	for _, args := range [][]string{
		nil, {" \u3000 "}, {"keyword", "--limit", "0"}, {"keyword", "--limit", "51"},
		{"keyword", "--limit", "invalid"}, {strings.Repeat("大", 350)}, {"private-search-keyword"},
	} {
		out, err := executeWorkCLI("", append([]string{"work", "search", "--state-dir", state}, args...)...)
		if err == nil || out != "" || strings.Contains(err.Error(), "private-state-marker") ||
			strings.Contains(err.Error(), "private-search-keyword") {
			t.Fatalf("unsafe search result %q, %v", out, err)
		}
	}
	if _, err := os.Lstat(state); !os.IsNotExist(err) {
		t.Fatalf("search created state: %v", err)
	}
}

func newWorkSearchTestState(t *testing.T) string {
	t.Helper()
	state := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	return state
}

func seedWorkSearchFile(t *testing.T, state string, report store.WorkReport) store.WorkItem {
	t.Helper()
	db, err := local.OpenWork(state)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	item, err := workitem.New(db).RegisterFile(context.Background(), report, time.Unix(101, 0))
	if err != nil {
		t.Fatal(err)
	}
	return item
}
