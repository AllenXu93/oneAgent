//go:build darwin || linux

package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"net/http"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/internal/storetest"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/pkg/turnreview"
	"github.com/AllenXu93/oneAgent/store"
)

func TestRemoteTurnResultsGatewayPostgres(t *testing.T) {
	db, _ := storetest.Postgres(t)
	ctx := context.Background()
	ref := store.Ref{Machine: "gpu-1", Engine: "claude", NativeID: "review-native"}
	if err := db.WriteBatch(ctx, store.Session{Ref: ref, CWD: "/repo", Updated: time.Now()}, nil); err != nil {
		t.Fatal(err)
	}
	f := newFixtureWithStore(t, db, ref.Machine)
	call := func(method, url, token string, body any, code int, target any) {
		t.Helper()
		raw := ""
		if body != nil {
			data, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			raw = string(data)
		}
		got := f.request(t, method, url, token, raw)
		if got.Code != code {
			t.Fatalf("%s %s: status=%d want %d: %s", method, url, got.Code, code, got.Body)
		}
		if target != nil {
			if err := json.Unmarshal(got.Body.Bytes(), target); err != nil {
				t.Fatal(err)
			}
		}
	}
	imageData := bytes.NewBuffer(nil)
	if err := png.Encode(imageData, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	upload := turnresult.Upload{Machine: ref.Machine, MIME: "image/jpeg", Data: imageData.Bytes()}
	const uploadPath = "/v1/attachments"
	call(http.MethodPost, uploadPath, readToken, upload, http.StatusForbidden, nil)
	var ticket map[string]string
	call(http.MethodPost, uploadPath, controlToken, upload, http.StatusCreated, &ticket)
	id := ticket["id"]
	if id != "up_"+turnresult.Digest(upload.Data) {
		t.Fatalf("invalid upload ID: %q", id)
	}
	row := ref.String()
	const requestID = "attach-request-abc123"
	send := sendRequest{AttachmentIDs: []string{id}, RequestID: requestID}
	call(http.MethodPost, "/v1/sessions/"+row+"/messages", controlToken, send, http.StatusAccepted, nil)
	if len(f.commands) != 1 {
		t.Fatalf("dispatched %d commands", len(f.commands))
	}
	command := f.commands[0].command
	if command.Kind != "send_attachment" || command.NativeID != ref.NativeID || command.ID != "" ||
		command.RequestKey == "" || len(command.AttachmentIDs) != 1 || command.AttachmentIDs[0] != id {
		t.Fatalf("unexpected command: %+v", command)
	}
	resolved, err := db.GetImageUpload(ctx, ref.Machine, command.AttachmentOwner, id)
	if err != nil || resolved.MIME != "image/png" || !bytes.Equal(resolved.Data, upload.Data) {
		t.Fatalf("resolved image: MIME=%s err=%v", resolved.MIME, err)
	}
	for _, scope := range [][2]string{{ref.Machine, "another-owner"}, {"gpu-2", command.AttachmentOwner}} {
		if _, err := db.GetImageUpload(ctx, scope[0], scope[1], id); !errors.Is(err, turnresult.ErrNotFound) {
			t.Fatalf("upload escaped scope: %v", err)
		}
	}
	first, err := db.Enqueue(ctx, ref.Machine, command)
	if err != nil {
		t.Fatal(err)
	}
	second, err := db.Enqueue(ctx, ref.Machine, command)
	if err != nil || second != first {
		t.Fatalf("retried command: IDs %d, %d, err=%v", first, second, err)
	}
	command.Text = "this payload differs"
	if _, err := db.Enqueue(ctx, ref.Machine, command); !errors.Is(err, store.ErrRequestConflict) {
		t.Fatalf("conflicting request: %v", err)
	}

	const turn = "managed-turn-abcd123"
	img := store.TurnImage{Ref: ref, TurnID: turn, Asset: turnresult.Asset{ID: "img_example123456789", Name: "原生截图"}, Data: upload.Data}
	const imageIngest = "/v1/ingest/turn-images"
	call(http.MethodPost, imageIngest, readToken, img, http.StatusForbidden, nil)
	img.Ref.Machine = "gpu-2"
	call(http.MethodPost, imageIngest, ingestToken, img, http.StatusForbidden, nil)
	img.Ref = ref
	call(http.MethodPost, imageIngest, ingestToken, img, http.StatusOK, nil)
	summary := resultSummaryUpload{Ref: ref, Turn: turn,
		Result: turnresult.Reply{Review: turnreview.Reply{Summary: turnreview.Summary{Status: turnreview.StatusEmpty}}}}
	call(http.MethodPost, "/v1/ingest/turn-results", ingestToken, summary, http.StatusOK, nil)
	var reply turnresult.Reply
	call(http.MethodPost, "/v1/sessions/"+row+"/turns/"+turn+"/result", readToken, turnresult.Request{}, http.StatusOK, &reply)
	if reply.Review.Summary.Status != turnreview.StatusEmpty {
		t.Fatalf("unexpected synced summary: %+v", reply)
	}
	var original turnresult.Content
	call(http.MethodGet, "/v1/sessions/"+row+"/attachments/"+img.Asset.ID, readToken, nil, http.StatusOK, &original)
	if original.MIME != "image/png" || !bytes.Equal(original.Data, img.Data) {
		t.Fatalf("wrong original: MIME=%s bytes=%d", original.MIME, len(original.Data))
	}
	if len(f.commands) != 1 {
		t.Fatalf("the daemon should be unnecessary for the synced result, got %d commands", len(f.commands))
	}
	if err := db.DeleteSession(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetTurnImage(ctx, ref, img.Asset.ID); !errors.Is(err, turnresult.ErrNotFound) {
		t.Fatalf("deleted attachment: %v", err)
	}
	if _, err := db.GetTurnSummary(ctx, ref, turn); !errors.Is(err, turnresult.ErrNotFound) {
		t.Fatalf("deleted summary: %v", err)
	}
}
