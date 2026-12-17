//go:build darwin || linux

package gateway

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/AllenXu93/oneAgent/internal/storetest"
	"github.com/AllenXu93/oneAgent/store"
)

func TestSessionFlagsThroughGateway(t *testing.T) {
	f := newFixture(t, "gpu-1")
	const path = "/v1/sessions/flags"
	const body = `{"gpu-1:claude:managed":{"pin":{"value":true,"at":12},"follow":{"value":true,"at":14}}}`
	if got := f.request(t, http.MethodPost, path, readToken, body); got.Code != http.StatusForbidden {
		t.Fatalf("read token: %d", got.Code)
	}
	if got := f.request(t, http.MethodPost, path, controlToken, `{"other:codex:n1":{"pin":{"value":true,"at":1}}}`); got.Code != http.StatusForbidden {
		t.Fatalf("machine allowlist: %d", got.Code)
	}
	if got := f.request(t, http.MethodPost, path, controlToken, body); got.Code != http.StatusOK {
		t.Fatal(got.Body)
	}
	list := f.request(t, http.MethodGet, "/v1/sessions", readToken, "")
	var result struct {
		Sessions []store.Session `json:"sessions"`
	}
	if err := json.Unmarshal(list.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	for _, row := range result.Sessions {
		if row.Ref.String() == "gpu-1:claude:managed" && row.Pin.Value && row.Follow.Value {
			return
		}
	}
	t.Fatalf("missing flags: %+v", result)
}

func TestSessionFlagsStorage(t *testing.T) {
	storetest.EachWithCoordinator(t, func(t *testing.T, db store.Store, _ string) {
		flags := db.(store.SessionFlagStore)
		ref := store.Ref{Machine: "mac", Engine: "codex", NativeID: "n"}
		for _, change := range []store.SessionFlags{
			{Pin: store.SessionFlag{Value: true, At: 2}},
			{Follow: store.SessionFlag{Value: true, At: 3}},
			{Pin: store.SessionFlag{At: 5}},
			{Pin: store.SessionFlag{Value: true, At: 1}},
		} {
			if err := flags.SetSessionFlags(t.Context(), map[string]store.SessionFlags{ref.String(): change}); err != nil {
				t.Fatal(err)
			}
		}
		got, err := flags.SessionFlags(t.Context(), []store.Ref{ref})
		f := got[ref.String()]
		if err != nil || f.Pin.Value || f.Pin.At != 5 || !f.Follow.Value || f.Follow.At != 3 {
			t.Fatalf("independent edits: %+v, %v", got, err)
		}
	})
}
