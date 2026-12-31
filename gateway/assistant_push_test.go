//go:build darwin || linux

package gateway

import (
	"context"
	"encoding/json"
	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
	"github.com/AllenXu93/oneAgent/store"
	"net/http"
	"net/http/httptest"
	"testing"
)

type alertDevice struct{ d store.AssistantDevice }

func (s *alertDevice) AdvanceAssistant(_ context.Context, d store.AssistantDevice, scope string, next int64) (bool, error) {
	if s.d.Cursor != d.Cursor {
		return false, nil
	}
	s.d.Scope = scope
	s.d.Cursor = next
	return true, nil
}
func (s *alertDevice) AssistantDevices(context.Context, []string) ([]store.AssistantDevice, error) {
	return nil, nil
}
func (s *alertDevice) RemovePushToken(context.Context, string, string, string) error { return nil }

type alertRoundTrip func(*http.Request) (*http.Response, error)

func (f alertRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestAssistantPushHandoff(t *testing.T) {
	s := &alertDevice{store.AssistantDevice{NotificationDevice: store.NotificationDevice{DeviceID: "device", PushToken: "fake"}, Owner: "owner"}}
	socket := &http.Client{Transport: alertRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("X-Assistant-Owner") != "alice" {
			t.Fatal("wrong owner")
		}
		w := httptest.NewRecorder()
		if s.d.Cursor == 0 {
			w.WriteString(`{"enabled":true,"alerts":{"scope":"store001","next":8}}`)
		} else {
			w.WriteString(`{"enabled":true,"alerts":{"scope":"store001","next":9,"items":[{"id":9,"thread":"thread01","title":"private","kind":"attention"}]}}`)
		}
		return w.Result(), nil
	})}
	calls := 0
	expo := &http.Client{Transport: alertRoundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		var b struct {
			Data        map[string]string
			Body, Title string
		}
		if json.NewDecoder(r.Body).Decode(&b) != nil || b.Body != "" || b.Data["device_id"] != "device" || b.Data["assistant_id"] != "thread01" || b.Title != "oneAgent · 助理需要你跟进" {
			t.Fatal(b)
		}
		w := httptest.NewRecorder()
		w.WriteString(`{"data":{"status":"ok"}}`)
		return w.Result(), nil
	})}
	for i := 0; i < 3; i++ {
		pushAssistantPage(context.Background(), s, s.d, "alice", socket, expo, "https://mock.invalid", "")
	}
	if calls != 1 || s.d.Cursor != 9 {
		t.Fatal(calls, s.d)
	}
}

func TestAssistantPushHostRoute(t *testing.T) {
	d := store.AssistantDevice{HostID: "machine-mini", Scope: "store001", Cursor: 3, NotificationDevice: store.NotificationDevice{DeviceID: "device", PushToken: "fake"}}
	s := &alertDevice{d}
	calls := 0
	client := &http.Client{Transport: alertRoundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		var body struct{ Data map[string]string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Data["assistant_host"] != d.HostID || body.Data["assistant_scope"] != d.Scope {
			t.Fatal(body, err)
		}
		w := httptest.NewRecorder()
		w.WriteString(`{"data":{"status":"ok"}}`)
		return w.Result(), nil
	})}
	page := &gatewayapi.AssistantAlerts{Scope: d.Scope, Next: 4, Items: []gatewayapi.AssistantAlert{{Thread: "thread01", ID: 4, Kind: "alarm"}}}
	for i := 0; i < 2; i++ {
		deliverAssistantPage(t.Context(), s, s.d, page, client, "https://example.test", "")
	}
	if calls != 1 || s.d.Cursor != 4 {
		t.Fatal(calls, s.d.Cursor)
	}
}
