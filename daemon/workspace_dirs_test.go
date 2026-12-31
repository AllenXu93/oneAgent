//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/gateway"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/pkg/workspace"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/coordinator"
)

// Another machine's settings page cannot write this registry, so it sends a
// workspace_dirs command. The command replaces the directories and asks for a
// fresh machine report.
func TestWorkspaceDirsCommandEditsTheRegistry(t *testing.T) {
	f, _ := newTestFleet(t, nil)
	first, second := t.TempDir(), t.TempDir()
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = registry.CreateDirectories("project", []string{first}); err != nil {
		t.Fatal(err)
	}
	reported := false
	d := &daemon{cfg: f.cfg, sessions: f.manager, workspaceChanged: func() { reported = true }}
	payload, _ := json.Marshal(store.Command{Kind: "workspace_dirs", Name: "project", Paths: []string{second}})
	if output, failure := d.execute(t.Context(), payload); failure != "" {
		t.Fatalf("workspace_dirs failed: %s (%s)", failure, output)
	}
	registry, err = workspace.Open(f.manager.Root())
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(second)
	if err != nil {
		want = second
	}
	list := registry.List()
	if len(list) != 1 || len(list[0].Directories()) != 1 || list[0].Path != want {
		t.Fatalf("registry = %+v, want %s", list, want)
	}
	if !reported {
		t.Fatal("the command did not ask for a machine report")
	}
	bad, _ := json.Marshal(store.Command{Kind: "workspace_dirs", Name: "project"})
	if _, failure := d.execute(t.Context(), bad); failure == "" {
		t.Fatal("a command without directories was accepted")
	}
}

func TestWorkspaceCreateCommandCreatesMissingDirectoriesOnlyWhenRequested(t *testing.T) {
	f, _ := newTestFleet(t, nil)
	reports := 0
	d := &daemon{cfg: f.cfg, sessions: f.manager, workspaceChanged: func() { reports++ }}
	target := filepath.Join(t.TempDir(), "new", "checkout")
	run := func(cmd store.Command) string {
		t.Helper()
		cmd.Version = cmd.RequiredVersion()
		payload, err := json.Marshal(cmd)
		if err != nil {
			t.Fatal(err)
		}
		_, failure := d.execute(t.Context(), payload)
		return failure
	}
	cmd := store.Command{Kind: "workspace_create", Name: "project", Paths: []string{target}}
	if failure := run(cmd); failure == "" {
		t.Fatal("missing directory accepted without explicit permission")
	}
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("directory was created without permission: %v", err)
	}
	cmd.CreateMissing = true
	if failure := run(cmd); failure != "" {
		t.Fatalf("create workspace: %s", failure)
	}
	registry, err := workspace.Open(f.manager.Root())
	if err != nil {
		t.Fatal(err)
	}
	ws, err := registry.Get("project")
	want, resolveErr := filepath.EvalSymlinks(target)
	if err != nil || resolveErr != nil || ws.Path != want || reports != 1 {
		t.Fatalf("workspace = %+v, reports = %d, errors = %v / %v", ws, reports, err, resolveErr)
	}
	cmd.Paths = []string{filepath.Join(target, "should-not-exist")}
	if failure := run(cmd); failure == "" {
		t.Fatal("duplicate name unexpectedly replaced a workspace")
	}
	if _, err := os.Stat(cmd.Paths[0]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("duplicate registration wrote directories: %v", err)
	}
	cmd.Name, cmd.Paths = "relative", []string{"relative/path"}
	if failure := run(cmd); failure == "" {
		t.Fatal("relative remote path was accepted")
	}
}

func TestRemoteWorkspaceCreateThroughGateway(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db, err := coordinator.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	g, err := gateway.New(gateway.Options{
		Store: db, Tokens: map[string]gateway.Token{"owner": {Secret: "fixture-control", Control: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(g)
	defer server.Close()
	client, err := gatewayclient.Open(gatewayclient.Options{URL: server.URL, Token: "fixture-control"})
	if err != nil {
		t.Fatal(err)
	}
	desktop, _ := newTestFleet(t, client)
	cloud := newMachine(t, nil, "cloud")
	cloud.d.sink = db
	if err := db.Heartbeat(ctx, cloud.cfg.Machine); err != nil {
		t.Fatal(err)
	}
	var reportErr error
	cloud.d.workspaceChanged = func() {
		reg, err := workspace.Open(cloud.d.sessions.Root())
		if err != nil {
			reportErr = err
			return
		}
		var info store.MachineInfo
		for _, ws := range reg.List() {
			info.Workspaces = append(info.Workspaces, store.WorkspaceRef{Key: ws.ID, Name: ws.Name, Path: ws.Path})
		}
		reportErr = db.WriteMachine(ctx, cloud.cfg.Machine, info)
	}
	pollCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-pollCtx.Done():
				done <- nil
				return
			case <-ticker.C:
				if err := cloud.d.commandsOnce(pollCtx); err != nil {
					done <- err
					return
				}
			}
		}
	}()
	closed := false
	defer func() {
		stop()
		if !closed {
			<-done
		}
	}()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(parent, "new", "workspace")
	err = desktop.SaveWorkspaceDirectoriesOn(ctx, FleetWorkspaceDirectories{
		Machine: "cloud", Name: "project", Paths: []string{target}, Create: true, CreateMissing: true,
	})
	stop()
	pollErr := <-done
	closed = true
	if err != nil || reportErr != nil || (pollErr != nil && !errors.Is(pollErr, context.Canceled)) {
		t.Fatalf("create = %v, machine report = %v, command loop = %v", err, reportErr, pollErr)
	}
	if !desktop.hasWorkspacePaths("cloud", "project", []string{target}) {
		t.Fatal("remote workspace was not read back")
	}
	local, err := workspace.Open(desktop.manager.Root())
	if err != nil || len(local.List()) != 0 {
		t.Fatalf("local desktop registry changed: %v", err)
	}
}
