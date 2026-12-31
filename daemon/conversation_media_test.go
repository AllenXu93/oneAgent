//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/collect"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

func TestOldCollectedImagesRecoverFromNativeFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	db, err := local.Open(t.TempDir(), "mac")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	row := `{"type":"response_item","timestamp":"2026-11-10T01:00:00Z","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"look"},{"type":"input_image","image_url":"data:image/png;base64,aW1hZ2U="}]}}` + "\n"
	if err = os.WriteFile(path, []byte(row), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	err = db.Commit(ctx, local.Key{Engine: "codex", NativeID: "n"}, local.Step{Path: path, Meta: engine.SessionMeta{CWD: "/repo"}, Complete: true, Events: []store.Event{{Event: engine.Event{Type: engine.TypeUser, Text: "look"}}}})
	if err != nil {
		t.Fatal(err)
	}
	manager, err := session.NewManager(session.Options{StateDir: filepath.Join(t.TempDir(), "state")})
	if err != nil {
		t.Fatal(err)
	}
	s := newConversations(manager, db)
	got, err := s.Read(ctx, ConversationRead{ID: "codex:n", Raw: true})
	if err != nil || len(got.Events) != 1 || !strings.Contains(got.Events[0].Text, "![图片]") {
		t.Fatalf("recovered: %+v %v", got, err)
	}
	if err = os.WriteFile(path, []byte(row+strings.ReplaceAll(row, "look", "next")), 0600); err != nil {
		t.Fatal(err)
	}
	got, err = s.Read(ctx, ConversationRead{ID: "codex:n", Raw: true})
	if err != nil || len(got.Events) != 1 {
		t.Fatalf("uncollected data entered archive: %+v %v", got, err)
	}
}

func TestNativeImageCopiesEnrichWithoutDuplicateMessages(t *testing.T) {
	at := time.Now()
	live := []observedEvent{{source: "worker", event: engine.Event{Type: engine.TypeUser, Text: "look", Time: at, TurnID: "turn", NativeMessageID: "native-user-id"}}}
	native := []observedEvent{{source: "native", event: engine.Event{Type: engine.TypeUser, Text: "look\n\n![图片](</tmp/image.png>)", Time: at.Add(time.Millisecond), NativeMessageID: "native-user-id"}}}
	run := session.Session{TurnID: "turn", Updated: at.Add(time.Second)}
	got := reconcileConversation(native, live, run, nil)
	if len(got) != 1 || !strings.Contains(got[0].Event.Text, "image.png") {
		t.Fatalf("merged: %+v", got)
	}
	if live[0].event.Text != "look" {
		t.Fatal("modified managed transcript cache")
	}
	live[0].event.Text = engine.MessageWithImages("look", []string{"/tmp/original.png"})
	got = reconcileConversation(native, live, run, nil)
	if len(got) != 1 {
		t.Fatalf("same user message shown twice: %+v", got)
	}
}

func TestAGYImagePromptWithTextOnlyNativeCopy(t *testing.T) {
	at := time.Now().UTC()
	const question = "look at this"
	const answer = "the image shows a terminal"
	workerPrompt := engine.MessageWithImages(question, []string{"/tmp/original.png"})
	worker := []observedEvent{
		{source: "worker-user", event: engine.Event{Type: engine.TypeUser, Text: workerPrompt, Time: at, TurnID: "turn"}},
		{source: "worker-reply", event: engine.Event{Type: engine.TypeAssistant, Text: answer, Time: at.Add(4 * time.Second), TurnID: "turn"}},
	}
	for _, tt := range []struct {
		name        string
		engine      string
		prompt      string
		reply       string
		repeat      bool
		wantPrompts int
	}{
		{name: "same turn", engine: "agy", prompt: question, reply: answer, wantPrompts: 1},
		{name: "no shared output", engine: "agy", prompt: question, reply: "different reply", wantPrompts: 2},
		{name: "different attachment", engine: "agy", prompt: engine.MessageWithImages(question, []string{"/tmp/other.png"}), reply: answer, wantPrompts: 2},
		{name: "ambiguous repeated prompt", engine: "agy", prompt: question, reply: answer, repeat: true, wantPrompts: 3},
		{name: "other engine", engine: "codex", prompt: question, reply: answer, wantPrompts: 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			native := []observedEvent{
				{source: "native-user", event: engine.Event{Type: engine.TypeUser, Text: tt.prompt, Time: at.Add(time.Second)}},
				{source: "native-reply", event: engine.Event{Type: engine.TypeAssistant, Text: tt.reply, Time: at.Add(2 * time.Second)}},
			}
			if tt.repeat {
				native = append(native, observedEvent{source: "repeated-user", event: engine.Event{
					Type: engine.TypeUser, Text: tt.prompt, Time: at.Add(3 * time.Second),
				}})
			}
			got := reconcileConversation(native, worker, session.Session{Engine: tt.engine, TurnID: "turn", Status: session.StatusCompleted}, nil)
			var prompts int
			for _, event := range got {
				if event.Event.Type == engine.TypeUser {
					prompts++
				}
			}
			if prompts != tt.wantPrompts {
				t.Fatalf("user messages = %d, want %d", prompts, tt.wantPrompts)
			}
			if tt.wantPrompts == 1 && (len(got) != 2 || got[0].Event.Text != workerPrompt ||
				got[1].Event.Text != answer || got[0].Event.TurnID != got[1].Event.TurnID) {
				t.Fatalf("expected one turn retaining the image and reply, got %+v", got)
			}
		})
	}
}

func TestImagePromptAcrossTranscriptFormats(t *testing.T) {
	at := time.Now().UTC()
	const prompt = "compare these screenshots"
	const answer = "both screenshots show the same dialog"
	const images = "![图片](</tmp/first.png>)\n\n![图片](</tmp/second.png>)"
	worker := []observedEvent{
		{source: "worker-user", event: engine.Event{Type: engine.TypeUser, Time: at, TurnID: "turn",
			Text: engine.MessageWithImages(prompt, []string{"/tmp/first.png", "/tmp/second.png"})}},
		{source: "worker-answer", event: engine.Event{Type: engine.TypeAssistant, Time: at.Add(4 * time.Second), TurnID: "turn", Text: answer}},
	}
	for _, agent := range []string{"codex", "claude", "pi", "grok"} {
		run := session.Session{Engine: agent, TurnID: "turn", Status: session.StatusCompleted}
		for _, tc := range []struct {
			name        string
			images      string
			reply       string
			repeat      bool
			wantPrompts int
		}{
			{name: "same attachments", images: images, reply: answer, wantPrompts: 1},
			{name: "different attachment", images: strings.Replace(images, "second.png", "other.png", 1), reply: answer, wantPrompts: 2},
			{name: "different order", images: "![图片](</tmp/second.png>)\n\n![图片](</tmp/first.png>)", reply: answer, wantPrompts: 2},
			{name: "missing attachment", images: "![图片](</tmp/first.png>)\n\n[图片无法读取]", reply: answer, wantPrompts: 2},
			{name: "different reply", images: images, reply: "unrelated answer", wantPrompts: 2},
			{name: "ambiguous repeat", images: images, reply: answer, repeat: true, wantPrompts: 3},
		} {
			t.Run(agent+"/"+tc.name, func(t *testing.T) {
				native := []observedEvent{
					{source: "native-user", event: engine.Event{Type: engine.TypeUser, Time: at.Add(time.Second), Text: prompt + "\n\n" + tc.images}},
					{source: "native-answer", event: engine.Event{Type: engine.TypeAssistant, Time: at.Add(2 * time.Second), Text: tc.reply}},
				}
				if tc.repeat {
					native = append(native, observedEvent{source: "other-user", event: engine.Event{
						Type: engine.TypeUser, Time: at.Add(3 * time.Second), Text: native[0].event.Text,
					}})
				}
				got := reconcileConversation(native, worker, run, nil)
				var prompts int
				for _, item := range got {
					if item.Event.Type == engine.TypeUser {
						prompts++
					}
				}
				if prompts != tc.wantPrompts {
					t.Fatalf("user messages = %d, want %d", prompts, tc.wantPrompts)
				}
				if prompts == 1 && (len(got) != 2 || len(got[0].Sources) != 2 || got[0].Event.Text != native[0].event.Text ||
					got[0].Event.TurnID != "turn" || got[0].NativeLink == nil || got[1].Event.Text != answer) {
					t.Fatalf("expected the attributed turn with both images and its answer, got %+v", got)
				}
			})
		}
	}
}

func TestQueuedCodexImagePromptWithResizedNativeCopy(t *testing.T) {
	for _, clientID := range []string{"oneagent-turn_queue", "someone-else"} {
		t.Run(clientID, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			ctx := context.Background()
			root := filepath.Join(t.TempDir(), "state")
			m, err := session.NewManager(session.Options{StateDir: root})
			if err != nil {
				t.Fatal(err)
			}
			db, err := local.Open(root, "test")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()

			const managed = "1234567890abcdef12345678"
			const thread = "native-codex-thread"
			const prompt = "look at this screenshot"
			const reply = "confirmed"
			const image = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGNgYPgPAAEDAQAIicLsAAAAAElFTkSuQmCC"
			at := time.Date(2026, 11, 30, 10, 8, 34, 0, time.UTC)
			rollout := filepath.Join(t.TempDir(), "rollout.jsonl")
			raw := fmt.Sprintf(
				`{"type":"response_item","timestamp":%q,"payload":{"type":"message","role":"user","content":[{"type":"input_text","text":%q},{"type":"input_image","image_url":%q}],"internal_chat_message_metadata_passthrough":{"turn_id":"native-turn"}}}`+"\n"+
					`{"type":"event_msg","timestamp":%q,"payload":{"type":"item_completed","thread_id":%q,"turn_id":"native-turn","item":{"type":"UserMessage","client_id":%q}}}`+"\n"+
					`{"type":"response_item","timestamp":%q,"payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}}`+"\n",
				at.Add(time.Second).Format(time.RFC3339Nano), prompt, image,
				at.Add(time.Second).Format(time.RFC3339Nano), thread, clientID,
				at.Add(2*time.Second).Format(time.RFC3339Nano), reply)
			if err := os.WriteFile(rollout, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			records, offset, err := collect.Read(collect.Source{Engine: "codex", NativeID: thread, Path: rollout}, 0, 8, &collect.Meta{})
			if err != nil {
				t.Fatal(err)
			}
			step := local.Step{Path: rollout, Offset: offset, Complete: true, Meta: engine.SessionMeta{CWD: root}}
			for _, r := range records {
				if r.ClientMessageID != "" {
					continue // The pre-upgrade database has no recorded client IDs.
				}
				step.Events = append(step.Events, store.Event{Offset: r.Offset, Index: r.Index, Event: r.Event})
			}
			if err := db.Commit(ctx, local.Key{Engine: "codex", NativeID: thread}, step); err != nil {
				t.Fatal(err)
			}

			dir := filepath.Join(root, managed)
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			run := session.Session{ID: managed, Engine: "codex", NativeID: thread, ResumedFrom: thread,
				Created: at, Updated: at.Add(4 * time.Second), Status: session.StatusCompleted, TurnID: "turn_queue"}
			meta, err := json.Marshal(run)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "metadata.json"), meta, 0600); err != nil {
				t.Fatal(err)
			}
			log, err := os.Create(filepath.Join(dir, "events.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range []engine.Event{
				{Type: engine.TypeUser, Text: engine.MessageWithImages(prompt, []string{filepath.Join(root, "original.png")}), Time: at, TurnID: run.TurnID, Turn: 1},
				{Type: engine.TypeNotice, Kind: engine.NoticeWriterBusy, Text: "已加入 Codex 队列，等待原会话执行。将沿用原会话的设置。",
					Time: at, TurnID: run.TurnID, Turn: 1},
				{Type: engine.TypeAssistant, Text: reply, Time: at.Add(3 * time.Second), TurnID: run.TurnID, Turn: 1},
			} {
				if err := json.NewEncoder(log).Encode(e); err != nil {
					t.Fatal(err)
				}
			}
			if err := log.Close(); err != nil {
				t.Fatal(err)
			}
			got, err := newConversations(m, db).Read(ctx, ConversationRead{ID: managed, Raw: true})
			if err != nil {
				t.Fatal(err)
			}
			var prompts int
			for _, e := range got.Events {
				if e.Type == engine.TypeUser {
					prompts++
				}
			}
			want := 2
			if clientID == "oneagent-turn_queue" {
				want = 1
			}
			if prompts != want {
				t.Fatalf("user messages = %d, want %d", prompts, want)
			}
		})
	}
}

func TestAgyNativeMediaStaysWithinTheSourceConversation(t *testing.T) {
	f, db := newTestFleet(t, nil)
	ctx := t.Context()
	root := t.TempDir()
	brain := filepath.Join(root, "brain", "native-media")
	logs := filepath.Join(brain, ".system_generated", "logs")
	uploaded := filepath.Join(brain, ".user_uploaded")
	rendered := filepath.Join(logs, "media")
	for _, dir := range []string{uploaded, rendered} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	image, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGNgYPgPAAEDAQAIicLsAAAAAElFTkSuQmCC")
	if err != nil {
		t.Fatal(err)
	}
	upload := filepath.Join(uploaded, "user.png")
	result := filepath.Join(rendered, "result.png")
	other := filepath.Join(root, "other.png")
	for _, path := range []string{upload, result, other} {
		if err := os.WriteFile(path, image, 0600); err != nil {
			t.Fatal(err)
		}
	}
	escape := filepath.Join(rendered, "outside.png")
	if err := os.Symlink(other, escape); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(logs, "transcript_full.jsonl")
	key := local.Key{Engine: "agy", NativeID: "native-media"}
	now := time.Now().UTC()
	events := []store.Event{
		{Offset: 1, Event: engine.Event{Time: now, Type: engine.TypeUser, Text: "look\n\n![u](<" + upload + ">)"}},
		{Offset: 2, Event: engine.Event{Time: now.Add(time.Second), Type: engine.TypeToolResult, Output: "result\n\n![r](<file://" + result + ">)\n\n![other](<" + other + ">)\n\n![escape](<" + escape + ">)"}},
	}
	if err := db.Commit(ctx, key, local.Step{Path: path, Complete: true, Events: events, Meta: engine.SessionMeta{CWD: t.TempDir()}}); err != nil {
		t.Fatal(err)
	}
	conversation := key.Engine + ":" + key.NativeID
	got, err := f.conversations.Read(ctx, ConversationRead{ID: conversation, Raw: true})
	if err != nil {
		t.Fatal(err)
	}
	var statuses []string
	for _, e := range got.Events {
		for _, part := range e.Parts {
			if part.Type != "image" {
				continue
			}
			statuses = append(statuses, part.Status)
			if part.Status == "ready" {
				_, _, data, err := db.ResultAsset(ctx, conversation, part.AttachmentID, true)
				if err != nil || string(data) != string(image) {
					t.Fatalf("image = %d bytes, %v", len(data), err)
				}
			}
		}
	}
	if joined := strings.Join(statuses, ","); joined != "ready,ready,missing,missing" {
		t.Fatalf("asset statuses = %s", joined)
	}
	cwd := t.TempDir()
	original := filepath.Join(cwd, "original.png")
	if err := os.WriteFile(original, image, 0600); err != nil {
		t.Fatal(err)
	}
	workerText := engine.MessageWithImages("look", []string{original})
	nativeText := events[0].Event.Text
	ref := store.Ref{Engine: key.Engine, NativeID: key.NativeID}
	proof := &nativeEvidence{sameAgyImages: func(worker, native string) bool { return agyMatchingImages(ctx, db, ref, cwd, worker, native) }}
	at := time.Now().UTC()
	live := []observedEvent{
		{source: "wu", event: engine.Event{Type: engine.TypeUser, Text: workerText, Time: at, TurnID: "t"}},
		{source: "wt", event: engine.Event{Type: engine.TypeToolResult, Output: "rendered", Time: at.Add(time.Second), TurnID: "t", CallID: "call"}},
		{source: "wa", event: engine.Event{Type: engine.TypeAssistant, Text: "answer", Time: at.Add(4 * time.Second), TurnID: "t"}},
	}
	observed := []observedEvent{
		{source: "nu", event: engine.Event{Type: engine.TypeUser, Text: nativeText, Time: at.Add(time.Second)}},
		{source: "nt", event: engine.Event{Type: engine.TypeToolResult, Output: "rendered\n\n![r](<file://" + result + ">)", Time: at.Add(2 * time.Second)}},
		{source: "na", event: engine.Event{Type: engine.TypeAssistant, Text: "answer", Time: at.Add(3 * time.Second)}},
	}
	match := reconcileConversation(observed, live, session.Session{Engine: "agy", Status: session.StatusCompleted}, proof)
	if len(match) != 3 || len(match[0].Sources) != 2 || len(match[1].Sources) != 2 || !strings.Contains(match[1].Event.Output, result) {
		t.Fatalf("merged prompt/tool images: %+v", match)
	}
	if err := os.WriteFile(original, append([]byte("different image"), image...), 0600); err != nil {
		t.Fatal(err)
	}
	if proof.sameAgyImages(workerText, nativeText) {
		t.Fatal("different images accepted")
	}
	inner := filepath.Join(brain, "private.png")
	if err := os.WriteFile(inner, image, 0600); err != nil {
		t.Fatal(err)
	}
	insideLink := filepath.Join(rendered, "link.png")
	if err := os.Symlink(inner, insideLink); err != nil {
		t.Fatal(err)
	}
	if _, err := agyResultImage(ctx, db, ref, insideLink); err == nil {
		t.Fatal("read a sibling of the media directory through a symlink")
	}

}
