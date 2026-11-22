//go:build darwin || linux

package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

func uploadBody(machine, nativeID, text string) string {
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	return fmt.Sprintf(`{
		"session":{"machine":%q,"engine":"claude","native_id":%q,"cwd":"/repo","status":"completed","updated_at":%q},
		"events":[{"offset":0,"index":0,"event":{"ts":%q,"type":"user","text":%q}}]
	}`, machine, nativeID, ts, ts, text)
}

func TestIngestBatchWritesASession(t *testing.T) {
	f := newFixture(t)
	rec := f.request(t, http.MethodPost, "/v1/ingest/sessions", ingestToken, uploadBody("gpu-1", "uploaded", "from the daemon"))
	if rec.Code != http.StatusOK {
		t.Fatalf("upload = %d: %s", rec.Code, rec.Body.String())
	}
	rec = f.request(t, http.MethodGet, "/v1/sessions/gpu-1%3Aclaude%3Auploaded/events?view=full", readToken, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("read = %d: %s", rec.Code, rec.Body.String())
	}
	var transcript store.Transcript
	if err := json.Unmarshal(rec.Body.Bytes(), &transcript); err != nil {
		t.Fatal(err)
	}
	if len(transcript.Events) != 1 || transcript.Events[0].Text != "from the daemon" {
		t.Fatalf("events = %+v, want the uploaded user event", transcript.Events)
	}
}

func TestIngestTokenIsNotAReaderOrWriter(t *testing.T) {
	f := newFixture(t)
	if rec := f.request(t, http.MethodGet, "/v1/sessions", ingestToken, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("ingest token read = %d, want 403", rec.Code)
	}
	if rec := f.request(t, http.MethodPost, "/v1/sessions/gpu-1:claude:managed/messages", ingestToken, `{"text":"x"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("ingest token send = %d, want 403", rec.Code)
	}
	if rec := f.request(t, http.MethodPost, "/v1/ingest/heartbeat", controlToken, `{"machine":"gpu-1"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("control token upload = %d, want 403", rec.Code)
	}
}

func TestIngestTokenIsBoundToItsMachine(t *testing.T) {
	f := newFixture(t)
	if rec := f.request(t, http.MethodPost, "/v1/ingest/sessions", ingestToken, uploadBody("gpu-2", "nope", "x")); rec.Code != http.StatusForbidden {
		t.Fatalf("other machine upload = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	if rec := f.request(t, http.MethodPost, "/v1/ingest/heartbeat", ingestToken, `{"machine":"gpu-2"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("other machine heartbeat = %d, want 403", rec.Code)
	}
}

func TestIngestHeartbeatMarksTheMachineOnline(t *testing.T) {
	f := newFixture(t)
	if rec := f.request(t, http.MethodPost, "/v1/ingest/heartbeat", ingestToken, `{"machine":"gpu-1"}`); rec.Code != http.StatusOK {
		t.Fatalf("heartbeat = %d: %s", rec.Code, rec.Body.String())
	}
	online, err := f.gateway.store.Online(context.Background(), "gpu-1")
	if err != nil {
		t.Fatal(err)
	}
	if !online {
		t.Fatal("machine should be online after its heartbeat")
	}
}

func TestIngestDeleteRemovesTheSession(t *testing.T) {
	f := newFixture(t)
	if rec := f.request(t, http.MethodPost, "/v1/ingest/sessions", ingestToken, uploadBody("gpu-1", "gone", "x")); rec.Code != http.StatusOK {
		t.Fatalf("upload = %d", rec.Code)
	}
	rec := f.request(t, http.MethodPost, "/v1/ingest/sessions/delete", ingestToken,
		`{"machine":"gpu-1","engine":"claude","native_id":"gone"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete = %d: %s", rec.Code, rec.Body.String())
	}
	rec = f.request(t, http.MethodGet, "/v1/sessions/gpu-1%3Aclaude%3Agone", readToken, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("read after delete = %d, want 404", rec.Code)
	}
}

func TestIngestClaimsAndFinishesACommand(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	id, err := f.gateway.store.Enqueue(ctx, "gpu-1", store.Command{Kind: "run", Engine: "claude", CWD: "/repo", Prompt: "go"})
	if err != nil {
		t.Fatal(err)
	}
	rec := f.request(t, http.MethodPost, "/v1/ingest/commands/claim", ingestToken, `{"machine":"gpu-1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("claim = %d: %s", rec.Code, rec.Body.String())
	}
	var claimed struct {
		ID      int64           `json:"id"`
		Payload json.RawMessage `json:"payload"`
	}
	if err = json.Unmarshal(rec.Body.Bytes(), &claimed); err != nil {
		t.Fatal(err)
	}
	if claimed.ID != id {
		t.Fatalf("claim id = %d, want %d", claimed.ID, id)
	}
	var command store.Command
	if err = json.Unmarshal(claimed.Payload, &command); err != nil {
		t.Fatal(err)
	}
	if command.Kind != "run" || command.Prompt != "go" {
		t.Fatalf("payload = %+v, want the enqueued run", command)
	}

	otherID, err := f.gateway.store.Enqueue(ctx, "gpu-2", store.Command{Kind: "turn_result"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = f.gateway.store.Claim(ctx, "gpu-2"); err != nil {
		t.Fatal(err)
	}
	outside := f.request(t, http.MethodPost, fmt.Sprintf("/v1/ingest/commands/%d/finish", otherID), ingestToken,
		`{"machine":"gpu-1","output":"another machine's command"}`)
	if outside.Code != http.StatusNotFound {
		t.Fatalf("wrong machine finished command: %d %s", outside.Code, outside.Body)
	}
	rec = f.request(t, http.MethodPost, fmt.Sprintf("/v1/ingest/commands/%d/finish", id), ingestToken,
		`{"machine":"gpu-1","output":"{\"ok\":true}"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("finish = %d: %s", rec.Code, rec.Body.String())
	}
	output, failure, done, err := f.gateway.store.Result(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !done || failure != "" || output != `{"ok":true}` {
		t.Fatalf("result = %q %q done=%v", output, failure, done)
	}

	// A claimed command is not handed out twice.
	rec = f.request(t, http.MethodPost, "/v1/ingest/commands/claim", ingestToken, `{"machine":"gpu-1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("second claim = %d", rec.Code)
	}
	claimed.ID, claimed.Payload = 0, nil
	if err = json.Unmarshal(rec.Body.Bytes(), &claimed); err != nil {
		t.Fatal(err)
	}
	if claimed.ID != 0 {
		t.Fatalf("second claim id = %d, want 0", claimed.ID)
	}
}

func TestIngestMachineAcceptsCollectedSkillBodies(t *testing.T) {
	f := newFixture(t)
	skills := make([]store.Skill, 32)
	for i := range skills {
		skills[i] = store.Skill{Name: fmt.Sprintf("skill-%d", i), Body: strings.Repeat("<", 64<<10)}
	}
	info := store.MachineInfo{Skills: map[string][]store.Skill{"codex": skills}}
	body, err := json.Marshal(machineInfoRequest{Machine: "gpu-1", Info: info})
	if err != nil {
		t.Fatal(err)
	}
	rec := f.request(t, http.MethodPost, "/v1/ingest/machine", ingestToken, string(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("upload = %d: %s", rec.Code, rec.Body.String())
	}
	got, err := f.gateway.store.ReadMachine(context.Background(), "gpu-1")
	if err != nil || len(got.Skills["codex"]) != len(skills) || got.Skills["codex"][31].Body != skills[31].Body {
		t.Fatalf("skills did not survive ingest: %v", err)
	}
}
