//go:build darwin || linux

package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/storetest"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/store"
)

func TestScheduleClaimsOneCommandAndHonorsToken(t *testing.T) {
	db, _ := storetest.Postgres(t)
	ctx := context.Background()
	ref := store.Ref{Machine: "gpu-1", Engine: "codex", NativeID: "existing"}
	now := time.Now().UTC().Truncate(time.Second)
	if err := db.Heartbeat(ctx, ref.Machine); err != nil {
		t.Fatal(err)
	}
	if err := db.WriteBatch(ctx, store.Session{Ref: ref, CWD: "/repo", ManagedID: "existing-run", Updated: now}, nil); err != nil {
		t.Fatal(err)
	}
	f := newFixtureWithStore(t, db, ref.Machine)
	req, _ := json.Marshal(store.Schedule{
		Name: "Daily summary", Prompt: "Summarize the work", Session: ref.String(),
		StartsAt: now.Add(15 * time.Second), Zone: "Asia/Singapore", Repeat: "daily",
	})
	makeRule := func(token string, want int) store.Schedule {
		t.Helper()
		res := f.request(t, http.MethodPost, "/v1/schedules", token, string(req))
		if res.Code != want {
			t.Fatalf("create: %d %s", res.Code, res.Body)
		}
		var rule store.Schedule
		if want == 201 && json.Unmarshal(res.Body.Bytes(), &rule) != nil {
			t.Fatal(res.Body)
		}
		return rule
	}
	makeRule(readToken, 403)
	rule := makeRule(controlToken, 201)
	due := rule.StartsAt.Add(time.Second)
	if err := db.DispatchSchedules(ctx, []string{}, []string{"retired"}, due); err != nil {
		t.Fatal(err)
	}
	if id, _, err := db.Claim(ctx, ref.Machine); err != nil || id != 0 {
		t.Fatalf("retired token produced a command: %d %v", id, err)
	}
	owner := turnresult.Digest([]byte("control\x00" + controlToken))
	var workers sync.WaitGroup
	for range 4 {
		workers.Go(func() {
			if err := db.DispatchSchedules(ctx, []string{}, []string{owner}, due); err != nil {
				t.Error(err)
			}
		})
	}
	workers.Wait()
	id, data, err := db.Claim(ctx, ref.Machine)
	var command store.Command
	if err != nil || id == 0 || json.Unmarshal(data, &command) != nil || command.Kind != "send_message" || command.Engine != ref.Engine || command.NativeID != ref.NativeID ||
		command.Version != command.RequiredVersion() || !command.Queue {
		t.Fatalf("claim: %d %s %v", id, data, err)
	}
	if duplicate, _, err := db.Claim(ctx, ref.Machine); err != nil || duplicate != 0 {
		t.Fatalf("duplicate dispatch: %d %v", duplicate, err)
	}
	if err := db.Finish(ctx, id, "accepted", ""); err != nil {
		t.Fatal(err)
	}
	path := "/v1/schedules/" + rule.ID
	if runs := f.request(t, http.MethodGet, path+"/runs", controlToken, ""); runs.Code != 200 || !strings.Contains(runs.Body.String(), "dispatched") {
		t.Fatalf("history: %d %s", runs.Code, runs.Body)
	}
	if paused := f.request(t, http.MethodPatch, path, controlToken, `{"action":"pause"}`); paused.Code != 200 || !strings.Contains(paused.Body.String(), `"paused":true`) {
		t.Fatalf("pause: %d %s", paused.Code, paused.Body)
	}
	if deleted := f.request(t, http.MethodDelete, path, controlToken, ""); deleted.Code != 204 {
		t.Fatalf("delete: %d %s", deleted.Code, deleted.Body)
	}
}

func TestGuestSharePreviewAndRevocation(t *testing.T) {
	db, _ := storetest.Postgres(t)
	ctx := context.Background()
	ref := store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "share-session"}
	row := store.Session{Ref: ref, CWD: "/repo", Updated: time.Now()}
	events := []store.Event{
		{Offset: 1, Event: engine.Event{Type: engine.TypeUser, TurnID: "turn_ready_example", Text: "private prompt"}},
		{Offset: 2, Event: engine.Event{Type: engine.TypeAssistant, TurnID: "turn_ready_example", Text: "done <script>alert(1)</script>"}},
		{Offset: 3, Event: engine.Event{Type: engine.TypeAssistant, TurnID: "turn_other_example", Text: "unrelated secret"}},
	}
	if err := db.WriteBatch(ctx, row, events); err != nil {
		t.Fatal(err)
	}
	f := newFixtureWithStore(t, db, ref.Machine)
	sessionPath := "/v1/sessions/" + ref.String()
	route := sessionPath + "/turns/turn_ready_example/share"
	if preview := f.request(t, http.MethodPost, route, readToken, `{"hours":24,"preview":true}`); preview.Code != 403 {
		t.Fatalf("read token preview: %d %s", preview.Code, preview.Body)
	}
	if unconfirmed := f.request(t, http.MethodPost, route, controlToken, `{"hours":24}`); unconfirmed.Code != 409 {
		t.Fatalf("publish without preview: %d %s", unconfirmed.Code, unconfirmed.Body)
	}
	var result struct{ ID, Path, Proof string }
	preview := f.request(t, http.MethodPost, route, controlToken, `{"hours":24,"preview":true}`)
	if preview.Code != 200 || json.Unmarshal(preview.Body.Bytes(), &result) != nil || result.Proof == "" {
		t.Fatalf("preview: %d %s", preview.Code, preview.Body)
	}
	publish := f.request(t, http.MethodPost, route, controlToken, `{"hours":24,"proof":"`+result.Proof+`"}`)
	if publish.Code != 201 || json.Unmarshal(publish.Body.Bytes(), &result) != nil || result.Path == "" {
		t.Fatalf("publish: %d %s", publish.Code, publish.Body)
	}
	guest := f.request(t, http.MethodGet, result.Path, "", "")
	body := guest.Body.String()
	if guest.Code != 200 || !strings.Contains(body, "done &lt;script&gt;") || strings.Contains(body, "private prompt") ||
		strings.Contains(body, "unrelated secret") || guest.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("guest: %d %s", guest.Code, body)
	}
	other := newFixtureWithStore(t, db, "gpu-2")
	if blocked := other.request(t, http.MethodGet, result.Path, "", ""); blocked.Code != 404 {
		t.Fatalf("share escaped machine scope: %d", blocked.Code)
	}
	if revoked := f.request(t, http.MethodDelete, sessionPath+"/shares/"+result.ID, controlToken, ""); revoked.Code != 204 {
		t.Fatalf("revoke: %d %s", revoked.Code, revoked.Body)
	}
	if guest := f.request(t, http.MethodGet, result.Path, "", ""); guest.Code != 404 {
		t.Fatalf("revoked: %d", guest.Code)
	}
}

func TestPullRequestRelayDerivesRepositoryOnDaemon(t *testing.T) {
	f := newFixture(t, "gpu-1")
	route := "/v1/sessions/gpu-1:codex:native/pull-requests"
	if blocked := f.request(t, http.MethodPost, route, readToken, `{"view":"list"}`); blocked.Code != 403 {
		t.Fatalf("read token relay: %d %s", blocked.Code, blocked.Body)
	}
	if bad := f.request(t, http.MethodPost, route, controlToken, `{"view":"submit","number":12,"head":"unknown"}`); bad.Code != 400 {
		t.Fatalf("invalid review: %d %s", bad.Code, bad.Body)
	}
	if valid := f.request(t, http.MethodPost, route, controlToken, `{"view":"files","number":12,"page":2}`); valid.Code != 200 {
		t.Fatalf("review: %d %s", valid.Code, valid.Body)
	}
	if len(f.commands) != 1 {
		t.Fatalf("relayed %d commands", len(f.commands))
	}
	cmd := f.commands[0].command
	if cmd.Kind != "pull_review" || cmd.NativeID != "native" || cmd.PullRequest == nil || cmd.PullRequest.Number != 12 || cmd.RequiredVersion() != 6 {
		t.Fatalf("command = %+v", cmd)
	}
}
