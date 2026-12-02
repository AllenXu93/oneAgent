//go:build darwin || linux

package session

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/fakecli"
)

func TestAgyBranchDeliversHistoricalAndNewImagesOnlyOnce(t *testing.T) {
	h := newHarness(t)
	t.Setenv("HOME", h.dir)
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAusB9Wl6l9sAAAAASUVORK5CYII="
	const gif = "R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7"
	image := func(encoded, mime string) string {
		t.Helper()
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			t.Fatal(err)
		}
		path, err := engine.SaveImage(data, mime)
		if err != nil {
			t.Fatal(err)
		}
		return path
	}
	historical, fresh := image(png, "image/png"), image(gif, "image/gif")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	started, err := h.manager.Run(ctx, RunParams{
		Engine: "agy", Bin: sharedCLI("agy-images-acp", fakecli.AgyImagesACP), CWD: h.dir,
		Turn: TurnSpec{Prompt: "follow-up", Images: []string{fresh}},
		Import: &ImportSpec{
			From: "agy:original", AgyBranch: true, Images: []string{historical},
			Events: []engine.Event{
				{Type: engine.TypeUser, TurnID: "past", Text: "![image](<" + historical + ">)",
					Parts: []engine.MessagePart{{Type: "image", Status: "ready"}}},
				{Type: engine.TypeAssistant, TurnID: "past", Text: "analysis of the image"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if finished := h.waitFor(started.ID, StatusCompleted); len(finished.ImportImages) != 0 {
		t.Fatal("first turn left replay attachments queued")
	}
	next, err := h.send(started.ID, "next")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.manager.WaitTurn(ctx, started.ID, next.TurnID); err != nil {
		t.Fatal(err)
	}
	var prompts [][]map[string]string
	for _, line := range strings.Split(strings.TrimSpace(h.calls()), "\n") {
		var call struct {
			Method string
			Params struct{ Prompt []map[string]string }
		}
		if err := json.Unmarshal([]byte(line), &call); err != nil {
			t.Fatal(err)
		}
		if call.Method == "session/prompt" {
			prompts = append(prompts, call.Params.Prompt)
		}
	}
	if len(prompts) != 2 || len(prompts[0]) != 3 || len(prompts[1]) != 1 {
		t.Fatalf("unexpected image replay on ACP prompts: %v", prompts)
	}
	first := prompts[0]
	if first[0]["type"] != "text" || !strings.Contains(first[0]["text"], "analysis of the image") ||
		first[1]["type"] != "image" || first[1]["data"] != png || first[1]["mimeType"] != "image/png" ||
		first[2]["type"] != "image" || first[2]["data"] != gif || first[2]["mimeType"] != "image/gif" {
		t.Fatal("first prompt did not deliver the historical and follow-up bytes in order")
	}
	for _, event := range h.transcript(started.ID).Events {
		if event.Imported || event.Type != engine.TypeUser || !strings.HasPrefix(event.Text, "follow-up") {
			continue
		}
		if strings.Contains(event.Text, historical) || !strings.Contains(event.Text, fresh) {
			t.Fatalf("wrong attachments attributed to follow-up: %s", event.Text)
		}
		return
	}
	t.Fatal("missing follow-up in transcript")
}
