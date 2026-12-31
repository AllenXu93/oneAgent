//go:build darwin || linux

package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/AllenXu93/oneAgent/store"
)

func TestGatewayPushesTaskContextAndSourceSummaryOnHandoffStartAndRemoteSend(t *testing.T) {
	ctx := context.Background()
	db := memstore.New()
	docs, err := handoff.OpenDirectory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	wsKey := "git:example.invalid/team/app"
	for _, m := range []struct {
		name, path string
	}{
		{"mac", "/Users/dev/app"},
		{"cloud", "/srv/app"},
	} {
		if err := db.Heartbeat(ctx, m.name); err != nil {
			t.Fatal(err)
		}
		if err := db.WriteMachine(ctx, m.name, store.MachineInfo{
			CommandVersion: store.CommandVersion,
			Workspaces:     []store.WorkspaceRef{{Key: wsKey, Name: "app", Path: m.path}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	sourceRef := store.Ref{Machine: "mac", Engine: "codex", NativeID: "src-1"}
	sourceRow := store.Session{
		Ref: sourceRef, CWD: "/Users/dev/app", Workspace: "app", WorkspaceID: wsKey,
		Title: "迁移中心网关", Model: "gpt-5", Status: store.StatusCompleted, Updated: now,
	}
	sourceEvents := []store.Event{
		{Offset: 10, Event: engine.Event{Time: now.Add(-2 * time.Minute), Type: engine.TypeUser, Text: "检查 demo-cloud 8443 端口并完成迁移"}},
		{Offset: 20, Event: engine.Event{Time: now.Add(-time.Minute), Type: engine.TypeAssistant, Text: "已完成验证，8443 TLS 正常，PR: https://example.invalid/pr/88"}},
	}
	if err := db.WriteBatch(ctx, sourceRow, sourceEvents); err != nil {
		t.Fatal(err)
	}

	var dispatchedCommands []dispatched
	gw, err := New(Options{
		Store:    db,
		Handoffs: docs,
		Mode:     ModeTailnet,
		Tokens: map[string]Token{
			"control": {Secret: controlToken, Control: true},
			"cloud":   {Secret: "cloud-ingest-only", Ingest: true, Machine: "cloud"},
		},
		Dispatch: func(_ context.Context, machine string, command store.Command) (string, error) {
			dispatchedCommands = append(dispatchedCommands, dispatched{machine: machine, command: command})
			switch command.Kind {
			case "handoff-capture":
				raw, _ := json.Marshal(handoff.CaptureResult{
					Snapshot:       handoff.Snapshot{Subdir: ""},
					SourceRevision: &handoff.Revision{Branch: "main", Head: "abc123"},
					SourceRemote:   "example.invalid/team/app",
				})
				return string(raw), nil
			case "handoff-start":
				raw, _ := json.Marshal(handoff.Child{ID: "managed-child-1", CWD: "/srv/app", Status: store.StatusInProgress})
				return string(raw), nil
			default:
				return `{"mode":"started"}`, nil
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{gateway: gw}

	// 1. Publish and start a cross-machine workspace handoff to cloud (which only has an ingest token).
	pub := f.request(t, "POST", "/v1/sessions/"+sourceRef.String()+"/handoff", controlToken,
		`{"use_workspace":true,"machine":"cloud","engine":"agy","instruction":"请继续执行云端验证"}`)
	if pub.Code != http.StatusCreated {
		t.Fatalf("publish status = %d, body = %s", pub.Code, pub.Body.String())
	}
	var rec handoff.Record
	if err := json.Unmarshal(pub.Body.Bytes(), &rec); err != nil {
		t.Fatal(err)
	}
	start := f.request(t, "POST", "/v1/handoffs/"+rec.ID+"/start", controlToken, `{}`)
	if start.Code != http.StatusOK {
		t.Fatalf("start status = %d, body = %s", start.Code, start.Body.String())
	}
	var startCmd *store.Command
	for i := range dispatchedCommands {
		if dispatchedCommands[i].command.Kind == "handoff-start" {
			startCmd = &dispatchedCommands[i].command
		}
	}
	if startCmd == nil {
		t.Fatal("gateway did not dispatch handoff-start")
	}
	var delivery handoff.Delivery
	if err := json.Unmarshal(startCmd.Handoff, &delivery); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"[oneAgent Task Group]",
		"id=mac:codex:src-1",
		`title="迁移中心网关"`,
		"source_summary (mac:codex:src-1):",
		"检查 demo-cloud 8443 端口并完成迁移",
		"已完成验证，8443 TLS 正常，PR: https://example.invalid/pr/88",
		"http://localhost/fleet/read",
	} {
		if !strings.Contains(delivery.TaskContext, want) {
			t.Fatalf("Delivery.TaskContext missing %q:\n%s", want, delivery.TaskContext)
		}
	}

	// 2. Once the child session exists, remote sends to both child and parent carry authoritative Command.TaskContext.
	childRef := store.Ref{Machine: "cloud", Engine: "agy", NativeID: "child-native-1"}
	if err := db.WriteBatch(ctx, store.Session{
		Ref: childRef, ManagedID: "managed-child-1", CWD: "/srv/app",
		Workspace: "app", WorkspaceID: wsKey, Title: "云端验证", Model: "gemini-4",
		Status: store.StatusCompleted, Updated: now,
	}, nil); err != nil {
		t.Fatal(err)
	}

	sendChild := f.request(t, "POST", "/v1/sessions/"+childRef.String()+"/messages", controlToken, `{"text":"继续核对日志"}`)
	if sendChild.Code != http.StatusAccepted {
		t.Fatalf("send child status = %d, body = %s", sendChild.Code, sendChild.Body.String())
	}
	lastChild := dispatchedCommands[len(dispatchedCommands)-1].command
	if !strings.Contains(lastChild.TaskContext, "id=mac:codex:src-1") ||
		!strings.Contains(lastChild.TaskContext, "PR: https://example.invalid/pr/88") {
		t.Fatalf("remote send to child missing pushed TaskContext:\n%s", lastChild.TaskContext)
	}

	sendSource := f.request(t, "POST", "/v1/sessions/"+sourceRef.String()+"/messages", controlToken, `{"text":"看下 AGY 的验证结果"}`)
	if sendSource.Code != http.StatusAccepted {
		t.Fatalf("send source status = %d, body = %s", sendSource.Code, sendSource.Body.String())
	}
	lastSource := dispatchedCommands[len(dispatchedCommands)-1].command
	if !strings.Contains(lastSource.TaskContext, "id=cloud:agy:child-native-1") ||
		!strings.Contains(lastSource.TaskContext, `title="云端验证"`) {
		t.Fatalf("remote send to source missing peer child metadata:\n%s", lastSource.TaskContext)
	}
}
