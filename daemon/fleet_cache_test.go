//go:build darwin || linux

package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/streamproto"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

func TestClientSnapshotsSurviveDaemonRestart(t *testing.T) {
	ctx := context.Background()
	f, db := newTestFleet(t, nil)
	f.cfg.Remote.URL = f.remoteURL
	ref := store.Ref{Machine: "cloud", Engine: "codex", NativeID: "n1"}
	key := remoteKey(ref.Machine, ref.Engine, ref.NativeID)
	now := time.Now()
	rows := []store.Session{{Ref: ref, Updated: now, Status: store.StatusCompleted}}
	f.saveRemoteCache(ctx, 0, cacheSessions, "", rows, 1)
	f.saveRemoteCache(ctx, 0, cacheMachines, "", []store.MachineStatus{{Machine: ref.Machine, LastSeen: now}}, 1)
	remote := store.MachineInfo{
		CLIs:   []store.CLI{{CLI: "codex", Name: "Codex", Installed: true}},
		Skills: map[string][]store.Skill{"codex": {{Name: "remote-skill"}}},
	}
	f.saveRemoteCache(ctx, 0, cacheCatalog, ref.Machine, cachedCatalog{At: now, Info: remote}, 10)
	const turn = "turn_cached_result_12"
	events := []engine.Event{{Type: engine.TypeAssistant, Text: "cached answer", TurnID: turn}}
	f.saveHistory(ctx, 0, key, store.Transcript{Session: key, Next: 42, Events: events})
	f.gwWatches[ref.String()] = &remoteWatch{raw: events}
	f.handleGatewayMessage(ctx, streamproto.Message{
		Type: streamproto.TypeTurnResults, Session: ref.String(),
		Results: []turnresult.Update{{TurnID: turn, Result: turnresult.Reply{
			Artifacts: []turnresult.Asset{{ID: "file_cached_result1", Name: "report", Status: "ready"}},
		}}},
	}, 0)
	localInfo := store.MachineInfo{
		CLIs:   []store.CLI{{CLI: "codex", Name: "Codex", Installed: true}},
		Skills: map[string][]store.Skill{"codex": {{Name: "local-skill"}}},
	}
	if err := db.SetInfo(ctx, localInfo); err != nil {
		t.Fatal(err)
	}
	_, serialized, err := db.PendingInfo(ctx)
	if err != nil || serialized == "" {
		t.Fatalf("pending inventory: %q, %v", serialized, err)
	}
	if err = db.InfoUploaded(ctx, serialized); err != nil {
		t.Fatal(err)
	}
	db.Close()
	reopened, err := local.Open(f.manager.Root(), f.cfg.Machine)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	restart := newFleet(f.cfg, "", f.manager, reopened, nil)
	list, err := restart.List(ctx)
	if err != nil || len(list.Rows) != 1 || list.Rows[0].Key != key {
		t.Fatalf("offline rows: %+v, %v", list, err)
	}
	page, err := restart.ReadWindow(ctx, key, 200, true)
	if err != nil || len(page.Events) != 1 || page.Events[0].Text != "cached answer" || page.Next != 42 {
		t.Fatalf("offline page: %+v, %v", page, err)
	}
	if len(page.ResultSummaries) != 1 || page.ResultSummaries[0].TurnID != turn {
		t.Fatalf("offline result summaries: %+v", page.ResultSummaries)
	}
	for machine, skill := range map[string]string{f.cfg.Machine: "local-skill", ref.Machine: "remote-skill"} {
		agents, err := restart.Agents(ctx, machine)
		if err != nil || !hasCatalogSkill(agents, skill) {
			t.Fatalf("%s offline catalog: %+v, %v", machine, agents, err)
		}
	}
	f.cfg.Remote.Token = "replacement"
	newScope := newFleet(f.cfg, "", f.manager, reopened, nil)
	var oldResults []turnresult.Update
	if newScope.loadRemoteCache(ctx, cacheResultWindow, key, &oldResults) {
		t.Fatal("result summaries survived credential change")
	}
	var oldWindow store.Transcript
	found, err := reopened.ClientCache(ctx, restart.remoteCacheScope(), cacheHistory, key, &oldWindow)
	if err != nil || found || newScope.loadRemoteCache(ctx, cacheHistory, key, &oldWindow) {
		t.Fatalf("history survived credential change: %v, %v", found, err)
	}
}

func hasCatalogSkill(agents []FleetEngine, name string) bool {
	for _, agent := range agents {
		for _, skill := range agent.Skills {
			if skill.Name == name {
				return true
			}
		}
	}
	return false
}
