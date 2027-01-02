//go:build darwin || linux

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine/driver/claude"
	"github.com/AllenXu93/oneAgent/engine/driver/pi"
)

func TestInteractivePiBeforePromptReply(t *testing.T) {
	bin := script(t, `
 read -r state
 echo '{"type":"response","id":"1","success":true,"data":{"sessionId":"pi-native"}}'
 read -r prompt
 echo '{"type":"extension_ui_request","method":"select","id":"q","title":"Pick one","options":["A","B"]}'
 read -r answer
 case "$answer" in *'"id":"q"'*'"type":"extension_ui_response"'*'"value":"B"'*) ;; *) exit 3 ;; esac
 echo '{"type":"extension_ui_request","method":"confirm","id":"p","title":"Publish?"}'
 read -r decision
 case "$decision" in *'"confirmed":false'*'"id":"p"'*) ;; *) exit 4 ;; esac
 echo '{"type":"response","id":"2","success":true,"data":{"disposition":"handled"}}'
 `)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	events := make(chan Event, 12)
	turn, err := (piDriver{}).Start(ctx, Request{Bin: bin, CWD: t.TempDir(), Prompt: "hello", Interactive: true}, Sink{Event: func(e Event) {
		if e.Type == TypeNotice {
			events <- e
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	next := func(kind string) string {
		t.Helper()
		select {
		case e := <-events:
			if e.Kind != kind || e.CallID == "" {
				t.Fatalf("wrong event %+v", e)
			}
			return e.CallID
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return ""
	}
	q := next(ActionRequested)
	if err := turn.ReplyAction(q, ActionReply{Answers: map[string]string{"value": "other"}}); err == nil {
		t.Fatal("accepted an invented choice")
	}
	if err := turn.ReplyAction(q, ActionReply{Answers: map[string]string{"value": "B"}}); err != nil {
		t.Fatal(err)
	}
	// Pi can emit the second question as soon as the write completes,
	// even before the sender has published the first resolution.
	var id string
	for range 2 {
		select {
		case e := <-events:
			switch {
			case e.Kind == ActionResolved && e.CallID == q:
			case e.Kind == ActionRequested && e.CallID != q:
				id = e.CallID
			default:
				t.Fatal(e)
			}
		case result := <-turn.Done:
			t.Fatalf("Pi exited before confirmation: %+v", result)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if id == "" {
		t.Fatal("missing confirmation")
	}
	if err := turn.ReplyAction(id, ActionReply{Decision: "decline"}); err != nil {
		t.Fatal(err)
	}
	if next(ActionResolved) != id {
		t.Fatal("wrong resolution")
	}
	if result := <-turn.Done; result.Err != nil {
		t.Fatal(result.Err)
	}
}

func TestInteractiveACPScopedOptions(t *testing.T) {
	c := newTurnActions(Request{}, Sink{}.withDefaults())
	handle := c.acpHandler(true, func() string { return "s" })
	in := acpRPC.parse([]byte(`{"id":28,"method":"session/request_permission","params":{"sessionId":"s","toolCall":{"kind":"execute","title":"echo hello"},"options":[{"optionId":"permanent","kind":"allow_always"},{"optionId":"one","kind":"allow_once"},{"optionId":"deny","kind":"reject_once"}]}}`))
	var response string
	send := func(v any) error { data, _ := json.Marshal(v); response = string(data); return nil }
	if c.acpHandler(true, func() string { return "other" })(in, send) || !handle(in, send) {
		t.Fatal("wrong session")
	}
	id := actionID(in.id)
	if err := c.reply(id, ActionReply{Decision: "permanent"}); err == nil {
		t.Fatal("accepted permanent decision")
	}
	if err := c.reply(id, ActionReply{Decision: "accept"}); err != nil {
		t.Fatal(err)
	}
	if response != `{"id":28,"jsonrpc":"2.0","result":{"outcome":{"optionId":"one","outcome":"selected"}}}` {
		t.Fatal(response)
	}
	if err := c.reply(id, ActionReply{Decision: "decline"}); !errors.Is(err, ErrActionGone) {
		t.Fatal(err)
	}
	if _, err := acpFallback(Request{Interactive: true}, "grok", errGrokACPUnavailable); err == nil {
		t.Fatal("interactive turn fell back to unattended mode")
	}
}

func TestInteractiveCodexPermissions(t *testing.T) {
	c := codexActions{turnActions: newTurnActions(Request{}, Sink{}.withDefaults()), owns: func(string, string) bool { return true }}
	in := jsonRPC.parse([]byte(`{"id":"p","method":"item/permissions/requestApproval","params":{"threadId":"s","turnId":"t","permissions":{"network":{"enabled":true}}}}`))
	var response string
	if !c.request(in, func(v any) error { data, _ := json.Marshal(v); response = string(data); return nil }) {
		t.Fatal("unhandled")
	}
	if err := c.reply(actionID(in.id), ActionReply{Decision: "grantTurn"}); err != nil {
		t.Fatal(err)
	}
	if response != `{"id":"p","result":{"permissions":{"network":{"enabled":true}},"scope":"turn"}}` {
		t.Fatal(response)
	}
	secret := jsonRPC.parse([]byte(`{"id":"secret","method":"item/tool/requestUserInput","params":{"threadId":"s","turnId":"t","questions":[{"id":"a","question":"secret","isSecret":true}]}}`))
	if c.request(secret, nil) {
		t.Fatal("published secret input")
	}
}

func TestInteractiveReplayAndTimeout(t *testing.T) {
	req := Request{Dir: t.TempDir()}
	events := make(chan Event, 8)
	sink := Sink{Event: func(e Event) { events <- e }}
	c := newTurnActions(req, sink)
	r, ok := pi.Interaction([]byte(`{"method":"editor","title":"Edit","prefill":"draft","timeout":35}`))
	if !ok || r.Questions[0].Prefill != "draft" {
		t.Fatal(r)
	}
	id := json.RawMessage(`"edit"`)
	c.offer(id, r, nil, false)
	if (<-events).Kind != ActionRequested {
		t.Fatal("missing request")
	}
	select {
	case e := <-events:
		if e.Kind != ActionResolved {
			t.Fatal(e)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("expired request still open")
	}
	replay := newTurnActions(req, sink)
	replay.offer(id, r, nil, false)
	if !errors.Is(replay.reply(actionID(id), ActionReply{Decision: "skip"}), ErrActionGone) {
		t.Fatal("replayed dialog is answerable")
	}
}

func TestClaudeInteractiveDeniedAndSecret(t *testing.T) {
	var req claude.Control
	if err := json.Unmarshal([]byte(`{"request_id":"id","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","input":{"questions":[{"question":"secret","isSecret":true}]}}}`), &req); err != nil {
		t.Fatal(err)
	}
	if _, ok := req.Interaction(""); ok {
		t.Fatal("secret question")
	}
	wire, _ := json.Marshal(req.Response(claude.Denied()))
	if !strings.Contains(string(wire), `"behavior":"deny"`) || strings.Contains(string(wire), "secret") {
		t.Fatal(string(wire))
	}
}

func TestInteractiveACPDriverRoundTrip(t *testing.T) {
	for _, driver := range []Driver{grokDriver{}, agyDriver{}} {
		t.Run(driver.ID(), func(t *testing.T) {
			bin := script(t, `
case "$*" in *--always-approve*|*--dangerously-skip-permissions*) exit 3;; esac
read -r initialize
echo '{"id":1,"result":{"protocolVersion":1}}'
read -r create
echo '{"id":2,"result":{"sessionId":"owned","configOptions":[{"id":"mode","currentValue":"default"}]}}'
read -r prompt
case "$prompt" in *'"method":"session/prompt"'*) ;; *) exit 4;; esac
echo '{"id":"permission","method":"session/request_permission","params":{"sessionId":"owned","toolCall":{"kind":"edit","title":"write file","locations":[{"path":"/repo/file"}]},"options":[{"optionId":"persist","kind":"allow_always"},{"optionId":"reject","kind":"reject_once"}]}}'
read -r answer
case "$answer" in *'"id":"permission"'*'"optionId":"reject"'*) ;; *) exit 5;; esac
echo '{"id":4294967296,"result":{"stopReason":"end_turn"}}'
`)
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			events := make(chan Event, 4)
			turn, err := driver.Start(ctx, Request{Interactive: true, CWD: t.TempDir(), Prompt: "hi", Bin: bin}, Sink{Event: func(e Event) {
				if e.Kind == ActionRequested {
					events <- e
				}
			}})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case e := <-events:
				var a Action
				if json.Unmarshal(e.Input, &a) != nil || a.Kind != "files" || a.Command != "/repo/file" || strings.Join(a.Decisions, ",") != "decline" {
					t.Fatal(a)
				}
				if err := turn.ReplyAction(e.CallID, ActionReply{Decision: "decline"}); err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if result := <-turn.Done; result.Err != nil {
				t.Fatal(result.Err)
			}
		})
	}
}

func TestAdoptedACPPermission(t *testing.T) {
	for _, d := range []Driver{agyDriver{}, grokDriver{}} {
		t.Run(d.ID(), func(t *testing.T) {
			bin := script(t, `
case "$*" in *--always-approve*|*--dangerously-skip-permissions*) exit 3;; esac
read -r init
echo '{"id":1,"result":{"protocolVersion":1,"agentInfo":{"version":"1.6.7"},"agentCapabilities":{"loadSession":true}}}'
read -r load
case "$load" in *session/load*|*session/resume*) ;; *) exit 4;; esac
echo '{"id":2,"result":{"sessionId":"owned","configOptions":[{"id":"mode","currentValue":"default"}]}}'
read -r prompt
case "$prompt" in *session/prompt*) ;; *) exit 5;; esac
echo '{"id":"write","method":"session/request_permission","params":{"sessionId":"owned","toolCall":{"kind":"edit","title":"write_file","locations":[{"path":"/repo/article.md"}]},"options":[{"optionId":"persist","kind":"allow_always"},{"optionId":"once","kind":"allow_once"},{"optionId":"reject","kind":"reject_once"}]}}'
read -r answer
case "$answer" in *'"id":"write"'*'"optionId":"once"'*) ;; *) exit 6;; esac
echo '{"id":4294967296,"result":{"stopReason":"end_turn"}}'
`)
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			events := make(chan Event, 2)
			turn, err := d.Start(ctx, Request{CWD: t.TempDir(), Bin: bin, Resume: "owned", NativePermissions: true, Prompt: "write"}, Sink{NativeID: func(string) {}, Event: func(e Event) {
				if e.Kind == ActionRequested || strings.Contains(e.Text, "unhandled request") {
					events <- e
				}
			}})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case e := <-events:
				var action Action
				if e.Kind != ActionRequested || json.Unmarshal(e.Input, &action) != nil || action.Kind != "files" || action.Command != "/repo/article.md" || strings.Join(action.Decisions, ",") != "accept,decline" || turn.ReplyAction == nil {
					t.Fatalf("no one-time file approval: %s %s", e.Kind, e.Text)
				}
				if err := turn.ReplyAction(e.CallID, ActionReply{Decision: "accept"}); err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if result := <-turn.Done; result.Err != nil {
				t.Fatal(result.Err)
			}
		})
	}
}

func TestAdoptedAgyExplicitBypass(t *testing.T) {
	bin := script(t, `
case "$*" in *--dangerously-skip-permissions*) ;; *) exit 3;; esac
read -r init
echo '{"id":1,"result":{"protocolVersion":1,"agentInfo":{"version":"1.6.7"},"agentCapabilities":{"loadSession":true}}}'
read -r load
case "$load" in *session/load*owned*) ;; *) exit 4;; esac
echo '{"id":2,"result":{"sessionId":"owned","configOptions":[{"id":"mode","currentValue":"default","options":[{"value":"accept-edits"}]}]}}'
read -r setting
case "$setting" in *session/set_config_option*accept-edits*) ;; *) exit 5;; esac
echo '{"id":3,"result":{"configOptions":[{"id":"mode","currentValue":"accept-edits"}]}}'
read -r prompt
case "$prompt" in *session/prompt*) ;; *) exit 6;; esac
echo '{"id":4294967296,"result":{"stopReason":"end_turn"}}'
`)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	turn, err := (agyDriver{}).Start(ctx, Request{CWD: t.TempDir(), Bin: bin, Resume: "owned", NativePermissions: true, UnsafeBypass: true, Prompt: "write"}, Sink{NativeID: func(string) {}, Event: func(Event) {}})
	if err != nil {
		t.Fatal(err)
	}
	if result := <-turn.Done; result.Err != nil {
		t.Fatal(result.Err)
	}
}
