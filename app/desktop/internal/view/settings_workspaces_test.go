package view

import (
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

func TestSettingsMapsRegisteredDirectoryOnAnotherEnvironment(t *testing.T) {
	src := newFakeSource(t)
	app := New(src)
	local := store.WorkspaceRef{Machine: "mac", Key: "git:example.invalid/mac", Name: "Mac 工作区", Path: "/mac/repo"}
	cloud := store.WorkspaceRef{Machine: "cloud", Key: "name:cloud", Name: "云端目录", Path: "/srv/plain"}
	src.groups = []source.WorkspaceGroup{
		{ID: "local", Name: "共享工作区", Repo: "example.invalid/mac", Members: []store.WorkspaceRef{local}},
		{ID: "remote", Name: "云端目录", Members: []store.WorkspaceRef{cloud}},
	}
	app.settings = &settingsState{
		tab: 1, wsMappingOpen: true, wsMappingGroup: "local", groups: src.groups,
		machines: []model.Machine{{Name: "mac", Local: true, Online: true}, {Name: "cloud", Online: true}},
	}
	view := ui.NewTester(app.View, 1040, 800)
	view.Frame()
	for _, label := range []string{"添加环境目录…", "云端目录"} {
		if err := view.Click(label); err != nil {
			t.Fatal(err)
		}
		view.Frame()
	}
	want := store.WorkspaceMapping{Machine: "cloud", Key: cloud.Key, From: "remote", To: "local"}
	src.mu.Lock()
	got := src.mapping
	src.mu.Unlock()
	if got != want {
		t.Fatalf("mapping = %+v, want %+v", got, want)
	}
}

func TestSettingsCreatesRemoteWorkspaceAndMissingDirectory(t *testing.T) {
	src := newFakeSource(t)
	src.workspaceSaves = make(chan daemonapi.FleetWorkspaceDirectories, 1)
	app := New(src)
	app.settings = &settingsState{
		tab: 1, wsCreateOpen: true, agents: map[string][]source.EngineInfo{}, agentErrs: map[string]string{},
		machines: []model.Machine{{Name: "mac", Local: true, Online: true}, {Name: "demo-cloud", Online: true}},
	}
	view := ui.NewTester(app.View, 1040, 800)
	view.Frame()
	for _, label := range []string{"环境 · 本机", "demo-cloud"} {
		if err := view.Click(label); err != nil {
			t.Fatal(err)
		}
		view.Frame()
	}
	if app.settings.wsCreateMachine != "demo-cloud" || view.HasText("选择目录…") {
		t.Fatal("remote creation did not switch to the remote path entry")
	}
	app.settings.wsName, app.settings.wsPaths = "demo", []string{"/srv/new/demo"}
	if err := view.Click("创建缺失目录"); err != nil {
		t.Fatal(err)
	}
	view.Frame()
	if err := view.Click("创建工作空间"); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-src.workspaceSaves:
		if !got.Create || !got.CreateMissing || got.Machine != "demo-cloud" || got.Name != "demo" || len(got.Paths) != 1 || got.Paths[0] != "/srv/new/demo" {
			t.Fatalf("creation request = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("creation did not reach the source")
	}
	app.watching.Wait()
}
