//go:build darwin || linux

package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/storetest"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/httpsink"
)

func TestCompletionGatewayPostgres(t *testing.T) {
	db, _ := storetest.Postgres(t)
	ctx := context.Background()
	f := newFixtureWithStore(t, db, "gpu-1")
	srv := httptest.NewServer(f.gateway)
	defer srv.Close()
	reader, err := gatewayclient.Open(gatewayclient.Options{URL: srv.URL, Token: readToken})
	if err != nil {
		t.Fatal(err)
	}
	uploader, err := httpsink.Open(httpsink.Options{URL: srv.URL, Token: ingestToken, Machine: "gpu-1"})
	if err != nil {
		t.Fatal(err)
	}
	defer uploader.Close()
	base, err := reader.TurnCompletions(ctx, 0, 1)
	if err != nil || base.Next != 1 || base.Items == nil || len(base.Items) != 0 {
		t.Fatalf("baseline %+v, %v", base, err)
	}
	const devices = "/v1/notifications/devices"
	const device = `{"device_id":"phone","push_token":"ExponentPushToken[test]","preview_titles":false}`
	check := func(method, path, token, body string, code int) {
		t.Helper()
		rec := f.request(t, method, path, token, body)
		if rec.Code != code {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
		}
	}
	check("POST", devices, ingestToken, device, 403)
	check("GET", "/v1/notifications/completions?after=1", ingestToken, "", 403)
	check("GET", "/v1/notifications/completions?after=-1", readToken, "", 400)
	check("POST", devices, readToken, device, 200)
	event := store.TurnCompletion{Session: "other:claude:n", Machine: "other", TurnID: "t", Status: "completed", Title: "private title", FinishedAt: time.Now().UTC()}
	if err = uploader.WriteCompletion(ctx, event); err == nil {
		t.Fatal("accepted other machine")
	}
	if err = db.WriteCompletion(ctx, event); err != nil {
		t.Fatal(err)
	}
	event.Session, event.Machine = "gpu-1:claude:n", "gpu-1"
	for _, id := range []string{"one", "one", "two"} {
		event.TurnID = id
		if err = uploader.WriteCompletion(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	ref, _ := store.ParseRef(event.Session)
	if err = uploader.WriteBatch(ctx, store.Session{Ref: ref, CWD: "/test"}, []store.Event{{Offset: 13, Event: engine.Event{Type: engine.TypeAssistant, Text: "test"}}}); err != nil {
		t.Fatal(err)
	}
	b := store.CompletionLinks{Ref: ref, Items: []store.CompletionLink{{Offset: 13, TurnID: "two", Turn: 2}}}
	for range 2 {
		if err = uploader.LinkCompletionEvents(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	events, _, err := db.ReadEvents(ctx, ref, 0, 10)
	if err != nil || len(events) != 1 || events[0].TurnID != "two" || events[0].Turn != 2 {
		t.Fatalf("linked %+v %v", events, err)
	}
	p, err := reader.TurnCompletions(ctx, base.Next, 1)
	if err != nil || len(p.Items) != 1 || p.Items[0].TurnID != "one" || p.Items[0].ID != p.Next {
		t.Fatalf("page %+v %v", p, err)
	}
	p, err = reader.TurnCompletions(ctx, p.Next, 10)
	if err != nil || len(p.Items) != 1 || p.Items[0].TurnID != "two" {
		t.Fatalf("page %+v %v", p, err)
	}
	current, err := reader.TurnCompletions(ctx, 0, 1)
	if err != nil || current.Next != p.Next || len(current.Items) != 0 {
		t.Fatalf("baseline %+v %v", current, err)
	}
	// A second credential cannot revoke the first one's device. Repeated
	// registration preserves pending deliveries. An unauthorized machine is skipped.
	check("POST", devices, controlToken, device, 409)
	check("DELETE", devices, controlToken, device, 200)
	check("POST", devices, readToken, device, 200)
	owner := notificationOwner("read", Token{Secret: readToken})
	for _, want := range []string{"one", "two", ""} {
		d, err := db.ClaimPush(ctx, []string{owner}, []string{"gpu-1"})
		if err != nil || (want == "" && d != nil) || (want != "" && (d == nil || d.Event.TurnID != want)) {
			t.Fatalf("claim %s = %+v %v", want, d, err)
		}
	}
	check("DELETE", devices, readToken, device, 200)
	event.TurnID = "three"
	if err = uploader.WriteCompletion(ctx, event); err != nil {
		t.Fatal(err)
	}
	if d, err := db.ClaimPush(ctx, []string{owner}, nil); err != nil || d != nil {
		t.Fatalf("revoked = %+v %v", d, err)
	}
	check("POST", devices, readToken, device, 200)
	if d, err := db.ClaimPush(ctx, []string{owner}, nil); err != nil || d != nil {
		t.Fatalf("historical push = %+v %v", d, err)
	}
	// Drive the gateway delivery loop itself through an HTTP mock.
	event.TurnID = "background"
	if err = uploader.WriteCompletion(ctx, event); err != nil {
		t.Fatal(err)
	}
	received := make(chan string, 2)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Data map[string]string `json:"data"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if payload.Data["device_id"] != "phone" {
			t.Errorf("completion binding %q", payload.Data["device_id"])
		}
		io.WriteString(w, `{"data":{"status":"ok","id":"mock-ticket"}}`)
		received <- payload.Data["turn_id"]
	}))
	defer mock.Close()
	pushCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	done := make(chan struct{})
	go func() { defer close(done); f.gateway.runExpoPush(pushCtx, mock.Client(), mock.URL, "") }()
	select {
	case got := <-received:
		if got != "background" {
			t.Errorf("background push %q", got)
		}
	case <-pushCtx.Done():
		t.Error("background push timed out")
	}
	cancel()
	<-done
	if d, err := db.ClaimPush(ctx, []string{owner}, nil); err != nil || d != nil {
		t.Fatalf("duplicate delivery %+v %v", d, err)
	}
}

func TestCompletionPushConcurrentClaim(t *testing.T) {
	db, _ := storetest.Postgres(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	const owner = "phone-bearer"
	device := store.NotificationDevice{DeviceID: "phone", PushToken: "ExponentPushToken[concurrent]"}
	if err := db.SetNotificationDevice(ctx, owner, device, false); err != nil {
		t.Fatal(err)
	}
	event := store.TurnCompletion{Session: "gpu-1:claude:n", Machine: "gpu-1", TurnID: "terminal",
		Status: store.StatusCompleted, FinishedAt: time.Now().UTC()}
	if err := db.WriteCompletion(ctx, event); err != nil {
		t.Fatal(err)
	}
	const workers = 12
	start := make(chan struct{})
	deliveries := make(chan store.PushDelivery, workers)
	var group sync.WaitGroup
	for range workers {
		group.Go(func() {
			<-start
			delivery, err := db.ClaimPush(ctx, []string{owner}, nil)
			if err != nil {
				t.Error(err)
			} else if delivery != nil {
				deliveries <- *delivery
			}
		})
	}
	close(start)
	group.Wait()
	close(deliveries)
	if len(deliveries) != 1 {
		t.Fatalf("claimed same device and turn %d times", len(deliveries))
	}
	if delivery := <-deliveries; delivery.Event.TurnID != event.TurnID || delivery.Device != device {
		t.Fatalf("unexpected delivery %+v", delivery)
	}
}

func TestCompletionPushRegistrationRotation(t *testing.T) {
	for _, account := range []struct{ name, bearer string }{
		{"read", readToken}, {"control", controlToken},
	} {
		t.Run(account.name, func(t *testing.T) {
			db, _ := storetest.Postgres(t)
			ctx := t.Context()
			f := newFixtureWithStore(t, db)
			const route = "/v1/notifications/devices"
			old := store.NotificationDevice{DeviceID: "11111111-1111-4111-8111-111111111111", PushToken: "ExponentPushToken[rotated]"}
			next := old
			next.DeviceID = "22222222-2222-4222-8222-222222222222"
			request := func(method, bearer string, registration store.NotificationDevice, status int) {
				t.Helper()
				body, err := json.Marshal(registration)
				if err != nil {
					t.Fatal(err)
				}
				if r := f.request(t, method, route, bearer, string(body)); r.Code != status {
					t.Fatalf("%s registration: %d %s", method, r.Code, r.Body)
				}
			}
			request(http.MethodPost, readToken, old, http.StatusOK)
			claim := func(turn, owner string) store.PushDelivery {
				t.Helper()
				err := db.WriteCompletion(ctx, store.TurnCompletion{
					Session: "gpu-1:claude:n", Machine: "gpu-1", TurnID: turn,
					Status: store.StatusCompleted, FinishedAt: time.Now().UTC(),
				})
				if err != nil {
					t.Fatal(err)
				}
				delivery, err := db.ClaimPush(ctx, []string{owner}, nil)
				if err != nil || delivery == nil || delivery.Event.TurnID != turn {
					t.Fatalf("claim %s: %+v %v", turn, delivery, err)
				}
				return *delivery
			}
			oldOwner := notificationOwner("read", Token{Secret: readToken})
			oldDelivery := claim("old", oldOwner)
			request(http.MethodPost, account.bearer, next, http.StatusConflict)
			request(http.MethodDelete, readToken, old, http.StatusOK)
			request(http.MethodPost, account.bearer, next, http.StatusOK)
			// Delayed logout and the old delivery's DeviceNotRegistered
			// cleanup must leave the new registration with the same token intact.
			request(http.MethodDelete, readToken, old, http.StatusOK)
			if err := db.RemovePushToken(ctx, oldDelivery.Owner, oldDelivery.Device.DeviceID, oldDelivery.Device.PushToken); err != nil {
				t.Fatal(err)
			}
			newOwner := notificationOwner(account.name, Token{Secret: account.bearer})
			newDelivery := claim("new", newOwner)
			delivered := make(chan string, 2)
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload struct {
					Data map[string]string `json:"data"`
				}
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
				}
				io.WriteString(w, `{"data":{"status":"ok"}}`)
				delivered <- payload.Data["device_id"]
			}))
			defer mock.Close()
			// The same Expo token can receive both messages out of order.
			// The old claim must still carry the old registration identifier.
			for _, delivery := range []store.PushDelivery{newDelivery, oldDelivery} {
				if _, err := sendExpo(ctx, mock.Client(), mock.URL, "", delivery); err != nil {
					t.Fatal(err)
				}
			}
			if current, previous := <-delivered, <-delivered; current != next.DeviceID || previous != old.DeviceID {
				t.Fatalf("payload bindings = %q, %q", current, previous)
			}
		})
	}
}

func TestCompletionExpoMock(t *testing.T) {
	for _, preview := range []bool{false, true} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			var body map[string]any
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Error(err)
			}
			data := body["data"].(map[string]any)
			if len(data) != 4 || data["session"] != "m:e:n" || data["turn_id"] != "t" || data["status"] != "failed" || data["device_id"] != "installation" ||
				body["channelId"] != "expo_notifications_fallback_notification_channel" ||
				body["title"] != "oneAgent · 任务失败" || strings.Contains(string(raw), "private") != preview || body["sound"] != nil {
				t.Errorf("payload %s", raw)
			}
			if r.Header.Get("Authorization") != "Bearer test-secret" {
				t.Error("missing access token")
			}
			io.WriteString(w, `{"data":{"status":"error","details":{"error":"DeviceNotRegistered"}}}`)
		}))
		p := store.PushDelivery{Event: store.TurnCompletion{Session: "m:e:n", TurnID: "t", Status: "failed", Title: "private"}, Device: store.NotificationDevice{DeviceID: "installation", PushToken: "ExponentPushToken[test]", PreviewTitles: preview}}
		inactive, err := sendExpo(context.Background(), srv.Client(), srv.URL, "test-secret", p)
		srv.Close()
		if !inactive || err != nil {
			t.Fatalf("inactive %v, err %v", inactive, err)
		}
	}
}

type failedExpoTransport struct{}

func (failedExpoTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return nil, errors.New("transport echoed ExponentPushToken[secret] and " + r.Header.Get("Authorization"))
}

func TestCompletionExpoErrorsRedactCredentials(t *testing.T) {
	client := &http.Client{Transport: failedExpoTransport{}}
	delivery := store.PushDelivery{Device: store.NotificationDevice{PushToken: "ExponentPushToken[secret]"}}
	inactive, err := sendExpo(context.Background(), client, "http://mock.invalid", "access-secret", delivery)
	if inactive || err == nil || err.Error() != "Expo request failed" {
		t.Fatalf("unexpected error %v, inactive %v", err, inactive)
	}
}

func TestCompletionFallbackIsReadOnly(t *testing.T) {
	f := newFixture(t)
	const managedID = "0123456789abcdef01234567"
	ref := store.ManagedCompletionRef("gpu-1", "claude", managedID)
	ingest(t, f, store.Session{Ref: ref, ManagedID: managedID, Status: store.StatusFailed, Updated: time.Now().UTC()},
		store.Event{Event: engine.Event{Type: engine.TypeError, Text: "failed", TurnID: "early-turn"}})
	route := "/v1/sessions/" + ref.String()
	for _, command := range []struct{ path, body string }{
		{route + "/messages", `{"text":"try again"}`},
		{route + "/steer", `{"turn_id":"early-turn"}`},
		{route + "/remove", `{"turn_id":"early-turn"}`},
		{route + "/cancel", `{"managed_id":"` + managedID + `","turn_id":"early-turn"}`},
		{route + "/stop", ""},
		{route + "/archive", `{"archived":true}`},
		{"/v1/sessions", `{"machine":"gpu-1","engine":"claude","cwd":"/repo","prompt":"fork","fork":true,"resume":"` + ref.NativeID + `"}`},
	} {
		r := f.request(t, http.MethodPost, command.path, controlToken, command.body)
		if r.Code != http.StatusForbidden || !strings.Contains(r.Body.String(), "read-only") {
			t.Errorf("POST %s: %d %s", command.path, r.Code, r.Body)
		}
	}
	if len(f.commands) != 0 {
		t.Fatalf("dispatched commands for fallback: %+v", f.commands)
	}
	for _, path := range []string{route, route + "/events"} {
		if r := f.request(t, http.MethodGet, path, readToken, ""); r.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, r.Code, r.Body)
		}
	}
	srv := httptest.NewServer(f.gateway)
	defer srv.Close()
	ws := dialStream(t, srv, readToken)
	sendStream(t, ws, streamRequest{Op: "watch", Session: ref.String(), View: "chat"})
	page := readStream(t, ws)
	if page.Type != "transcript" || page.Session != ref.String() || len(page.Events) != 1 || page.Events[0].TurnID != "early-turn" {
		t.Fatalf("fallback watch: %+v", page)
	}
}
