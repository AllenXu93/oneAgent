//go:build darwin || linux

package daemon

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/gateway"
	"github.com/AllenXu93/oneAgent/gatewayclient"
	"github.com/AllenXu93/oneAgent/handoff"
	"github.com/AllenXu93/oneAgent/internal/fakecli"
	"github.com/AllenXu93/oneAgent/internal/storetest"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/coordinator"
	"github.com/AllenXu93/oneAgent/store/httpsink"
	"github.com/AllenXu93/oneAgent/store/local"
	"github.com/AllenXu93/oneAgent/turnresult"
	"github.com/AllenXu93/oneAgent/turnreview"
	"github.com/AllenXu93/oneAgent/workspace"
)

func TestLocalTurnResultsOrderedImagesAndPublishedVersion(t *testing.T) {
	ctx := context.Background()
	f, db := newTestFleet(t, nil)
	cwd := t.TempDir()
	write := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(cwd, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	makePNG := func(c color.RGBA) []byte {
		t.Helper()
		var out bytes.Buffer
		pic := image.NewRGBA(image.Rect(0, 0, 2, 2))
		pic.SetRGBA(0, 0, c)
		if err := png.Encode(&out, pic); err != nil {
			t.Fatal(err)
		}
		return out.Bytes()
	}
	one, two := makePNG(color.RGBA{R: 128, A: 255}), makePNG(color.RGBA{B: 128, A: 255})
	write("first.png", one)
	write("second.png", two)
	key := local.Key{Engine: "codex", NativeID: "native-with-images"}
	ref := key.Engine + ":" + key.NativeID
	const turn = "turn_ordered_images01"
	now := time.Now().UTC()
	event := engine.Event{Time: now, Type: engine.TypeAssistant, TurnID: turn, Turn: 1,
		Text: "文字 A\n\n![第一张](first.png)\n\n文字 B\n\n![第二张](second.png)\n\n![重复](first.png)\n\n![已删除](missing.png)"}
	if err := db.Commit(ctx, key, local.Step{Path: "thread.jsonl", Offset: 1, Complete: true, Updated: now,
		Meta: engine.SessionMeta{CWD: cwd}, Events: []store.Event{{Offset: 1, Event: event}}}); err != nil {
		t.Fatal(err)
	}
	transcript, err := f.conversations.Read(ctx, ConversationRead{ID: ref, Raw: true})
	if err != nil || len(transcript.Events) != 1 {
		t.Fatalf("transcript: %+v %v", transcript, err)
	}
	parts := transcript.Events[0].Parts
	var images []string
	var content strings.Builder
	for _, part := range parts {
		if part.Type == "image" {
			images = append(images, part.AttachmentID)
		} else {
			content.WriteString(strings.TrimSpace(part.Text))
		}
	}
	if len(images) != 4 || content.String() != "文字 A文字 B" || images[0] == images[2] {
		t.Fatalf("image positions or IDs not preserved: %+v", parts)
	}
	query := f.resultQueries()
	all, err := query.read(ctx, turnresult.Request{Key: ref, TurnID: turn})
	if err != nil || len(all.Images) != len(images) || all.Review.Summary.Status != turnreview.StatusUnavailable {
		t.Fatalf("result images: %+v %v", all, err)
	}
	for i, asset := range all.Images {
		if asset.ID != images[i] {
			t.Fatalf("image order mismatch: %+v", all.Images)
		}
	}
	if all.Images[0].Version != all.Images[2].Version || all.Images[3].Status != "missing" {
		t.Fatalf("deduplication or missing state: %+v", all.Images)
	}
	for i, expected := range [][]byte{one, two, one} {
		r, err := query.read(ctx, turnresult.Request{Key: ref, TurnID: turn, AssetID: images[i]})
		if err != nil || r.Content == nil || !bytes.Equal(r.Content.Data, expected) {
			t.Fatalf("image %d: %+v %v", i, r, err)
		}
	}
	t.Run("ready image does not wait for reconciliation", func(t *testing.T) {
		lock, err := os.OpenFile(filepath.Join(f.manager.Root(), "conversation.lock"), os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		r, err := query.read(ctx, turnresult.Request{Key: ref, AssetID: images[0], Thumbnail: true})
		if err != nil || r.Content == nil || !bytes.Equal(r.Content.Data, one) {
			t.Fatalf("read ready thumbnail with busy reconciliation: %+v %v", r, err)
		}
	})

	path := write("report.txt", []byte("published revision"))
	artifact, err := query.publish(ctx, turnresult.PublishRequest{Key: ref, TurnID: turn, Path: path})
	if err != nil {
		t.Fatal(err)
	}
	write("report.txt", []byte("changed after publication"))
	all, err = query.read(ctx, turnresult.Request{Key: ref, TurnID: turn})
	if err != nil || len(all.Artifacts) != 1 || all.Artifacts[0].ID != artifact.ID {
		t.Fatalf("published list: %+v %v", all, err)
	}
	item, err := query.read(ctx, turnresult.Request{Key: ref, TurnID: turn, AssetID: artifact.ID})
	if err != nil || item.Content == nil || string(item.Content.Data) != "published revision" {
		t.Fatalf("published version: %+v %v", item, err)
	}
	if _, err := query.read(ctx, turnresult.Request{Key: ref, TurnID: "turn_another_1234567", AssetID: artifact.ID}); !errors.Is(err, turnresult.ErrNotFound) {
		t.Fatalf("artifact escaped its turn: %v", err)
	}
	// A reparse retains previous cursor assignments as empty tombstones.
	// Those rows remain present while images and publication are queried.
	refInfo := store.Ref{Machine: f.cfg.Machine, Engine: key.Engine, NativeID: key.NativeID}
	tip, err := db.CollectedPosition(ctx, refInfo)
	if err != nil {
		t.Fatal(err)
	}
	visible := local.ConversationEvent{Sources: []string{"test:visible"}, Event: transcript.Events[0]}
	if _, err := db.PublishConversation(ctx, ref, refInfo, tip, []local.ConversationEvent{
		visible, {Sources: []string{"test:vanished"}, Event: engine.Event{Type: engine.TypeNotice, Text: "removed", TurnID: turn}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PublishConversation(ctx, ref, refInfo, tip, []local.ConversationEvent{visible}); err != nil {
		t.Fatal(err)
	}
	if got, err := db.ResultTurnImages(ctx, ref, turn); err != nil || len(got) != len(images) {
		t.Fatalf("tombstones disrupted image lookup: %+v %v", got, err)
	}
	if _, err := db.HasResultTurn(ctx, ref, "turn_another_1234567"); err != nil {
		t.Fatalf("tombstones disrupted missing turn lookup: %v", err)
	}
	if err := query.revoke(ctx, ref, turn, artifact.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := query.read(ctx, turnresult.Request{Key: ref, TurnID: turn, AssetID: artifact.ID}); !errors.Is(err, turnresult.ErrNotFound) {
		t.Fatalf("revoked artifact remained readable: %v", err)
	}
}

func TestSyncNativeImageThroughGateway(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store, _ string) {
		testSyncNativeImageThroughGateway(t, db)
	})
}

func testSyncNativeImageThroughGateway(t *testing.T, db store.Store) {
	ctx := context.Background()
	const machineName = "result-source"
	const ingest = "result-ingest-test"
	const read = "result-read-test"
	var gatewayLog bytes.Buffer
	g, err := gateway.New(gateway.Options{
		Store: db, Mode: gateway.ModeTailnet, Log: &gatewayLog,
		Tokens: map[string]gateway.Token{
			"read":   {Secret: read},
			"ingest": {Secret: ingest, Ingest: true, Machine: machineName},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewServer(g)
	defer httpServer.Close()
	sink, err := httpsink.Open(httpsink.Options{URL: httpServer.URL, Token: ingest, Machine: machineName})
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	a := newMachine(t, nil, machineName)
	cwd := t.TempDir()
	img := image.NewRGBA(image.Rect(0, 0, 3, 3))
	img.SetRGBA(0, 0, color.RGBA{R: 50, A: 255})
	var bytesOnDisk bytes.Buffer
	if err := png.Encode(&bytesOnDisk, img); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	ref := store.Ref{Machine: machineName, Engine: "claude", NativeID: "from-native-cli"}
	line := struct {
		Type      string         `json:"type"`
		Time      time.Time      `json:"timestamp"`
		CWD       string         `json:"cwd"`
		SessionID string         `json:"sessionId"`
		Message   map[string]any `json:"message"`
	}{
		Type: "user", Time: time.Now().UTC(), CWD: cwd, SessionID: ref.NativeID,
		Message: map[string]any{"role": "user", "content": []map[string]any{
			{"type": "text", "text": "before"},
			{"type": "image", "source": map[string]any{
				"type": "base64", "media_type": "image/png", "data": base64.StdEncoding.EncodeToString(bytesOnDisk.Bytes()),
			}},
			{"type": "text", "text": "after"},
		}},
	}
	raw, err := json.Marshal(line)
	if err != nil {
		t.Fatal(err)
	}
	a.writeClaude(ref.NativeID, string(raw)+"\n")
	if err := a.d.collect(ctx); err != nil {
		t.Fatal(err)
	}
	// Simulate the session having been uploaded before the attachment API
	// existed. The migration must enrich the existing row without a second event.
	dirty, err := a.d.db.Dirty(ctx)
	if err != nil || len(dirty) != 1 {
		t.Fatalf("dirty=%v: %v", dirty, err)
	}
	original, cursor, err := a.d.db.EventsAfter(ctx, dirty[0].Key, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if err = sink.WriteBatch(ctx, dirty[0].Row, original); err != nil {
		t.Fatal(err)
	}
	before, beforeCursor, err := db.ReadEvents(ctx, ref, 0, 0)
	if err != nil || len(before) != 1 || len(before[0].Parts) != 0 {
		t.Fatalf("old transcript: %+v %v", before, err)
	}
	if err = a.d.db.Uploaded(ctx, dirty[0], cursor, true); err != nil {
		t.Fatal(err)
	}
	const turn = "turn_summary_upload_1"
	if err := a.d.db.QueueResultSummary(ctx, "claude:"+ref.NativeID, turn); err != nil {
		t.Fatal(err)
	}
	if err := a.d.push(ctx, sink); err != nil {
		t.Fatalf("upload: %v; gateway: %s", err, gatewayLog.String())
	}

	events, afterCursor, err := db.ReadEvents(ctx, ref, 0, 0)
	if err != nil || len(events) != 1 || afterCursor != beforeCursor {
		t.Fatalf("gateway transcript: %+v %v", events, err)
	}
	var occurrence string
	for _, part := range events[0].Parts {
		if part.Type == "image" {
			occurrence = part.AttachmentID
		}
	}
	if occurrence == "" {
		t.Fatalf("transcript lacked image attachment: %+v", events[0])
	}
	client, err := gatewayclient.Open(gatewayclient.Options{URL: httpServer.URL, Token: read})
	if err != nil {
		t.Fatal(err)
	}
	// There is no daemon command consumer. This must read immutable bytes
	// already persisted at the gateway even if the source machine goes away.
	summary, err := client.TurnResult(ctx, ref, turnresult.Request{TurnID: turn})
	if err != nil || summary.Review.Summary != turnreview.WithoutBaseline().Summary {
		t.Fatalf("persisted summary: %+v err=%v", summary, err)
	}
	pending, err := a.d.db.PendingResultSummaries(ctx)
	if err != nil || len(pending) != 0 {
		t.Fatalf("summary was not acknowledged: %+v err=%v", pending, err)
	}
	content, err := client.TurnAttachment(ctx, ref, occurrence, false)
	if err != nil || content.MIME != "image/png" || !bytes.Equal(content.Data, bytesOnDisk.Bytes()) {
		t.Fatalf("source image from gateway: MIME=%s bytes=%d err=%v", content.MIME, len(content.Data), err)
	}
	if err := a.d.push(ctx, sink); err != nil {
		t.Fatalf("upload: %v; gateway: %s", err, gatewayLog.String())
	}
	events, _, err = db.ReadEvents(ctx, ref, 0, 0)
	if err != nil || len(events) != 1 {
		t.Fatalf("repeat upload changed transcript: %+v %v", events, err)
	}
}

func TestLinkedCodexSessionAfterImageSyncToSQLiteGateway(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	t.Setenv("HOME", t.TempDir())
	codex, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONEAGENT_BIN_CODEX", codex)

	db, err := coordinator.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	docs, err := handoff.OpenDirectory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const machineName = "mac"
	g, err := gateway.New(gateway.Options{Store: db, Handoffs: docs, Tokens: map[string]gateway.Token{
		"control": {Secret: "control", Control: true},
		"ingest":  {Secret: "ingest", Ingest: true, Machine: machineName},
	}})
	if err != nil {
		t.Fatal(err)
	}
	var imageStatus atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/ingest/turn-images" {
			response := httptest.NewRecorder()
			g.ServeHTTP(response, r)
			imageStatus.Store(int32(response.Code))
			maps.Copy(w.Header(), response.Header())
			w.WriteHeader(response.Code)
			_, _ = w.Write(response.Body.Bytes())
			return
		}
		g.ServeHTTP(w, r)
	}))
	defer server.Close()
	sink, err := httpsink.Open(httpsink.Options{URL: server.URL, Token: "ingest", Machine: machineName})
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()

	m := newMachine(t, nil, machineName)
	registry, err := workspace.Open(m.state)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := registry.CreateWithID("app", t.TempDir(), "test:linked-codex")
	if err != nil {
		t.Fatal(err)
	}
	if err = m.d.db.SetInfo(ctx, store.MachineInfo{Workspaces: []store.WorkspaceRef{{Key: ws.ID, Name: ws.Name, Path: ws.Path}}}); err != nil {
		t.Fatal(err)
	}
	var data bytes.Buffer
	if err = png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(ws.Path, "source.png"), data.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	ref := store.Ref{Machine: machineName, Engine: "codex", NativeID: "source-image-thread"}
	const sourceText = "original request\n\n![source](source.png)"
	now := time.Now().UTC()
	if err = m.d.db.Commit(ctx, local.Key{Engine: ref.Engine, NativeID: ref.NativeID}, local.Step{
		Path: "source.jsonl", Offset: 1, Complete: true, Updated: now,
		Meta: engine.SessionMeta{CWD: ws.Path}, Workspace: ws.Name, WorkspaceID: ws.ID,
		Events: []store.Event{{Offset: 1, Event: engine.Event{Type: engine.TypeUser, Time: now, Text: sourceText}}},
	}); err != nil {
		t.Fatal(err)
	}
	uploadErr := m.d.push(ctx, sink)
	if status := imageStatus.Load(); status != http.StatusNotImplemented {
		t.Fatalf("image upload status=%d, want 501; upload=%v", status, uploadErr)
	}
	if uploadErr != nil {
		t.Fatalf("image endpoint returned 501 and blocked session upload: %v", uploadErr)
	}
	events, _, err := db.ReadEvents(ctx, ref, 0, 0)
	if err != nil || len(events) != 1 || events[0].Text != sourceText {
		t.Fatalf("source transcript did not sync: %+v, %v", events, err)
	}

	m.d.sink = sink
	pollCtx, stopPoll := context.WithCancel(ctx)
	pollDone := make(chan error, 1)
	go func() {
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for pollCtx.Err() == nil {
			if err := m.d.commandsOnce(pollCtx); err != nil && pollCtx.Err() == nil {
				pollDone <- err
				return
			}
			select {
			case <-pollCtx.Done():
			case <-tick.C:
			}
		}
		pollDone <- nil
	}()
	defer func() {
		stopPoll()
		if err := <-pollDone; err != nil {
			t.Error(err)
		}
	}()
	cfg := m.cfg
	cfg.Remote.URL, cfg.Remote.Token = server.URL, "control"
	conversations := newConversations(m.d.sessions, m.d.db)
	f := newFleet(cfg, "", m.d.sessions, m.d.db, conversations)
	ready := make(chan struct{})
	close(ready)
	stop, err := m.d.serveConversations(ctx, conversations, f, ready, cancel)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	client, err := ConnectConversations(ctx, Options{StateDir: m.state, Config: cfg}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	list, err := client.List(ctx)
	if err != nil || len(list.Rows) != 1 || list.Rows[0].NativeID != ref.NativeID {
		t.Fatalf("desktop source list: %+v, %v", list.Rows, err)
	}
	action := ReviewAction{Action: "scan", Key: list.Rows[0].Key, Request: handoff.Request{UseWorkspace: true}}
	scan, err := client.Review(ctx, action)
	if err != nil || scan.Scope == nil || len(scan.Scope.Targets) != 1 || scan.Scope.Targets[0].Key != ws.ID {
		t.Fatalf("desktop workspace scan: %+v, %v", scan.Scope, err)
	}
	action.Action = "publish"
	action.Request.Machine, action.Request.Engine = machineName, "codex"
	action.Request.Instruction = "follow-up Codex request"
	published, err := client.Review(ctx, action)
	if err != nil || published.Record == nil {
		t.Fatalf("publish linked Codex session: %+v, %v", published.Record, err)
	}
	if _, err = client.Review(ctx, ReviewAction{Action: "start", ID: published.Record.ID}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ctx, "linked Codex turn completes in the source workspace", func() bool {
		children, err := m.d.sessions.List(ctx, session.ListOptions{Labels: map[string]string{"oneagent.handoff": published.Record.ID}})
		return err == nil && len(children) == 1 && children[0].Engine == "codex" && children[0].CWD == ws.Path &&
			children[0].Status == session.StatusCompleted
	})
}

func TestRemoteImageSendRetryAndTurnReview(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db store.Store, _ string) {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		const machineName = "image-target"
		const control = "result-control-test"
		const ingest = "result-ingest-test"
		t.Setenv("HOME", t.TempDir())
		bin := t.TempDir()
		cwd := t.TempDir()
		git := func(args ...string) {
			t.Helper()
			cmd := exec.Command("git", append([]string{"-C", cwd, "-c", "user.name=test", "-c", "user.email=test@example.com"}, args...)...)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %s %v", args, out, err)
			}
		}
		git("init", "-q")
		file := filepath.Join(cwd, "file")
		if err := os.WriteFile(file, []byte("initial\n"), 0600); err != nil {
			t.Fatal(err)
		}
		git("add", "file")
		git("commit", "-qm", "initial")
		fake := filepath.Join(bin, "claude")
		script := strings.Replace(fakecli.Claude, "#!/bin/sh\n", "#!/bin/sh\nprintf 'changed\\n' > file\n", 1)
		if err := os.WriteFile(fake, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("ONEAGENT_BIN_CLAUDE", fake)
		t.Setenv("FAKE_ARGS", filepath.Join(bin, "args"))
		a := newMachine(t, nil, machineName)
		g, err := gateway.New(gateway.Options{Store: db, Tokens: map[string]gateway.Token{
			"control": {Secret: control, Control: true},
			"ingest":  {Secret: ingest, Ingest: true, Machine: machineName},
		}})
		if err != nil {
			t.Fatal(err)
		}
		server := httptest.NewServer(g)
		defer server.Close()
		sink, err := httpsink.Open(httpsink.Options{URL: server.URL, Token: ingest, Machine: machineName})
		if err != nil {
			t.Fatal(err)
		}
		defer sink.Close()
		a.d.sink = sink
		if err = sink.Heartbeat(ctx, machineName); err != nil {
			t.Fatal(err)
		}
		serve, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() {
			tick := time.NewTicker(10 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-serve.Done():
					done <- nil
					return
				case <-tick.C:
					if err := a.d.commandsOnce(serve); err != nil && serve.Err() == nil {
						done <- err
						return
					}
				}
			}
		}()
		defer func() {
			stop()
			if err := <-done; err != nil {
				t.Error(err)
			}
		}()
		c, err := gatewayclient.Open(gatewayclient.Options{URL: server.URL, Token: control})
		if err != nil {
			t.Fatal(err)
		}
		var expected []string
		command := store.Command{Kind: "run", Engine: "claude", CWD: cwd, RequestKey: "same_remote_image_send"}
		for _, value := range []uint8{50, 100} {
			i := image.NewRGBA(image.Rect(0, 0, 2, 2))
			i.SetRGBA(0, 0, color.RGBA{R: value, A: 255})
			var data bytes.Buffer
			if err := png.Encode(&data, i); err != nil {
				t.Fatal(err)
			}
			id, err := c.UploadImage(ctx, turnresult.Upload{Machine: machineName, MIME: "image/png", Data: data.Bytes()})
			if err != nil {
				t.Fatal(err)
			}
			command.AttachmentIDs = append(command.AttachmentIDs, id)
			expected = append(expected, turnresult.Digest(data.Bytes())+".png")
		}
		var run session.Session
		for range 2 {
			raw, err := c.Dispatch(ctx, machineName, command)
			if err != nil {
				t.Fatal(err)
			}
			var receipt session.Session
			if err = json.Unmarshal([]byte(raw), &receipt); err != nil || receipt.ID == "" {
				t.Fatalf("receipt=%+v err=%v", receipt, err)
			}
			if run.ID != "" && run.ID != receipt.ID {
				t.Fatalf("same request created two sessions: %s %s", run.ID, receipt.ID)
			}
			run = receipt
		}
		defer func() { _, _ = a.d.sessions.Stop(ctx, run.ID) }()
		waitFor(t, ctx, "ordered attachments reach CLI", func() bool {
			page, err := a.d.sessions.Read(ctx, session.ReadParams{ID: run.ID})
			if err != nil {
				return false
			}
			for _, e := range page.Events {
				if e.Type != engine.TypeAssistant {
					continue
				}
				a, b := strings.Index(e.Text, expected[0]), strings.Index(e.Text, expected[1])
				if a >= 0 && b > a {
					return true
				}
			}
			return false
		})
		list, err := a.d.sessions.List(ctx, session.ListOptions{})
		if err != nil || len(list) != 1 || list[0].Turns != 1 {
			t.Fatalf("expected exactly one accepted turn: %+v %v", list, err)
		}
		waitFor(t, ctx, "review checkpoint is ready", func() bool {
			review, err := a.d.sessions.Review(ctx, run.ID, run.TurnID, turnreview.Query{})
			return err == nil && review.Summary.Status == turnreview.StatusReady
		})
		found, err := a.d.sessions.Get(ctx, run.ID)
		if err != nil || found.NativeID == "" {
			t.Fatalf("managed session for remote review: %+v %v", found, err)
		}
		key := local.Key{Engine: "claude", NativeID: found.NativeID}
		now := time.Now()
		if err = a.d.db.Commit(ctx, key, local.Step{Meta: engine.SessionMeta{CWD: cwd}, Updated: now, Complete: true}); err != nil {
			t.Fatal(err)
		}
		ref := store.Ref{Machine: machineName, Engine: key.Engine, NativeID: key.NativeID}
		if err = db.WriteBatch(ctx, store.Session{Ref: ref, CWD: cwd, ManagedID: run.ID, Updated: now}, nil); err != nil {
			t.Fatal(err)
		}
		result, err := c.TurnResult(ctx, ref, turnresult.Request{TurnID: run.TurnID})
		if err != nil || result.Review.Summary.Status != turnreview.StatusReady || result.Review.Summary.FileCount != 1 {
			t.Fatalf("remote summary: %+v %v", result, err)
		}
		version := result.Review.Summary.Version
		files, err := c.TurnResult(ctx, ref, turnresult.Request{TurnID: run.TurnID, Review: turnreview.Query{List: true, Version: version}})
		if err != nil || len(files.Review.Files) != 1 || files.Review.Files[0].Path != "file" {
			t.Fatalf("remote files: %+v %v", files, err)
		}
		patch, err := c.TurnResult(ctx, ref, turnresult.Request{TurnID: run.TurnID, Review: turnreview.Query{Version: version, FileID: files.Review.Files[0].ID}})
		if err != nil || patch.Review.Patch == nil || !strings.Contains(patch.Review.Patch.Text, "-initial\n+changed") {
			t.Fatalf("remote patch: %+v %v", patch, err)
		}

	})
}

func TestLocalDetailWatchIncludesResultsFromAnEarlierTurn(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	f, db := newTestFleet(t, nil)
	key := local.Key{Engine: "codex", NativeID: "native-history-with-result"}
	ref := key.Engine + ":" + key.NativeID
	const older, newer = "turn_older_result_123", "turn_newer_result_123"
	now := time.Now()
	if err := db.Commit(ctx, key, local.Step{
		Path: "thread.jsonl", Offset: 2, Complete: true, Updated: now,
		Meta: engine.SessionMeta{CWD: t.TempDir()},
		Events: []store.Event{
			{Offset: 1, Event: engine.Event{Time: now, Type: engine.TypeAssistant, TurnID: older, Turn: 1, Text: "report"}},
			{Offset: 2, Event: engine.Event{Time: now.Add(time.Second), Type: engine.TypeAssistant, TurnID: newer, Turn: 2, Text: "done"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.PutResultAsset(ctx, ref, older, true, turnresult.Asset{
		ID: "file_history_12345", Name: "old report", Status: "ready",
	}, []byte("old report")); err != nil {
		t.Fatal(err)
	}
	found := errors.New("historical result arrived")
	err := f.conversations.Follow(ctx, ConversationFollow{
		ConversationRead: ConversationRead{ID: ref, Tail: 10, Raw: true}, Deltas: true,
	}, func(page ConversationUpdate) error {
		for _, update := range page.Results {
			if update.TurnID == older && len(update.Result.Artifacts) == 1 {
				return found
			}
		}
		return nil
	})
	if !errors.Is(err, found) {
		t.Fatalf("watch did not report the earlier result: %v", err)
	}
}
