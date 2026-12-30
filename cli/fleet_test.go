//go:build darwin || linux

package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFleetGateway(t *testing.T) {
	t.Setenv("ONEAGENT_FLEET_SCOPE", "")
	var submitted atomic.Int32
	now := time.Now()
	old := now.AddDate(0, 0, -5)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test" {
			t.Error("missing auth")
		}
		switch r.URL.Path {
		case "/v1/notifications/completions":
			if r.Method != "GET" || r.URL.Query().Get("limit") != "2" {
				t.Error("unexpected completion request")
			}
			switch r.URL.Query().Get("after") {
			case "0":
				fmt.Fprint(w, `{"items":[],"next":8}`)
			case "8":
				fmt.Fprint(w, `{"items":[{"id":9,"session":"m:1:codex:def","turn_id":"turn","status":"failed"}],"next":9}`)
			default:
				t.Error("wrong cursor")
			}
		case "/v1/run-receipts/submit_1234567890":
			if r.Method != "GET" || r.URL.Query().Get("machine") != "m:1" || r.URL.Query().Get("engine") != "codex" {
				t.Error("wrong run receipt request")
			}
			fmt.Fprint(w, `{"state":"unknown"}`)
		case "/v1/sessions/m:1:codex:def/messages/submit_1234567890":
			if r.Method != "GET" {
				t.Error("receipt should be read-only")
			}
			fmt.Fprint(w, `{"state":"accepted","result":{"turn_id":"turn"}}`)
		case "/v1/machines":
			fmt.Fprint(w, `[{"machine":"m:1","online":true}]`)
		case "/v1/sessions":
			if r.Method == "POST" {
				submitted.Add(1)
				fmt.Fprint(w, `{"result":{"id":"worker","turn_id":"turn"}}`)
				return
			}
			if r.URL.Query().Get("limit") != "0" {
				t.Error("must filter all days before limiting")
			}
			fmt.Fprintf(w, `{"sessions":[{"machine":"m:1","engine":"codex","native_id":"abc","title":"old","status":"completed","started_at":%q,"updated_at":%q},{"machine":"m:1","engine":"codex","native_id":"def","title":"new","status":"incomplete","incomplete_reason":"input_required","started_at":%q,"updated_at":%q}],"total":2}`, old.UTC().Format(time.RFC3339), old.UTC().Format(time.RFC3339), old.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339))
		case "/v1/sessions/m:1:codex:def/events":
			if r.URL.Query().Get("all") != "true" {
				t.Error("missing opening messages")
			}
			fmt.Fprint(w, `{"events":[{"type":"user","text":"research"},{"type":"usage"},{"type":"assistant","text":"merged"}]}`)
		case "/v1/sessions/m:1:codex:def/messages":
			submitted.Add(1)
			var payload map[string]any
			if json.NewDecoder(r.Body).Decode(&payload) != nil || payload["queue"] != true || payload["request_id"] != "submit_1234567890" {
				t.Error("invalid queued send")
			}
			fmt.Fprint(w, `{"result":{"id":"worker","turn_id":"turn"}}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	config := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(config, []byte(fmt.Sprintf("[remote]\nenabled=true\nurl=%q\ntoken=\"test\"\n", srv.URL)), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		var out, stderr bytes.Buffer
		if Main(append([]string{"--config", config, "--json", "fleet"}, args...), &out, &stderr) != 0 {
			t.Fatal(stderr.String())
		}
		return out.String()
	}
	t.Run("refuse a changed gateway", func(t *testing.T) {
		t.Setenv("ONEAGENT_FLEET_SCOPE", "mismatched")
		var buf bytes.Buffer
		if Main([]string{"--config", config, "--json", "fleet", "machines"}, &buf, &buf) == 0 || !strings.Contains(buf.String(), "gateway changed") {
			t.Fatal(buf.String())
		}
	})
	if s := run("machines"); !strings.Contains(s, "m:1") {
		t.Fatal(s)
	}
	if s := run("completions", "--limit", "2"); !strings.Contains(s, `"items":[],"next":8`) {
		t.Fatal(s)
	}
	if s := run("completions", "--after", "8", "--limit", "2"); !strings.Contains(s, `"next":9`) || !strings.Contains(s, `"status":"failed"`) {
		t.Fatal(s)
	}
	if s := run("receipt", "m:1:codex:def", "--request-id", "submit_1234567890"); !strings.Contains(s, `"state":"accepted"`) || !strings.Contains(s, `"turn_id":"turn"`) {
		t.Fatal(s)
	}
	if s := run("receipt", "--machine", "m:1", "--engine", "codex", "--request-id", "submit_1234567890"); !strings.Contains(s, `"state":"unknown"`) {
		t.Fatal(s)
	}
	for _, args := range [][]string{{"receipt", "--request-id", "submit_1234567890", "--machine", "m:1"}, {"receipt", "m:1:codex:def", "--request-id", "submit_1234567890", "--engine", "codex"}, {"completions", "--after", "-1"}, {"completions", "--limit", "501"}} {
		var buf bytes.Buffer
		if Main(append([]string{"--config", config, "fleet"}, args...), &buf, &buf) == 0 {
			t.Fatal("accepted invalid arguments", args)
		}
	}
	if s := run("sessions", "--day", "today", "--basis", "overlap"); !strings.Contains(s, "m:1:codex:def") || strings.Contains(s, "abc") || !strings.Contains(s, `"candidate_only":true`) {
		t.Fatal(s)
	}
	for _, status := range []string{"unfinished", "input_required", "incomplete"} {
		if s := run("sessions", "--status", status, "--limit", "1"); !strings.Contains(s, "m:1:codex:def") || strings.Contains(s, "abc") || !strings.Contains(s, `"counts":{"incomplete":1}`) {
			t.Fatal(s)
		}
	}
	if s := run("sessions", "--day", "today"); !strings.Contains(s, "m:1:codex:def") || strings.Contains(s, "abc") {
		t.Fatal(s)
	}
	if s := run("sessions", "--day", "today", "--basis", "started"); !strings.Contains(s, `"total":0`) {
		t.Fatal(s)
	}
	if s := run("read", "m:1:codex:def"); !strings.Contains(s, "research") || !strings.Contains(s, "merged") || strings.Contains(s, "usage") {
		t.Fatal(s)
	}
	run("run", "--machine", "m:1", "--engine", "codex", "--cwd", "/repo", "check")
	run("send", "m:1:codex:def", "check")
	if submitted.Load() != 0 {
		t.Fatal("preview submitted a command")
	}
	run("send", "--execute", "--request-id", "submit_1234567890", "m:1:codex:def", "check")
	if submitted.Load() != 1 {
		t.Fatal("wrong number of sends")
	}
}

func TestFleetReadEvidence(t *testing.T) {
	ref := store.Ref{Machine: "mac", Engine: "codex", NativeID: "01a2c631-2345-6789-abcd-1234567890ab"}
	s := store.Session{Ref: ref}
	if !fleetSessionMatch(s, "01A2C631") || !fleetSessionMatch(s, "01a2c6312345") || fleetSessionMatch(store.Session{Ref: store.Ref{NativeID: "deadbeef-project"}}, "deadbeef") || fleetSessionMatch(s, "01a") || fleetSessionMatch(s, "01a2c631-0000-0000-0000-000000000000") {
		t.Fatal("unsafe prefix matching")
	}
	tr := store.Transcript{}
	for i := 0; i < 15; i++ {
		text := "普通对话"
		if i == 6 || i == 9 {
			text = strings.Repeat("测试", 200) + "设计稿 WorkBench-v0.2.md，请核对。"
		}
		tr.Events = append(tr.Events, engine.Event{Type: engine.TypeAssistant, Text: text, TurnID: fmt.Sprint(i)})
	}
	page := fleetReadOptions{limit: 8, chars: 80}
	got := page.result(ref, tr)
	items := got["messages"].([]fleetMessage)
	if got["next"] != 2 || got["partial"] != true || items[2].Index != 9 || !items[2].Clipped {
		t.Fatal(got)
	}
	page.page = true
	page.query = "workbench"
	page.limit = 1
	got = page.result(ref, tr)
	item := got["messages"].([]fleetMessage)[0]
	if !strings.Contains(item.Text, "WorkBench") || len([]rune(item.Text)) > 80 || item.Index != 6 || got["total"] != 2 || got["next"] != 1 {
		t.Fatal(got)
	}
	page.offset = 1
	got = page.result(ref, tr)
	if got["next"] != nil || got["messages"].([]fleetMessage)[0].Index != 9 {
		t.Fatal(got)
	}
	page.offset = 0
	page.turn = "6"
	if got = page.result(ref, tr); got["total"] != 1 || got["scanned"] != 15 {
		t.Fatal(got)
	}
	page.offset = 9999
	if len(page.result(ref, tr)["messages"].([]fleetMessage)) != 0 {
		t.Fatal("out of bounds")
	}
}

func TestFleetReadTailAfterFilters(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.Local)
	tr := store.Transcript{Events: []engine.Event{
		{Type: engine.TypeAssistant, Text: "CI blocked", Time: now},
		{Type: engine.TypeAssistant, Text: "ci retry", Time: now.Add(time.Minute)},
		{Type: engine.TypeUser, Text: "CI?", Time: now.Add(2 * time.Minute)},
		{Type: engine.TypeAssistant, Text: "CI passed", Time: now.Add(3 * time.Minute)},
		{Type: engine.TypeAssistant, Text: "unrelated", Time: now.Add(4 * time.Minute)},
		{Type: engine.TypeAssistant, Text: "CI failed", Time: now.AddDate(0, 0, 1)},
	}}
	view := fleetReadOptions{tail: true, day: "2026-12-30", role: "assistant", query: "ci", limit: 2}
	got := view.result(store.Ref{}, tr)
	items := got["messages"].([]fleetMessage)
	if got["tail"] != true || got["next"] != 2 || got["total"] != 3 || len(items) != 2 || items[0].Index != 1 || items[1].Index != 3 {
		t.Fatal(got)
	}
	view.offset = 2
	got = view.result(store.Ref{}, tr)
	if got["next"] != nil || got["messages"].([]fleetMessage)[0].Index != 0 {
		t.Fatal(got)
	}
	view.offset = 99
	if len(view.result(store.Ref{}, tr)["messages"].([]fleetMessage)) != 0 {
		t.Fatal("out of bounds")
	}
}

func TestFleetReadDayEvidence(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.Local)
	tr := store.Transcript{Events: []engine.Event{
		{Type: engine.TypeAssistant, Text: "yesterday", Time: now.Add(-time.Second)},
		{Type: engine.TypeUser, Text: "request", Time: now},
		{Type: engine.TypeAssistant, Text: "result", Time: now.UTC()},
		{Type: engine.TypeAssistant, Text: "no time"},
		{Type: engine.TypeAssistant, Text: "tomorrow", Time: now.AddDate(0, 0, 1)},
	}}
	view := fleetReadOptions{day: "2026-12-30", role: "assistant", limit: 8}
	got := view.result(store.Ref{}, tr)
	if got["total"] != 1 || got["missing_time"] != 1 || got["partial"] != true || got["messages"].([]fleetMessage)[0].Index != 2 {
		t.Fatal(got)
	}
	view.role = "bogus"
	if view.validate() == nil {
		t.Fatal("invalid role accepted")
	}
	view.role = "user"
	view.day = "2026-02-30"
	if view.validate() == nil {
		t.Fatal("invalid day accepted")
	}
}
func TestFleetHumanAndAgentViews(t *testing.T) {
	t.Setenv("ONEAGENT_FLEET_SCOPE", "")
	now := time.Now()
	root := "abcf1234-0000-0000-0000-000000000001"
	other := "abcf1234-0000-0000-0000-000000000002"
	rows := []store.Session{
		{Ref: store.Ref{Machine: "mac", Engine: "codex", NativeID: other}, Title: "Worker", AgentPath: "/root/worker", Status: "completed", Updated: now},
		{Ref: store.Ref{Machine: "mac", Engine: "codex", NativeID: root}, Title: "主会话\x1b[31m\n下一行", Status: "completed", State: "open", Updated: now},
		{Ref: store.Ref{Machine: "other", Engine: "codex", NativeID: "blocked"}, Status: "completed", State: "asking", Updated: now},
	}
	var reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("unexpected %v", r.Method)
			return
		}
		switch r.URL.Path {
		case "/v1/sessions":
			json.NewEncoder(w).Encode(map[string]any{"total": len(rows), "sessions": rows})
		case "/v1/sessions/mac:codex:" + root + "/events":
			reads.Add(1)
			json.NewEncoder(w).Encode(store.Transcript{Session: rows[1].Ref.String(), Events: []engine.Event{
				{Type: engine.TypeUser, Text: "最初要求", Time: now},
				{Type: engine.TypeAssistant, Text: "outdated", Time: now},
				{Type: engine.TypeUser, Text: "最新问题", Time: now},
				{Type: engine.TypeAssistant, Text: "结论" + strings.Repeat("中文", 400) + "尚未推送", Time: now},
			}})
		case "/v1/sessions/other:codex:blocked/events":
			fmt.Fprint(w, `{"session":"wrong:codex:ref","events":[{"type":"assistant","text":"do-not-leak"}]}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfg := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfg, []byte(fmt.Sprintf("[remote]\nenabled=true\nurl=%q\ntoken='test'\n", srv.URL)), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(want int, args ...string) string {
		t.Helper()
		var out, err bytes.Buffer
		code := Main(append([]string{"--config", cfg, "fleet"}, args...), &out, &err)
		if code != want {
			t.Fatalf("exit=%d %v: %s %s", code, args, out.String(), err.String())
		}
		if want != 0 {
			return err.String()
		}
		return out.String()
	}
	s := run(0, "sessions", "--scope", "main", "--day", "today", "--limit", "1")
	if strings.ContainsAny(s, "\x1b{") || !strings.Contains(s, "in_progress") || strings.Contains(s, "Worker") || !strings.Contains(s, "--offset 1") {
		t.Fatal(s)
	}
	if err := run(1, "read", "abcf1234"); !strings.Contains(err, "ambiguous") || reads.Load() != 0 {
		t.Fatal(err)
	}
	run(1, "sessions", "--scope", "children")
	run(1, "sessions", "--brief", "--limit", "13")
	run(1, "read", rows[1].Ref.String(), "--brief", "--tail")
	s = run(0, "read", "ABCF1234000000000000000000000001", "--brief", "--chars", "80")
	if !strings.Contains(s, "结论") || !strings.Contains(s, "尚未推送") || strings.Contains(s, "outdated") {
		t.Fatal(s)
	}
	s = run(0, "sessions", "--scope", "main", "--brief", "--status", "unfinished", "--json")
	var result struct {
		Total, Gaps int
		Partial     bool
		Sessions    []struct {
			Status   string
			Reported string `json:"reported_status"`
			Reason   string
			Evidence struct {
				Messages []fleetMessage
				Partial  bool
			}
		}
	}
	if err := json.Unmarshal([]byte(s), &result); err != nil {
		t.Fatal(err)
	}
	if result.Total != 2 || result.Gaps != 1 || !result.Partial || len(result.Sessions) != 2 || strings.Contains(s, "do-not-leak") || reads.Load() != 2 {
		t.Fatal(s)
	}
	first := result.Sessions[0]
	if first.Status != "in_progress" || first.Reported != "completed" || len(first.Evidence.Messages) != 3 || !first.Evidence.Partial || result.Sessions[1].Reason != "input_required" {
		t.Fatal(s)
	}
	s = run(0, "sessions", "--scope", "subagents", "--json")
	if !strings.Contains(s, "Worker") || !strings.Contains(s, `"total":1`) {
		t.Fatal(s)
	}
	s = run(0, "sessions", "--day", "yesterday", "--json")
	if !strings.Contains(s, `"total":0`) {
		t.Fatal(s)
	}
}
