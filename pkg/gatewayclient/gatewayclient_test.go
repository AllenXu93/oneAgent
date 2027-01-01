//go:build darwin || linux

package gatewayclient

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/store"
)

// server starts a fake gateway and records the one request it receives.
type server struct {
	request *http.Request
	body    map[string]any
}

func newServer(t *testing.T, status int, response string) (*server, *Client) {
	t.Helper()
	s := &server{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.request = r
		if r.Body != nil {
			data, _ := io.ReadAll(r.Body)
			if len(data) > 0 {
				_ = json.Unmarshal(data, &s.body)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, response)
	}))
	t.Cleanup(ts.Close)
	c, err := Open(Options{URL: ts.URL, Token: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	return s, c
}

func TestListSendsEveryFilter(t *testing.T) {
	s, c := newServer(t, http.StatusOK, `{"sessions":[{"machine":"gpu-1"}],"total":1}`)
	rows, total, err := c.List(context.Background(), store.SessionQuery{
		Machine: "gpu-1", Engine: "claude", CWD: "/repo", Workspace: "oneagent",
		WorkspaceID: "git:example.com/oneagent", Active: true, Managed: true, Archived: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Machine != "gpu-1" || total != 1 {
		t.Fatalf("rows = %+v, total = %d", rows, total)
	}
	if got := s.request.Header.Get("Authorization"); got != "Bearer secret" {
		t.Fatalf("authorization = %q", got)
	}
	q := s.request.URL.Query()
	for name, want := range map[string]string{
		"machine": "gpu-1", "engine": "claude", "cwd": "/repo",
		"workspace": "oneagent", "workspace_id": "git:example.com/oneagent",
		"active": "true", "managed": "true", "archived": "true", "limit": "0",
	} {
		if got := q.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestListRejectsAnError(t *testing.T) {
	_, c := newServer(t, http.StatusForbidden, `{"error":"this token is read-only"}`)
	_, _, err := c.List(context.Background(), store.SessionQuery{})
	if err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("err = %v, want the gateway's message", err)
	}
}

func TestReadAsksForTheWholeTranscript(t *testing.T) {
	s, c := newServer(t, http.StatusOK, `{"session":"gpu-1:claude:n1","status":"completed","events":[],"next_cursor":3}`)
	ref := store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "n1"}
	got, err := c.Read(context.Background(), fleet.ReadParams{Ref: ref, Raw: true})
	if err != nil {
		t.Fatal(err)
	}
	if got.Next != 3 || got.Session != ref.String() {
		t.Fatalf("transcript = %+v", got)
	}
	if got := s.request.URL.Path; got != "/v1/sessions/gpu-1:claude:n1/events" {
		t.Fatalf("path = %q", got)
	}
	q := s.request.URL.Query()
	if q.Get("view") != "raw" || q.Get("all") != "true" {
		t.Fatalf("query = %v, want raw and all", q)
	}
}

// A reader that joins pages keeps the stored events: a page canonicalized on
// its own would number its turns from one.
func TestReadPagesWithoutCanonicalizing(t *testing.T) {
	s, c := newServer(t, http.StatusOK, `{"events":[],"next_cursor":7}`)
	ref := store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "n1"}
	if _, err := c.Read(context.Background(), fleet.ReadParams{Ref: ref, Raw: true, After: 3, SkipCanonical: true}); err != nil {
		t.Fatal(err)
	}
	q := s.request.URL.Query()
	if q.Get("after") != "3" || q.Get("skip_canonical") != "true" || q.Get("all") != "" {
		t.Fatalf("query = %v, want an after page without canonicalization", q)
	}
}

func TestMachineReadsTheRemoteCatalog(t *testing.T) {
	s, c := newServer(t, http.StatusOK, `{"clis":[{"cli":"claude","name":"Claude Code","installed":true,"capabilities":{"efforts":["low","high"]}}],"models":{"claude":{"default":"m1","models":[{"id":"m1"}]}}}`)
	info, err := c.Machine(context.Background(), "gpu 1")
	if err != nil {
		t.Fatal(err)
	}
	if got := s.request.URL.EscapedPath(); got != "/v1/machines/gpu%201" {
		t.Fatalf("escaped path = %q", got)
	}
	if len(info.CLIs) != 1 || info.CLIs[0].CLI != "claude" || len(info.CLIs[0].Capabilities.Efforts) != 2 {
		t.Fatalf("clis = %+v", info.CLIs)
	}
	if info.Models["claude"].Default != "m1" {
		t.Fatalf("models = %+v", info.Models)
	}
}

func TestDispatchMapsCommandsToRoutes(t *testing.T) {
	ref := store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "n1"}
	cases := []struct {
		name    string
		path    string
		check   func(map[string]any) bool
		command store.Command
	}{
		{
			name: "interactive", path: "/v1/sessions/interactive",
			command: store.Command{Kind: "run", Engine: "pi", Prompt: "hi", CWD: "/repo", Interactive: true},
			check:   func(body map[string]any) bool { return body["machine"] == "gpu-1" && body["engine"] == "pi" },
		}, {
			name: "run", path: "/v1/sessions",
			command: store.Command{Kind: "run", Engine: "claude", CWD: "/repo", Resume: "n1", Fork: true, Name: "branch", Prompt: "hi"},
			check: func(body map[string]any) bool {
				return body["machine"] == "gpu-1" && body["resume"] == "n1" && body["fork"] == true && body["name"] == "branch"
			},
		},
		{
			name: "explicit fork", path: "/v1/sessions/fork",
			command: store.Command{Kind: "fork", Engine: "agy", Resume: "src", CWD: "/repo", Prompt: "next", ForkTarget: &engine.ForkTarget{Kind: engine.ForkAfter, ID: "m"}},
			check: func(body map[string]any) bool {
				target, ok := body["target"].(map[string]any)
				return ok && target["kind"] == "after" && target["id"] == "m" && body["resume"] == "src"
			},
		}, {
			name: "copy Agy reply", path: "/v1/sessions/copy-history",
			command: store.Command{Kind: "run", Engine: "agy", Resume: "source", Fork: true, ForkAt: store.AgyCopyPrefix + "msg_selected", CWD: "/repo", Prompt: "follow-up"},
			check: func(body map[string]any) bool {
				return body["resume"] == "source" && body["fork"] == true && body["fork_at"] == store.AgyCopyPrefix+"msg_selected" && body["prompt"] == "follow-up"
			},
		},
		{
			name: "send", path: "/v1/sessions/gpu-1:claude:n1/messages",
			command: store.Command{Kind: "send", ID: "m1", Engine: "claude", NativeID: "n1", Text: "hi", Queue: true},
			check: func(body map[string]any) bool {
				return body["text"] == "hi" && body["queue"] == true && body["managed_id"] == "m1"
			},
		},
		{
			name: "steer", path: "/v1/sessions/gpu-1:claude:n1/steer",
			command: store.Command{Kind: "steer", ID: "m1", Engine: "claude", NativeID: "n1", TurnID: "t1"},
			check: func(body map[string]any) bool {
				return body["turn_id"] == "t1" && body["managed_id"] == "m1"
			},
		},
		{
			name: "remove", path: "/v1/sessions/gpu-1:claude:n1/remove",
			command: store.Command{Kind: "remove", ID: "m1", Engine: "claude", NativeID: "n1", TurnID: "t1"},
			check:   func(body map[string]any) bool { return body["turn_id"] == "t1" },
		},
		{
			name: "cancel", path: "/v1/sessions/gpu-1:claude:n1/cancel",
			command: store.Command{Kind: "cancel", ID: "m1", Engine: "claude", NativeID: "n1", TurnID: "t1"},
			check:   func(body map[string]any) bool { return body["turn_id"] == "t1" },
		},
		{
			name: "stop", path: "/v1/sessions/gpu-1:claude:n1/stop",
			command: store.Command{Kind: "stop", ID: "m1", Engine: "claude", NativeID: "n1"},
			check:   func(body map[string]any) bool { return body["managed_id"] == "m1" },
		},
		{
			name: "create workspace", path: "/v1/workspaces/create",
			command: store.Command{Kind: "workspace_create", Name: "project", Paths: []string{"/repo/project"}, CreateMissing: true},
			check: func(body map[string]any) bool {
				return body["machine"] == "gpu-1" && body["name"] == "project" && body["create_missing"] == true
			},
		},
		{
			name: "archive", path: "/v1/sessions/gpu-1:claude:n1/archive",
			command: store.Command{Kind: "archive", ID: "m1", Engine: "claude", NativeID: "n1", Archived: true},
			check: func(body map[string]any) bool {
				return body["archived"] == true && body["managed_id"] == "m1"
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, c := newServer(t, http.StatusAccepted, `{"result":{"mode":"started"}}`)
			out, err := c.Dispatch(context.Background(), ref.Machine, tc.command)
			if err != nil {
				t.Fatal(err)
			}
			if out != `{"mode":"started"}` {
				t.Fatalf("result = %q", out)
			}
			if s.request.Method != http.MethodPost {
				t.Fatalf("method = %s", s.request.Method)
			}
			if s.request.URL.Path != tc.path {
				t.Fatalf("path = %q, want %q", s.request.URL.Path, tc.path)
			}
			if !tc.check(s.body) {
				t.Fatalf("body = %v", s.body)
			}
		})
	}
}

func TestDispatchNeedsARefForManagedCommands(t *testing.T) {
	_, c := newServer(t, http.StatusAccepted, `{"result":{}}`)
	_, err := c.Dispatch(context.Background(), "gpu-1", store.Command{Kind: "send", ID: "m1", Text: "hi"})
	if err == nil || !strings.Contains(err.Error(), "engine and native id") {
		t.Fatalf("err = %v", err)
	}
}

func TestDispatchReturnsAStringResult(t *testing.T) {
	_, c := newServer(t, http.StatusAccepted, `{"result":"plain output"}`)
	out, err := c.Dispatch(context.Background(), "gpu-1", store.Command{
		Kind: "run", Engine: "claude", CWD: "/repo", Prompt: "hi",
	})
	if err != nil {
		t.Fatal(err)
	}
	if out != "plain output" {
		t.Fatalf("result = %q", out)
	}
}

func TestOpenRejectsMissingParts(t *testing.T) {
	if _, err := Open(Options{URL: "not a url", Token: "x"}); err == nil {
		t.Fatal("a bad url was accepted")
	}
	if _, err := Open(Options{URL: "https://example.com"}); err == nil {
		t.Fatal("a missing token was accepted")
	}
}

// A client with a CA trusts the certificate the gateway serves; this also
// exercises the transport setup and the request timeout.
func TestClientUsesTheConfiguredTimeout(t *testing.T) {
	c, err := Open(Options{URL: "https://example.com", Token: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if c.client.Timeout != time.Minute {
		t.Fatalf("timeout = %v", c.client.Timeout)
	}
}

func TestMachineReadsLargeSkillCatalog(t *testing.T) {
	info := store.MachineInfo{Skills: map[string][]store.Skill{"codex": {}}}
	for i := 0; i < 32; i++ {
		info.Skills["codex"] = append(info.Skills["codex"], store.Skill{Name: "review", Body: strings.Repeat("<", 64<<10)})
	}
	body, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	_, client := newServer(t, http.StatusOK, string(body))
	got, err := client.Machine(context.Background(), "gpu-1")
	if err != nil || len(got.Skills["codex"]) != 32 || got.Skills["codex"][31].Body != info.Skills["codex"][31].Body {
		t.Fatalf("catalog was truncated: %v", err)
	}
}

func TestScheduleOperations(t *testing.T) {
	for _, tc := range []struct{ action, method, path, reply string }{
		{"list", "GET", "/v1/schedules", "[]"}, {"create", "POST", "/v1/schedules", `{"id":"a"}`},
		{"pause", "PATCH", "/v1/schedules/a", "{}"}, {"resume", "PATCH", "/v1/schedules/a", "{}"},
		{"delete", "DELETE", "/v1/schedules/a", ""}, {"runs", "GET", "/v1/schedules/a/runs", "[]"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			status := 200
			if tc.action == "delete" {
				status = 204
			}
			s, c := newServer(t, status, tc.reply)
			res, err := c.Schedules(t.Context(), store.ScheduleRequest{Action: tc.action, ID: "a", Rule: &store.Schedule{Name: "task"}})
			if err != nil || s.request.Method != tc.method || s.request.URL.Path != tc.path {
				t.Fatal(s.request, err)
			}
			if tc.method == "PATCH" && s.body["action"] != tc.action {
				t.Fatal(s.body)
			}
			if tc.action == "create" && (s.body["name"] != "task" || res.Rule.ID != "a") {
				t.Fatal(res)
			}
		})
	}
}
