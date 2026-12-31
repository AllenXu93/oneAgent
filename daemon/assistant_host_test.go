//go:build darwin || linux

package daemon

import (
	"context"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/gateway"
	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/store"
)

// Run against a release resource tree, with no external Node or real profile.
func TestAssistantPackagedHosts(t *testing.T) {
	resources := os.Getenv("ONEAGENT_TEST_ASSISTANT")
	if resources == "" {
		t.Skip("set ONEAGENT_TEST_ASSISTANT to the packaged assistant directory")
	}
	gw, err := gateway.New(gateway.Options{Store: memstore.New(), Tokens: map[string]gateway.Token{
		"mac":    {Secret: "host-token", Control: true, AssistantOwner: "alice"},
		"mobile": {Secret: "app-token", Control: true, AssistantOwner: "alice"},
		"other":  {Secret: "other-token", Control: true, AssistantOwner: "bob"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(gw)
	t.Cleanup(server.Close)
	client := func(token string) *gatewayclient.Client {
		c, err := gatewayclient.Open(gatewayclient.Options{URL: server.URL, Token: token})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	ctx := t.Context()
	mobile := client("app-token")
	start := func(name string) *assistantHost {
		f, db := newTestFleet(t, client("host-token"))
		f.cfg.Machine = name
		f.remoteURL = server.URL
		f.remoteToken = "host-token"
		root, err := filepath.EvalSymlinks(f.manager.Root())
		if err != nil {
			t.Fatal(err)
		}
		f.cfg.Remote.BrowseRoots = []string{root}
		d := &daemon{root: root, cfg: f.cfg, sessions: f.manager, db: db, fleet: f, log: io.Discard}
		run, cancel := context.WithCancel(ctx)
		ready := make(chan struct{})
		close(ready)
		stop, err := d.serveConversations(run, f.conversations, f, ready, cancel)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cancel(); stop() })
		h, err := d.newAssistantHost(run, resources)
		if err != nil || h == nil {
			t.Fatalf("host %v", err)
		}
		t.Cleanup(h.close)
		f.assistant = h
		_, err = h.call(ctx, gatewayapi.AssistantRequest{HostID: h.id, Op: "save", Config: &gatewayapi.AssistantChange{Enabled: true, Model: "k3", Name: "test", URL: "https://example.test/v1"}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = h.call(ctx, gatewayapi.AssistantRequest{HostID: h.id, Op: "share", Share: true})
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	await := func(n int) {
		t.Helper()
		for until := time.Now().Add(8 * time.Second); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
			s, e := mobile.Assistant(ctx, gatewayapi.AssistantRequest{Op: "hosts"})
			if e != nil {
				t.Fatal(e)
			}
			if len(s.Hosts) == n {
				return
			}
		}
		t.Fatalf("expected %d hosts", n)
	}
	a, b := start("mini"), start("mac")
	await(2)
	if s, e := a.d.fleet.Assistant(ctx, gatewayapi.AssistantRequest{HostID: a.id, Op: "directories"}); e != nil || s.Host == nil || !s.Host.Local || s.Directory == nil {
		t.Fatalf("local browser: %+v %v", s, e)
	}
	if s, e := client("other-token").Assistant(ctx, gatewayapi.AssistantRequest{Op: "hosts"}); e != nil || len(s.Hosts) != 0 {
		t.Fatalf("other owner: %+v %v", s, e)
	}
	for _, h := range []*assistantHost{a, b} {
		p := gatewayapi.AssistantRequest{HostID: h.id, Op: "directories"}
		s, e := mobile.Assistant(ctx, p)
		if e != nil || s.Directory == nil || len(s.Directory.Entries) != 1 {
			t.Fatalf("directories: %+v %v", s, e)
		}
		p.Op = "create"
		p.ID = "same-request"
		p.Text = "跟进"
		p.CWD = "/"
		if _, e = mobile.Assistant(ctx, p); e == nil {
			t.Fatal("accepted forbidden cwd")
		}
		p.CWD = h.d.root
		s, e = mobile.Assistant(ctx, p)
		if e != nil || len(s.Threads) != 1 || s.Threads[0].CWD != p.CWD {
			t.Fatalf("create: %+v %v", s, e)
		}
		second, e := a.d.fleet.Assistant(ctx, p)
		if e != nil || second.ThreadID != s.ThreadID {
			t.Fatalf("retry: %+v %v", second, e)
		}
		profile := gatewayapi.AssistantRequest{HostID: h.id, Op: "profile", ThreadID: s.ThreadID, Profile: &gatewayapi.AssistantProfile{File: "agent.md"}}
		original, e := mobile.Assistant(ctx, profile)
		if e != nil || original.Profile == nil {
			t.Fatalf("profile %v", e)
		}
		profile.Op = "save_profile"
		profile.Profile = original.Profile
		profile.Text = "发布跟进"
		if _, e = h.call(ctx, profile); e != nil {
			t.Fatal(e)
		}
		profile.Text = "旧版本覆盖"
		if _, e = mobile.Assistant(ctx, profile); e == nil {
			t.Fatal("lost concurrent profile edit")
		}
		p.Text = "changed"
		if _, e = mobile.Assistant(ctx, p); e == nil {
			t.Fatal("accepted conflicting retry")
		}
		if _, e = mobile.Assistant(ctx, gatewayapi.AssistantRequest{HostID: h.id, Op: "save"}); e == nil {
			t.Fatal("remote credential write")
		}
		if _, e = mobile.Assistant(ctx, gatewayapi.AssistantRequest{HostID: h.id, Op: "send", ID: "request-msg", ThreadID: s.ThreadID, Text: "/activity today"}); e != nil {
			t.Fatal(e)
		}
	}
	a.close()
	await(1)
	if _, err = mobile.Assistant(ctx, gatewayapi.AssistantRequest{HostID: a.id, Op: "list"}); err == nil {
		t.Fatal("offline target accepted")
	}
	next, err := a.d.newAssistantHost(ctx, resources)
	if err != nil {
		t.Fatal(err)
	}
	defer next.close()
	await(2)
	if next.id != a.id {
		t.Fatal("identity changed")
	}
	s, err := mobile.Assistant(ctx, gatewayapi.AssistantRequest{HostID: a.id, Op: "list"})
	if err != nil || len(s.Threads) != 1 || s.Threads[0].CWD != a.d.root {
		t.Fatalf("restart: %+v %v", s, err)
	}
	p := gatewayapi.AssistantRequest{HostID: a.id, Op: "open", ThreadID: s.Threads[0].ID}
	s, err = mobile.Assistant(ctx, p)
	if err != nil || len(s.Messages) != 1 || s.Messages[0].Status != "completed" {
		t.Fatalf("recovered message: %+v %v", s.Messages, err)
	}
	p.HostID = b.id
	if _, err = mobile.Assistant(ctx, p); err == nil {
		t.Fatal("cross-host thread read")
	}
	if _, err = next.call(ctx, gatewayapi.AssistantRequest{HostID: next.id, Op: "share"}); err != nil {
		t.Fatal(err)
	}
	await(1)
	if _, err = os.Stat(filepath.Join(next.dir, "data", "assistant", "threads.sqlite")); err != nil {
		t.Fatal(err)
	}
}

func TestAssistantWorkspaceFilter(t *testing.T) {
	f, db := newTestFleet(t, nil)
	f.remoteOn = false
	ctx := t.Context()
	root, err := filepath.EvalSymlinks(f.manager.Root())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "project")
	if err = os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	f.cfg.Remote.BrowseRoots = []string{root}
	d := daemon{fleet: f, cfg: f.cfg, db: db}
	f.localAt = time.Now()
	for _, name := range []string{"project", "project/src", "project-other"} {
		f.localBuild = append(f.localBuild, store.Session{Ref: store.Ref{Machine: "mac", Engine: "codex", NativeID: filepath.Base(name)}, CWD: filepath.Join(root, name)})
	}
	out, err := d.assistantRead(ctx, assistantRead{CWD: dir})
	if err != nil || len(out.(map[string]any)["sessions"].([]store.Session)) != 2 {
		t.Fatalf("workspace filter: %+v %v", out, err)
	}
	if _, err = d.assistantRead(ctx, assistantRead{CWD: dir, Ref: "mac:codex:project-other"}); err == nil {
		t.Fatal("unscoped session read")
	}
	if err = os.Rename(dir, dir+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(dir+"-moved", dir); err != nil {
		t.Fatal(err)
	}
	if _, err = d.assistantRead(ctx, assistantRead{CWD: dir}); err == nil {
		t.Fatal("symlink substitution")
	}
}

func TestAssistantCompletionAddresses(t *testing.T) {
	f, db := newTestFleet(t, nil)
	ctx := t.Context()
	local := store.TurnCompletion{Session: "managed-id", Machine: "mac", TurnID: "1", Status: "completed", FinishedAt: time.Now()}
	if err := db.SaveCompletion(ctx, local, "mac:codex:abc"); err != nil {
		t.Fatal(err)
	}
	remote := local
	remote.Session = "r:mini:codex:new"
	remote.Machine = "mini"
	if err := db.ImportCompletions(ctx, f.completionSource(), store.TurnCompletionPage{Next: 2, Items: []store.TurnCompletion{remote}}); err != nil {
		t.Fatal(err)
	}
	for _, canonical := range []bool{true, false} {
		page, err := f.turnCompletions(ctx, completionRequest{After: 1, Canonical: canonical})
		if err != nil || len(page.Items) != 2 {
			t.Fatalf("%+v %v", page, err)
		}
		first, last := local.Session, remote.Session
		if canonical {
			first, last = "mac:codex:abc", "mini:codex:new"
		}
		if page.Items[0].Session != first || page.Items[1].Session != last {
			t.Fatal(page.Items)
		}
	}
}
