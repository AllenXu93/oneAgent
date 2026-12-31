//go:build darwin || linux

package daemon

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/fakecli"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

func TestAgyBranchPrefixRequiresUniqueAssistantBoundary(t *testing.T) {
	events := []engine.Event{
		{MessageID: "q", Type: engine.TypeUser, Parts: []engine.MessagePart{{Type: "text", Text: "<oneagent-task-context>hidden"}, {Type: "image", AttachmentID: "hidden"}, {Type: "text", Text: "</oneagent-task-context>\n\nquestion"}, {Type: "image", AttachmentID: "kept"}}},
		{MessageID: "tool", Type: engine.TypeToolResult, Output: "secret tool result"},
		{MessageID: "first", Type: engine.TypeAssistant, Text: "same"},
		{MessageID: "next", Type: engine.TypeUser, Text: "later"},
		{MessageID: "last", Type: engine.TypeAssistant, Text: "same"},
	}
	_, db := newTestFleet(t, nil)
	read := func(events []engine.Event, id string) ([]engine.Event, error) {
		items := make([]local.ConversationEvent, len(events))
		for i, e := range events {
			items[i] = local.ConversationEvent{Sources: []string{fmt.Sprint(i)}, Event: e}
		}
		if _, err := db.PublishConversation(t.Context(), "test", store.Ref{}, local.CollectedPosition{}, items); err != nil {
			t.Fatal(err)
		}
		return readBranchPrefix(t.Context(), db, "test", id)
	}
	got, err := read(events, "first")
	if err != nil || len(got) != 3 || len(got[0].Parts) != 2 || got[0].Parts[0].Text != "question" || got[0].Parts[1].AttachmentID != "kept" || got[1].Output != "secret tool result" || got[2].Text != "same" {
		t.Fatalf("prefix: %+v, %v", got, err)
	}
	for _, bad := range []string{"q", "missing", "tool"} {
		if _, err := read(events, bad); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	if _, err := read(append(events, events[2]), "first"); err == nil {
		t.Fatal("accepted ambiguous cutoff")
	}
}

func TestAgyFleetForkCopiesSavedEvidenceThroughSelectedReply(t *testing.T) {
	f, db := newTestFleet(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGNgYPgPAAEDAQAIicLsAAAAAElFTkSuQmCC"
	pixels, err := base64.StdEncoding.DecodeString(png)
	if err != nil {
		t.Fatal(err)
	}
	imagePath := filepath.Join(dir, "evidence.png")
	if err := os.WriteFile(imagePath, pixels, 0600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "agy")
	args := filepath.Join(dir, "args")
	if err := os.WriteFile(bin, []byte(fakecli.AgyImagesACP), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONEAGENT_BIN_AGY", bin)
	t.Setenv("FAKE_ARGS", args)
	ref := store.Ref{Machine: "mac", Engine: "agy", NativeID: "original"}
	start := time.Now().Add(-time.Hour)
	raw := []store.Event{
		{Offset: 1, Event: engine.Event{Type: engine.TypeUser, Text: "first-question", Time: start}},
		{Offset: 2, Event: engine.Event{Type: engine.TypeThinking, Text: "inspect saved evidence", Time: start.Add(time.Second)}},
		{Offset: 3, Event: engine.Event{Type: engine.TypeToolUse, Tool: "inspect", CallID: "call-1", Input: json.RawMessage(`{"target":"prior-data"}`), Time: start.Add(2 * time.Second)}},
		{Offset: 4, Event: engine.Event{Type: engine.TypeToolResult, Tool: "inspect", CallID: "call-1", Output: "result-before ![graph](evidence.png) after-image ![missing](missing.png)", IsError: true, Time: start.Add(3 * time.Second)}},
		{Offset: 5, Event: engine.Event{Type: engine.TypeAssistant, Text: "answer-same", Time: start.Add(4 * time.Second)}},
		{Offset: 6, Event: engine.Event{Type: engine.TypeUser, Text: "later-question", Time: start.Add(5 * time.Second)}},
		{Offset: 7, Event: engine.Event{Type: engine.TypeAssistant, Text: "answer-same", Time: start.Add(6 * time.Second)}},
	}
	key := local.Key{Engine: ref.Engine, NativeID: ref.NativeID}
	if err := db.Commit(ctx, key, local.Step{Path: filepath.Join(dir, "original"), Offset: 8, Meta: engine.SessionMeta{CWD: dir}, Complete: true, Updated: start.Add(4 * time.Second), Events: raw}); err != nil {
		t.Fatal(err)
	}
	row := store.Session{Ref: ref, CWD: dir, Title: "source"}
	id, r := fleetKey(row, "mac")
	f.routes[id], f.rows[id] = r, row
	before, err := f.Read(ctx, id)
	if err != nil || len(before.Events) != 7 {
		t.Fatalf("source: %+v %v", before, err)
	}
	if err = os.Remove(imagePath); err != nil {
		t.Fatal(err)
	}
	result, err := f.Fork(ctx, id, daemonapi.AgyCopyPrefix+before.Events[4].MessageID, "fresh-followup")
	if err != nil {
		t.Fatal(err)
	}
	if result.Key == "" || result.Key == id {
		t.Fatalf("not a new branch: %+v", result)
	}
	saved, err := f.manager.Get(ctx, result.ManagedID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.manager.WaitTurn(ctx, result.ManagedID, saved.TurnID); err != nil {
		t.Fatal(err)
	}
	saved, err = f.manager.Get(ctx, result.ManagedID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.ImportedFrom != id || saved.NativeID == ref.NativeID || saved.NativeID == "" || saved.ResumedFrom != "" || saved.ForkedFrom != "" {
		t.Fatalf("branch lineage: %+v", saved)
	}
	argv, err := os.ReadFile(args)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"first-question", "inspect saved evidence", "prior-data", "call-1", "result-before [image 1] after-image [image unavailable", png, "answer-same", "fresh-followup"} {
		if !strings.Contains(string(argv), want) {
			t.Errorf("missing %q from prompt", want)
		}
	}
	if strings.Contains(string(argv), "later-question") || strings.Contains(string(argv), "--conversation original") {
		t.Fatalf("included later context or resumed source: %s", argv)
	}
	branch, err := f.conversations.Read(ctx, ConversationRead{ID: saved.ID, Raw: true})
	if err != nil || len(branch.Events) < 6 {
		t.Fatalf("branch: %+v %v", branch, err)
	}
	for i, kind := range []string{engine.TypeUser, engine.TypeThinking, engine.TypeToolUse, engine.TypeToolResult, engine.TypeAssistant} {
		if !branch.Events[i].Imported || branch.Events[i].Type != kind {
			t.Fatalf("unexpected imported entry %d: %+v", i, branch.Events[i])
		}
	}
	tool := branch.Events[3]
	if !tool.IsError || tool.CallID != "call-1" || len(tool.Parts) != 4 || tool.Parts[1].Status != "ready" || tool.Parts[3].Status != "missing" {
		t.Fatalf("branch lost tool result: %+v", tool)
	}
	_, _, data, err := db.ResultAsset(ctx, branch.Session, tool.Parts[1].AttachmentID, true)
	if err != nil || !bytes.Equal(data, pixels) {
		t.Fatalf("independent frozen image: %v", err)
	}
	recopy, err := copyHistoryParams(ctx, f.conversations, saved.ID, branch.Events[4].MessageID, session.RunParams{Engine: "agy"})
	if err != nil || len(recopy.Import.Images) != 1 || len(recopy.Import.Events) != 5 {
		t.Fatalf("copy of a branch: %+v %v", recopy.Import, err)
	}
	after, err := f.Read(ctx, id)
	if err != nil || !reflect.DeepEqual(before.Events, after.Events) {
		t.Fatalf("source changed: %v", err)
	}
}

func TestAgyBranchFailsIfReadyImageIsMissingInSource(t *testing.T) {
	f, db := newTestFleet(t, nil)
	ctx := t.Context()
	data := []byte("GIF89a")
	part := engine.MessagePart{Type: "image", AttachmentID: "image-id", Status: "ready"}
	asset := turnresult.Asset{ID: part.AttachmentID, Status: "ready", Version: turnresult.Digest(data), Size: int64(len(data)), MIME: "image/gif"}
	if err := db.PutResultAsset(ctx, "different-session", "one", false, asset, data); err != nil {
		t.Fatal(err)
	}
	events := []engine.Event{{Type: engine.TypeUser, Parts: []engine.MessagePart{part}}}
	if _, err := f.conversations.copyAgyImages(ctx, "source-session", events); err == nil {
		t.Fatal("copied an asset owned by another session")
	}
	if err := db.PutResultAsset(ctx, "source-session", "one", false, asset, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.conversations.copyAgyImages(ctx, "source-session", events); err == nil {
		t.Fatal("copied a ready image whose bytes are missing")
	}
}
