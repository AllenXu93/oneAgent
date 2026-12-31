//go:build darwin || linux

package gateway

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
)

func TestAssistantDeviceScope(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	server := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Assistant-Owner") != "personal" || r.URL.Path != "/assistant" || string(b) != `{"op":"list"}` {
			t.Errorf("unexpected upstream request: %s %s", r.URL, b)
		}
		io.WriteString(w, `{"overview":{"alarms":{"count":1,"items":[{"id":"E3","label":"汇总","state":"once","due":12345678}]}},"threads":[{"id":"a","preview":"最近回复","attention":1,"todo_count":2,"watch_count":1,"next_alarm":123,"active_runs":2,"waiting_runs":1}],"messages":[{"id":"q","operations":[{"label":"核对会话进展","status":"completed","detail":"1 个会话"}],"reading":"汇总","kind":"user","pending":true,"status":"queued","stage":"排队中","ahead":2}],"name":"助理","settings":{"key_set":true}}`)
	})}
	go server.Serve(l)
	defer server.Close()
	gw, err := New(Options{Store: memstore.New(), Mode: ModeTailnet, AssistantSocket: path, Tokens: map[string]Token{
		"desktop": {Secret: "desktop", Control: true, AssistantOwner: "personal"},
		"phone":   {Secret: "phone", AssistantOwner: "personal"},
		"other":   {Secret: "other", Control: true},
		"agent":   {Secret: "agent", Ingest: true, AssistantOwner: "personal"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	f := fixture{gateway: gw}
	for _, op := range []string{"save", "settings", "profile", "save_profile"} {
		if got := f.request(t, "POST", "/v1/assistant", "phone", `{"op":"`+op+`"}`); got.Code != 403 {
			t.Fatal(got.Code)
		}
	}
	for token, status := range map[string]int{"": 401, "desktop": 200, "phone": 200, "other": 403, "agent": 403} {
		rec := f.request(t, "POST", "/v1/assistant", token, `{"op":"list","owner":"untrusted","url":"not-allowed"}`)
		if token == "phone" {
			var got gatewayapi.AssistantSnapshot
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.Threads) != 1 || len(got.Messages) != 1 || got.Settings != nil {
				t.Fatalf("invalid phone snapshot %v: %s", err, rec.Body.String())
			}
			if got.Overview == nil || got.Overview.Alarms.Count != 1 || len(got.Overview.Alarms.Items) != 1 || got.Overview.Alarms.Items[0].Due != 12345678 {
				t.Fatal("gateway lost alarm preview")
			}
			m, th := got.Messages[0], got.Threads[0]
			if th.Preview != "最近回复" || th.Attention != 1 || th.TodoCount != 2 || th.WatchCount != 1 || th.NextAlarm != 123 || len(m.Operations) != 1 || m.Operations[0].Detail != "1 个会话" || m.Reading != "汇总" {
				t.Fatal("presentation lost")
			}
			if m.Kind != "user" || m.Status != "queued" || m.Stage != "排队中" || m.Ahead != 2 || !m.Pending || th.ActiveRuns != 2 || th.WaitingRuns != 1 {
				t.Fatalf("gateway lost runtime fields: %+v", got)
			}
		}
		if rec.Code != status {
			t.Errorf("%s: %d %s", token, rec.Code, rec.Body.String())
		}
	}
}
