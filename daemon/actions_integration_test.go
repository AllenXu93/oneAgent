//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/gateway"
	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

const codexActionFixture = `#!/bin/sh
while IFS= read -r line; do
  printf '%s\n' "$line" >> wire.jsonl
  id=${line#*'"id":'}
  id=${id%%,*}
  case "$line" in
    *'"method":"initialize"'*)
      case "$line" in *'"experimentalApi":true'*) ;; *) exit 2 ;; esac
      printf '{"id":%s,"result":{"userAgent":"fake-codex"}}\n' "$id";;
    *'"method":"thread/start"'*)
      case "$line" in *'"approvalPolicy":"on-request"'*'"approvalsReviewer":"user"'*'"sandbox":"workspace-write"'*) ;; *) exit 3 ;; esac
      printf '{"id":%s,"result":{"thread":{"id":"native-action"}}}\n' "$id";;
    *'"method":"turn/start"'*)
      printf '{"id":%s,"result":{"turn":{"id":"native-turn"}}}\n' "$id"
      printf '%s\n' '{"method":"turn/started","params":{"threadId":"native-action","turn":{"id":"native-turn"}}}'
      printf '%s\n' '{"id":"r-approval","method":"item/commandExecution/requestApproval","params":{"threadId":"native-action","turnId":"native-turn","itemId":"a","command":"printf hello","reason":"Review the command","availableDecisions":["accept","acceptForSession","decline"]}}';;
    *'"id":"r-approval"'*)
      case "$line" in *'"decision":"accept"'*) ;; *) exit 4 ;; esac
      printf '%s\n' '{"method":"serverRequest/resolved","params":{"threadId":"native-action","requestId":"r-approval"}}'
      printf '%s\n' '{"id":91,"method":"item/tool/requestUserInput","params":{"threadId":"native-action","turnId":"native-turn","itemId":"q","questions":[{"id":"color","header":"Color","question":"Which color?","options":[{"label":"Blue","description":"Blue option"}]},{"id":"details","header":"Details","question":"Add details","isOther":true}]}}';;
    *'"id":91'*)
      case "$line" in *'"color":{"answers":["Blue"]}'*'"details":{"answers":["Follow the example"]}'*) ;; *) exit 5 ;; esac
      printf '%s\n' '{"method":"serverRequest/resolved","params":{"threadId":"native-action","requestId":91}}'
      printf '%s\n' '{"method":"item/completed","params":{"threadId":"native-action","turnId":"native-turn","item":{"type":"agentMessage","id":"message","text":"received"}}}'
      printf '%s\n' '{"method":"turn/completed","params":{"threadId":"native-action","turn":{"id":"native-turn","status":"completed"}}}';;
  esac
done
`

const claudeActionFixture = `#!/bin/sh
case "$*" in *"--permission-mode default --permission-prompt-tool stdio"*) ;; *) exit 2 ;; esac
read -r first
printf '%s\n' '{"type":"system","subtype":"init","session_id":"native-action"}' '{"type":"user","isReplay":true,"session_id":"native-action"}'
printf '%s\n' '{"type":"control_request","request_id":"allow","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"printf hello"}}}'
read -r permission
case "$permission" in *'"request_id":"allow"'*'"behavior":"allow"'*'"updatedInput":{"command":"printf hello"}'*) ;; *) exit 3 ;; esac
printf '%s\n' '{"type":"control_request","request_id":"ask","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","input":{"questions":[{"question":"Colors?","multiSelect":true,"options":[{"label":"Blue"},{"label":"Green"}]},{"question":"Details?"}]}}}'
read -r answer
case "$answer" in *'"request_id":"ask"'*'"answers":{"Colors?":"Blue, Green, Other","Details?":"Follow the example"}'*'"questions":'*'"type":"control_response"'*) ;; *) exit 4 ;; esac
printf '%s\n' '{"type":"result","subtype":"success","session_id":"native-action","result":"received"}'
`

func TestManagedCodexActionsUseOriginalTurnAndNativeRequest(t *testing.T) {
	testManagedActions(t, "codex", codexActionFixture)
}

func TestManagedClaudeActionsUseOriginalTurnAndNativeRequest(t *testing.T) {
	testManagedActions(t, "claude", claudeActionFixture)
}

func testManagedActions(t *testing.T, cli, fixture string) {
	ctx, cancel := context.WithTimeout(context.Background(), 22*time.Second)
	defer cancel()
	dir := t.TempDir()
	bin := filepath.Join(dir, cli)
	if err := os.WriteFile(bin, []byte(fixture), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONEAGENT_BIN_"+strings.ToUpper(cli), bin)
	const node = "codex-actions"
	ref := store.Ref{Machine: node, Engine: cli, NativeID: "native-action"}
	db := memstore.New()
	owner := newMachine(t, db, node)
	run, err := owner.d.sessions.Run(ctx, session.RunParams{
		Engine: cli, CWD: dir, Settings: session.SessionSettings{Interactive: true}, Turn: session.TurnSpec{Prompt: "run a command"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = owner.d.sessions.Stop(context.Background(), run.ID) }()
	conv := newConversations(owner.d.sessions, owner.d.db)
	now := time.Now()
	if err := owner.d.db.Commit(ctx, local.Key{Engine: ref.Engine, NativeID: ref.NativeID}, local.Step{
		Path: "native.jsonl", Offset: 1, Updated: now, Meta: engine.SessionMeta{CWD: dir},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.WriteBatch(ctx, store.Session{Ref: ref, ManagedID: run.ID, CWD: dir, Updated: now}, nil); err != nil {
		t.Fatal(err)
	}
	waitAction := func(kind string) engine.PendingAction {
		t.Helper()
		var page store.Transcript
		var readErr error
		for ctx.Err() == nil {
			page, readErr = conv.Read(ctx, ConversationRead{ID: run.ID, View: session.ViewChat})
			for _, pending := range engine.PendingActions(page.Events) {
				if pending.Kind == kind {
					return pending
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		wire, _ := os.ReadFile(filepath.Join(dir, "wire.jsonl"))
		t.Fatalf("native %s request missing: transcript=%+v err=%v CLI wire=%s", kind, page, readErr, wire)
		return engine.PendingAction{}
	}
	g, err := gateway.New(gateway.Options{Store: db, Tokens: map[string]gateway.Token{
		"phone": {Secret: "controller", Control: true, Machine: node},
		"read":  {Secret: "reader"},
	}, Dispatch: func(ctx context.Context, machine string, command store.Command) (string, error) {
		if machine != node || command.Engine != cli || command.NativeID != ref.NativeID {
			t.Errorf("misrouted command: %s %+v", machine, command)
		}
		bytes, _ := json.Marshal(command)
		result, failure := owner.d.execute(ctx, bytes)
		if failure != "" {
			return "", errors.New(failure)
		}
		return result, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(g)
	defer server.Close()
	reply := func(token string, action engine.PendingAction, turn, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/sessions/"+ref.String()+"/turns/"+turn+"/actions/"+action.ID, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(raw)
	}
	approval := waitAction("command")
	if approval.Command != "printf hello" || approval.TurnID == "" ||
		strings.Join(approval.Decisions, ",") != "accept,decline" {
		t.Fatalf("wrong approval: %+v", approval)
	}
	if code, _ := reply("reader", approval, approval.TurnID, `{"decision":"accept"}`); code != http.StatusForbidden {
		t.Fatalf("read-only reply got HTTP %d", code)
	}
	if code, _ := reply("controller", approval, "different-turn", `{"decision":"accept"}`); code == http.StatusNoContent {
		t.Fatal("stale turn was allowed to answer")
	}
	if code, _ := reply("controller", approval, approval.TurnID, `{"decision":"acceptForSession"}`); code == http.StatusNoContent {
		t.Fatal("permanent approval was allowed")
	}
	if code, out := reply("controller", approval, approval.TurnID, `{"decision":"accept"}`); code != http.StatusNoContent {
		t.Fatalf("answer approval: %d %s", code, out)
	}
	input := waitAction("input")
	if len(input.Questions) != 2 || input.TurnID != approval.TurnID {
		t.Fatalf("wrong user input request: %+v", input)
	}
	if code, _ := reply("controller", approval, approval.TurnID, `{"decision":"accept"}`); code == http.StatusNoContent {
		t.Fatal("already-resolved approval was answered again")
	}
	if code, _ := reply("controller", input, input.TurnID, `{"answers":{"color":"Yellow","details":"Follow the example"}}`); code == http.StatusNoContent {
		t.Fatal("unlisted option was allowed")
	}
	if cli == "claude" {
		client, err := gatewayclient.Open(gatewayclient.Options{URL: server.URL, Token: "controller"})
		if err != nil {
			t.Fatal(err)
		}
		answer := engine.ActionReply{Answers: map[string]string{"0": "Other", "1": "Follow the example"}, Choices: map[string][]string{"0": {"Blue", "Green"}}}
		_, err = client.Dispatch(ctx, node, store.Command{Kind: "reply_action", NativeID: ref.NativeID, Engine: cli, TurnID: input.TurnID, ActionID: input.ID, ActionReply: &answer})
		if err != nil {
			t.Fatal(err)
		}
	} else if code, out := reply("controller", input, input.TurnID, `{"answers":{"color":"Blue","details":"Follow the example"}}`); code != http.StatusNoContent {
		t.Fatalf("answer questions: %d %s", code, out)
	}
	result, err := owner.d.sessions.WaitTurn(ctx, run.ID, input.TurnID)
	if err != nil || result.Status != session.StatusCompleted || result.Output != "received" {
		t.Fatalf("wrong terminal result %+v: %v", result, err)
	}

	// WaitTurn may publish before the worker has finalized session metadata.
	watchWait(t, owner.d.sessions, run.ID, session.StatusCompleted)
	change := store.ApprovalChange{ManagedID: run.ID, Expected: "interactive", Mode: "bypass"}
	cmd := store.Command{Kind: "set_approval", NativeID: ref.NativeID, Engine: cli, ApprovalChange: &change}
	if _, err := owner.d.setRemoteApproval(ctx, cmd); err == nil {
		t.Fatal("remote bypass allowed")
	}
	change.Mode = "default"
	dispatch := func(token string) (string, error) {
		client, err := gatewayclient.Open(gatewayclient.Options{URL: server.URL, Token: token})
		if err != nil {
			t.Fatal(err)
		}
		return client.Dispatch(ctx, node, cmd)
	}
	if _, err := dispatch("reader"); err == nil {
		t.Fatal("reader changed policy")
	}
	change.ManagedID = "another"
	if _, err := dispatch("controller"); err == nil {
		t.Fatal("retargeted policy change")
	}
	change.ManagedID = run.ID
	if mode, err := dispatch("controller"); err != nil || mode != "default" {
		t.Fatalf("change approval: %q %v", mode, err)
	}
	if _, err := dispatch("controller"); err == nil {
		t.Fatal("accepted stale request")
	}
	if snap, err := owner.d.sessions.QueueSnapshot(run.ID); err != nil || snap.Approval != "default" {
		t.Fatal(snap, err)
	}

	// The desktop uses a machine-local socket, including for an explicit Full grant.
	fleet := newFleet(owner.cfg, "", owner.d.sessions, owner.d.db, conv)
	fleet.bus = newBus()
	localCtx, stop := context.WithCancel(ctx)
	defer stop()
	ready := make(chan struct{})
	close(ready)
	closeSocket, err := owner.d.serveConversations(localCtx, conv, fleet, ready, stop)
	if err != nil {
		t.Fatal(err)
	}
	defer closeSocket()
	desktop, err := ConnectConversations(ctx, Options{StateDir: owner.state, Config: owner.cfg}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer desktop.Close()
	if _, err := desktop.List(ctx); err != nil {
		t.Fatal(err)
	}
	change.Expected, change.Mode = "default", "bypass"
	p := daemonapi.FleetApproval{Key: run.ID, Change: change}
	if mode, err := desktop.SetApproval(ctx, p); err != nil || mode != "bypass" {
		t.Fatalf("local approval: %q %v", mode, err)
	}
	if snap, err := desktop.QueueSnapshot(ctx, run.ID); err != nil || snap.Approval != "bypass" || len(snap.ApprovalOptions) == 0 {
		t.Fatal(snap, err)
	}
}
