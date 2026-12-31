//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/AllenXu93/oneAgent/pkg/workspace"
	"github.com/AllenXu93/oneAgent/store"
)

func buildTaskContext(tasks []handoff.Task, sessions []store.Session, machine, engineName, nativeID, managedID, cwd string) string {
	return handoff.BuildTaskContext(handoff.TaskContextInput{
		Tasks:     tasks,
		Sessions:  sessions,
		Self:      store.Ref{Machine: machine, Engine: engineName, NativeID: nativeID},
		ManagedID: managedID,
		CWD:       cwd,
		ReadCommand: func(source store.Ref) string {
			return handoff.SourceReadCommand(source, machine)
		},
	})
}

func TestBuildTaskContextListsPeersAndExcludesSelf(t *testing.T) {
	root := store.Ref{Machine: "mac", Engine: "codex", NativeID: "codex-main"}
	agyChild := store.Ref{Machine: "mac", Engine: "agy", NativeID: "agy-native"}
	claudeChild := store.Ref{Machine: "cloud", Engine: "claude", NativeID: "claude-native"}
	tasks := []handoff.Task{
		{
			Record: handoff.Record{
				ID: "h1", Source: root,
				Request: handoff.Request{Machine: "mac", Engine: "agy", Instruction: "审查回滚逻辑", UseWorkspace: true},
			},
			Child: &handoff.Child{ID: "m-agy", NativeID: agyChild.NativeID},
		},
		{
			Record: handoff.Record{
				ID: "h2", Source: agyChild,
				Request: handoff.Request{Machine: "cloud", Engine: "claude", Instruction: "补充边界测试"},
			},
			Child: &handoff.Child{ID: "m-claude", NativeID: claudeChild.NativeID},
		},
	}
	sessions := []store.Session{
		{Ref: root, Title: "启动 Velero 前后端", Model: "gpt-6.2-sol", Status: "completed"},
		{Ref: agyChild, ManagedID: "m-agy", Title: "审查回滚逻辑", Model: "gemini-4-neon-high", Status: "in_progress"},
		{Ref: claudeChild, ManagedID: "m-claude", Title: "补充边界测试", Model: "claude-opus-4.6", Status: "completed"},
	}

	got := buildTaskContext(tasks, sessions, "mac", "agy", agyChild.NativeID, "m-agy", "/repo/k8s")
	if !strings.Contains(got, "[oneAgent Task Group]") {
		t.Fatalf("missing header: %q", got)
	}
	if !strings.Contains(got, "id=mac:codex:codex-main") || !strings.Contains(got, "id=cloud:claude:claude-native") {
		t.Fatalf("missing peers in context:\n%s", got)
	}
	if strings.Contains(got, "id=mac:agy:agy-native") {
		t.Fatalf("self session must not appear as peer:\n%s", got)
	}
	if !strings.Contains(got, "先读取来源会话") ||
		!strings.Contains(got, `"id":"codex:codex-main"`) ||
		!strings.Contains(got, `"view":"chat"`) ||
		!strings.Contains(got, "http://localhost/conversation/read") {
		t.Fatalf("missing source session read command:\n%s", got)
	}

	// Unrelated session gets no task context.
	if empty := buildTaskContext(tasks, sessions, "mac", "codex", "other-session", "", "/repo/k8s"); empty != "" {
		t.Fatalf("unrelated session got context: %q", empty)
	}
}

func TestWorkspaceRulesKeepSharedCopyAndOfflineCache(t *testing.T) {
	stateDir := t.TempDir()
	wsDir := t.TempDir()
	shared := "# Repo Rules\nAlways run go test."
	if err := os.WriteFile(filepath.Join(wsDir, "AGENTS.md"), []byte(shared+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	reg, err := workspace.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := reg.Create("demo", wsDir)
	if err != nil {
		t.Fatal(err)
	}

	// Offline fallback uses cached rules instead of failing.
	online := true
	lookup := workspaceRulesLookup(&stateDir, func(_ context.Context, _, _ string) (string, error) {
		if !online {
			return "", errors.New("connection refused")
		}
		return shared, nil
	})
	got, err := lookup(context.Background(), ws.ID, "agy")
	if err != nil || got != shared {
		t.Fatalf("online lookup = %q, %v", got, err)
	}
	online = false
	got, err = lookup(context.Background(), ws.ID, "agy")
	if err != nil || got != shared {
		t.Fatalf("offline fallback = %q, %v", got, err)
	}
}

type fakeTaskContextBackend struct {
	tasks   []handoff.Task
	fetches int
}

func TestTaskContextRefreshesAfterSetRemote(t *testing.T) {
	for _, scenario := range []struct {
		name     string
		inFlight bool
	}{
		{name: "cached"},
		{name: "in flight", inFlight: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			started, release := make(chan struct{}, 1), make(chan struct{})
			gateway := func(id string, block bool) *httptest.Server {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet || r.URL.Path != "/v1/handoffs" {
						http.NotFound(w, r)
						return
					}
					if block {
						started <- struct{}{}
						select {
						case <-release:
						case <-r.Context().Done():
							return
						}
					}
					_ = json.NewEncoder(w).Encode(handoff.Feed{Tasks: []handoff.Task{{Record: handoff.Record{ID: id}}}})
				}))
				t.Cleanup(server.Close)
				return server
			}
			old, next := gateway("old", scenario.inFlight), gateway("new", false)
			f, _ := newTestFleet(t, nil)
			f.cfgPath = filepath.Join(t.TempDir(), "config.toml")
			d := &daemon{fleet: f}
			f.onReviewChange = d.invalidateTaskContext
			setRemote := func(url string) {
				t.Helper()
				if _, err := f.SetRemote(RemoteSettingsChange{Enabled: true, URL: url, Token: "test"}); err != nil {
					t.Fatal(err)
				}
			}
			check := func(tasks []handoff.Task, id string) {
				t.Helper()
				if len(tasks) != 1 || tasks[0].Record.ID != id {
					t.Fatalf("tasks = %+v, want only %q", tasks, id)
				}
			}
			setRemote(old.URL)
			if scenario.inFlight {
				done := make(chan []handoff.Task, 1)
				go func() { done <- d.cachedReviewTasks(t.Context()) }()
				select {
				case <-started:
				case tasks := <-done:
					t.Fatalf("old gateway fetch finished early: %+v", tasks)
				}
				setRemote(next.URL)
				close(release)
				if tasks := <-done; len(tasks) != 0 {
					t.Errorf("in-flight response from old gateway was returned: %+v", tasks)
				}
			} else {
				check(d.cachedReviewTasks(t.Context()), "old")
				setRemote(next.URL)
			}
			check(d.cachedReviewTasks(t.Context()), "new")
		})
	}
}

func (b *fakeTaskContextBackend) List(context.Context, store.SessionQuery) ([]store.Session, int, error) {
	return nil, 0, nil
}
func (b *fakeTaskContextBackend) Read(context.Context, fleet.ReadParams) (store.Transcript, error) {
	return store.Transcript{}, nil
}
func (b *fakeTaskContextBackend) Machine(context.Context, string) (store.MachineInfo, error) {
	return store.MachineInfo{}, nil
}
func (b *fakeTaskContextBackend) Machines(context.Context) ([]store.MachineStatus, error) {
	return nil, nil
}
func (b *fakeTaskContextBackend) Usage(context.Context, store.UsageOptions) ([]store.UsageRow, error) {
	return nil, nil
}
func (b *fakeTaskContextBackend) Dispatch(context.Context, string, store.Command) (string, error) {
	return "", nil
}
func (b *fakeTaskContextBackend) ReviewScope(context.Context, store.Ref) (handoff.ReviewScope, error) {
	return handoff.ReviewScope{}, nil
}
func (b *fakeTaskContextBackend) WorkspaceScope(context.Context, store.Ref) (handoff.ReviewScope, error) {
	return handoff.ReviewScope{}, nil
}
func (b *fakeTaskContextBackend) PublishReview(_ context.Context, ref store.Ref, req handoff.Request) (handoff.Record, error) {
	rec := handoff.Record{ID: "h-new", Source: ref, Request: req}
	b.tasks = append(b.tasks, handoff.Task{
		Record: rec,
		Child:  &handoff.Child{ID: "m-cloud", NativeID: "cloud-agy-1"},
	})
	return rec, nil
}
func (b *fakeTaskContextBackend) StartReview(context.Context, string) (handoff.Child, error) {
	return handoff.Child{ID: "m-cloud", NativeID: "cloud-agy-1"}, nil
}
func (b *fakeTaskContextBackend) ReviewFeed(context.Context, string, string) (handoff.Feed, error) {
	b.fetches++
	return handoff.Feed{Tasks: append([]handoff.Task(nil), b.tasks...)}, nil
}

func TestDaemonTaskContextRefreshesAfterFleetReviewPublishAndUsesRemoteMetadata(t *testing.T) {
	ctx := context.Background()
	backend := &fakeTaskContextBackend{}
	f, _ := newTestFleet(t, backend)
	f.routes["codex:src-1"] = fleetRoute{kind: fleetLocal, machine: "mac", engine: "codex", native: "src-1"}
	f.remoteRows = []store.Session{
		{
			Ref:       store.Ref{Machine: "cloud", Engine: "agy", NativeID: "cloud-agy-1"},
			ManagedID: "m-cloud", Title: "远端 AGY 核查", Model: "gemini-4", Status: store.StatusInProgress,
		},
	}
	d := &daemon{fleet: f}
	f.onReviewChange = d.invalidateTaskContext

	// First call caches an empty feed (no linked peers yet).
	if got := d.taskContextFor(ctx, "mac", "codex", "src-1", "", "/repo"); got != "" {
		t.Fatalf("expected empty context before publish, got:\n%s", got)
	}
	if backend.fetches != 1 {
		t.Fatalf("fetches = %d, want 1", backend.fetches)
	}

	// Publishing a linked review through Fleet must immediately invalidate the 5s cache.
	if _, err := f.Review(ctx, ReviewAction{
		Action:  "publish",
		Key:     "codex:src-1",
		Request: handoff.Request{UseWorkspace: true, Machine: "cloud", Engine: "agy", Instruction: "检查配置"},
	}); err != nil {
		t.Fatal(err)
	}
	got := d.taskContextFor(ctx, "mac", "codex", "src-1", "", "/repo")
	if backend.fetches != 2 {
		t.Fatalf("fetches after publish = %d, want 2 (cache not invalidated)", backend.fetches)
	}
	if !strings.Contains(got, "id=cloud:agy:cloud-agy-1") || !strings.Contains(got, `title="远端 AGY 核查"`) {
		t.Fatalf("expected live remote peer metadata in refreshed task context:\n%s", got)
	}
}
