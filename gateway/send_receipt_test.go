//go:build darwin || linux

package gateway

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/store"
)

func TestPlainSendReceiptSurvivesTimeoutAndAdoption(t *testing.T) {
	db := memstore.New()
	if err := db.Heartbeat(t.Context(), "gpu"); err != nil {
		t.Fatal(err)
	}
	if err := db.WriteMachine(t.Context(), "gpu", store.MachineInfo{CommandVersion: store.CommandVersion}); err != nil {
		t.Fatal(err)
	}
	ref := store.Ref{Machine: "gpu", Engine: "claude", NativeID: "native"}
	row := store.Session{Ref: ref, CWD: "/repo"}
	if err := db.WriteBatch(t.Context(), row, nil); err != nil {
		t.Fatal(err)
	}
	other := row
	other.Ref.NativeID = "other"
	if err := db.WriteBatch(t.Context(), other, nil); err != nil {
		t.Fatal(err)
	}
	gateway, err := New(Options{Store: db, Mode: ModeTailnet, Timeout: 50 * time.Millisecond, Tokens: map[string]Token{
		"sender": {Secret: controlToken, Control: true},
		"other":  {Secret: "other", Control: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{gateway: gateway}
	sendPath := "/v1/sessions/" + ref.String() + "/messages"
	body := `{"text":"repeat","request_id":"one_message_request"}`
	if response := f.request(t, http.MethodPost, sendPath, controlToken, body); response.Code != http.StatusGatewayTimeout {
		t.Fatalf("timed out send = %d %s", response.Code, response.Body)
	}
	receipt := func(path, token, state string) {
		t.Helper()
		response := f.request(t, http.MethodGet, path+"/one_message_request", token, "")
		var got store.SendReceipt
		if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if response.Code != http.StatusOK || got.State != state {
			t.Fatalf("receipt = %d %+v, want %s", response.Code, got, state)
		}
	}
	receipt(sendPath, controlToken, store.SendPending)
	id, payload, err := db.Claim(t.Context(), ref.Machine)
	var command store.Command
	if err != nil || id == 0 || json.Unmarshal(payload, &command) != nil ||
		command.Kind != "send_message" || command.NativeID != ref.NativeID ||
		command.ID != "" || command.RequiredVersion() != 6 {
		t.Fatalf("queued send = %d %+v %v", id, command, err)
	}
	if err = db.Finish(t.Context(), id, `{"mode":"started","turn_id":"turn_1"}`, ""); err != nil {
		t.Fatal(err)
	}
	row.ManagedID = "adopted"
	if err = db.WriteBatch(t.Context(), row, nil); err != nil {
		t.Fatal(err)
	}
	response := f.request(t, http.MethodPost, sendPath, controlToken, body)
	if response.Code != http.StatusAccepted {
		t.Fatalf("retry = %d %s", response.Code, response.Body)
	}
	receipt(sendPath, controlToken, store.SendAccepted)
	receipt(sendPath, "other", store.SendUnknown)
	receipt("/v1/sessions/"+other.Ref.String()+"/messages", controlToken, store.SendUnknown)
	if response := f.request(t, http.MethodPost, sendPath, controlToken, `{"text":"edited","request_id":"one_message_request"}`); response.Code != http.StatusConflict {
		t.Fatalf("reused request for different text = %d %s", response.Code, response.Body)
	}
	if replayed, _, err := db.Claim(t.Context(), ref.Machine); err != nil || replayed != 0 {
		t.Fatalf("retry queued an extra command: %d %v", replayed, err)
	}
}

func TestPlainSendRetrySurvivesLegacyAdoptionAndDaemonUpgrade(t *testing.T) {
	db := memstore.New()
	ref := store.Ref{Machine: "legacy", Engine: "claude", NativeID: "n1"}
	if err := db.Heartbeat(t.Context(), ref.Machine); err != nil {
		t.Fatal(err)
	}
	row := store.Session{Ref: ref, CWD: "/repo"}
	if err := db.WriteBatch(t.Context(), row, nil); err != nil {
		t.Fatal(err)
	}
	gw, err := New(Options{Store: db, Mode: ModeTailnet, Timeout: 50 * time.Millisecond, Tokens: map[string]Token{
		"sender": {Secret: controlToken, Control: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{gateway: gw}
	path := "/v1/sessions/" + ref.String() + "/messages"
	post := func(body string, status int) {
		t.Helper()
		if res := f.request(t, http.MethodPost, path, controlToken, body); res.Code != status {
			t.Fatalf("send = %d %s, want %d", res.Code, res.Body, status)
		}
	}

	const body = `{"text":"same","request_id":"rolling_message_request"}`
	post(body, http.StatusGatewayTimeout)
	id, payload, err := db.Claim(t.Context(), ref.Machine)
	var first store.Command
	if err != nil || id == 0 || json.Unmarshal(payload, &first) != nil ||
		first.Kind != "run" || first.Resume != ref.NativeID || first.RequestDigest == "" {
		t.Fatalf("legacy command = %d %+v %v", id, first, err)
	}

	// Adoption changes the legacy implementation to ordinary send. A daemon
	// upgrade then makes the route choose send_message. Keep using the same ID.
	row.ManagedID = "adopted"
	if err := db.WriteBatch(t.Context(), row, nil); err != nil {
		t.Fatal(err)
	}
	post(`{"text":"same","request_id":"rolling_message_request","managed_id":"adopted","images":[]}`, http.StatusGatewayTimeout)
	if err := db.WriteMachine(t.Context(), ref.Machine, store.MachineInfo{CommandVersion: store.CommandVersion}); err != nil {
		t.Fatal(err)
	}
	post(body, http.StatusGatewayTimeout)
	if other, _, err := db.Claim(t.Context(), ref.Machine); err != nil || other != 0 {
		t.Fatalf("retry enqueued a second command: %d %v", other, err)
	}
	if err := db.Finish(t.Context(), id, `{"id":"adopted","turn_id":"original_turn"}`, ""); err != nil {
		t.Fatal(err)
	}
	post(body, http.StatusAccepted)
	post(`{"text":"edited","request_id":"rolling_message_request"}`, http.StatusConflict)
}
