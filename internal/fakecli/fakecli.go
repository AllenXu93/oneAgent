// Package fakecli holds stand-ins for agent CLIs, for tests of the packages that drive
// them. A test sets FAKE_ARGS to a file that receives each call.
package fakecli

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Claude is a shell script that records its argv to FAKE_ARGS, answers with the prompt, and sleeps on "hang".
// FAKE_ENV_DUMP names a file that receives the FAKE_* variables of each run.
const Claude = `#!/bin/sh
echo "$@" >> "$FAKE_ARGS"
[ -z "$FAKE_ENV_DUMP" ] || env | grep -E "${FAKE_ENV_GREP:-^FAKE_}" >> "$FAKE_ENV_DUMP"
# Like Claude with stream-json input, a turn's prompt is the first line of stdin, it
# echoes that message back, and after its result it waits for more input until stdin
# closes or it is signaled. /compact is given on plain stdin.
case "$*" in
*--input-format*)
  stream=1
  read -r line
  case "$line" in
  *'"content":['*)
    printf '%s\n' "$line" > "$FAKE_ARGS.stdin"
    prompt=$(printf '%s' "$line" | sed 's/.*"text":"\([^"]*\)".*/\1/')
    ;;
  *) prompt=$(printf '%s' "$line" | sed 's/.*"content":"\([^"]*\)".*/\1/')
  ;;
  esac
  ;;
*) prompt=$(cat) ;;
esac
# After the turn's result a held CLI keeps reading. /compact is answered with the
# lifecycle claudeHeld confirms; anything else is dropped, as an idle model would.
idle() {
  while read -r more; do
    case "$more" in
    *'/compact'*)
      [ -z "$FAKE_COMPACT_STARTED" ] || : > "$FAKE_COMPACT_STARTED"
      [ -z "$FAKE_COMPACT_SLEEP" ] || sleep "$FAKE_COMPACT_SLEEP"
      echo '{"type":"system","subtype":"status","status":"compacting","session_id":"native-1"}'
      echo '{"type":"system","subtype":"status","compact_result":"success","session_id":"native-1"}'
      echo '{"type":"system","subtype":"compact_boundary","compact_metadata":{"trigger":"manual","pre_tokens":900,"post_tokens":90},"uuid":"cb-1","session_id":"native-1"}'
      echo '{"type":"result","subtype":"success","session_id":"native-1","result":"","uuid":"res-2","result_index":1,"queued_turn_count":0,"local_command":"compact","terminal_reason":"completed"}'
      ;;
    esac
  done
}
echo '{"type":"system","subtype":"init","session_id":"native-1"}'
[ -z "$stream" ] || printf '{"type":"user","message":{"role":"user","content":"%s"},"session_id":"native-1","isReplay":true}\n' "$prompt"
if [ "$prompt" = "hang" ]; then exec sleep 60; fi
if [ "$prompt" = "slow" ]; then
  echo '{"type":"assistant","message":{"content":[{"type":"text","text":"part one"}]}}'
  sleep 1
  echo '{"type":"assistant","message":{"content":[{"type":"text","text":"part two"}]}}'
  echo '{"type":"result","subtype":"success","session_id":"native-1","result":"ok"}'
  idle
  exit 0
fi
if [ "$prompt" = "tools" ]; then
  printf '%s\n' '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"git log --oneline\nsecond line"}}]}}'
  big=$(yes 'a line of the tool output\n' | head -n 400 | tr -d '\n')
  printf '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"%s"}]}}\n' "$big"
  echo '{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"hm"},{"type":"tool_use","id":"t2","name":"Read","input":{"file_path":"docs/x.md"}}]}}'
  printf '%s\n' '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t2","is_error":true,"content":"--- FAIL: TestX\nexit status 1"}]}}'
  echo '{"type":"assistant","message":{"content":[{"type":"text","text":"all done"}]}}'
  echo '{"type":"result","subtype":"success","session_id":"native-1","result":"ok"}'
  idle
  exit 0
fi
if [ "$prompt" = "/compact" ]; then
  # A compaction run as its own turn can be made slow too, for tests of a host that
  # stops waiting while it runs.
  [ -z "$FAKE_COMPACT_STARTED" ] || : > "$FAKE_COMPACT_STARTED"
  [ -z "$FAKE_COMPACT_SLEEP" ] || sleep "$FAKE_COMPACT_SLEEP"
  echo '{"type":"system","subtype":"compact_boundary","compact_metadata":{"trigger":"manual","pre_tokens":900,"post_tokens":90}}'
  echo '{"type":"result","subtype":"success","session_id":"native-1","result":""}'
  idle
  exit 0
fi
if [ "$prompt" = "deltas" ]; then
  # Time for a Follow to attach before the turn streams.
  sleep 0.2
  echo '{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg-1"}}}'
  echo '{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hel"}}}'
  echo '{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"lo"}}}'
  echo '{"type":"assistant","message":{"id":"msg-1","content":[{"type":"text","text":"hello"}]}}'
  echo '{"type":"result","subtype":"success","session_id":"native-1","result":"ok"}'
  idle
  exit 0
fi
if [ "$prompt" = "deltas-after-tool" ]; then
  sleep 0.3
  printf '%s\n' '{"type":"assistant","message":{"id":"msg-tool","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"echo hi"}}]}}'
  printf '%s\n' '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"hi"}]}}'
  echo '{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg-2"}}}'
  echo '{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"after"}}}'
  echo '{"type":"assistant","message":{"id":"msg-2","content":[{"type":"text","text":"after"}]}}'
  echo '{"type":"result","subtype":"success","session_id":"native-1","result":"ok"}'
  idle
  exit 0
fi
if [ "$prompt" = "fail" ]; then echo '{"type":"result","is_error":true,"result":"boom"}'; exit 0; fi
printf '{"type":"assistant","message":{"content":[{"type":"text","text":"echo %s"}]},"uuid":"msg-%s"}\n' "$prompt" "$prompt"
echo '{"type":"result","subtype":"success","session_id":"native-1","result":"ok"}'
idle
`

// Agy is a shell script that prints agy's stream-json and logs its argv to FAKE_ARGS.
const Agy = `#!/bin/sh
[ "$1" != acp ] || exit 2
echo "$@" >> "$FAKE_ARGS"
echo '{"event":"init","init":{"conversation_id":"conv-1"}}'
echo '{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"hel"}}'
echo '{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"lo"}}'
echo '{"event":"result","result":{"conversation_id":"conv-1","response":"hello","status":"SUCCESS"}}'
`

// AgyImagesACP logs the ACP request bodies to FAKE_ARGS, including the exact
// image blocks sent to session/prompt. It accepts new sessions, forks and later resumes.
const AgyImagesACP = `#!/bin/sh
[ "$1" = acp ] || exit 2
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$FAKE_ARGS"
  id=${line#*\"id\":}
  id=${id%%,*}
  case "$line" in
    *'"method":"initialize"'*)
      result='{"protocolVersion":1,"agentCapabilities":{"sessionCapabilities":{"fork":{}},"promptCapabilities":{"image":true}}}' ;;
    *'"method":"session/new"'*|*'"method":"session/resume"'*|*'"method":"session/fork"'*)
      result='{"sessionId":"conv-branch","configOptions":[{"id":"mode","currentValue":"accept-edits"}]}' ;;
    *'"method":"session/prompt"'*)
      printf '%s\n' '{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"conv-branch","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"done"}}}}'
      result='{"stopReason":"end_turn"}' ;;
    *) continue ;;
  esac
  printf '{"jsonrpc":"2.0","id":%s,"result":%s}\n' "$id" "$result"
done
`

// Codex speaks enough of `codex app-server` over stdio to run real turns. A test binary
// re-enters here because the engine runs it as `<bin> app-server ...`. It logs each call
// to the file named by FAKE_ARGS.
func Codex() {
	for _, arg := range os.Args[1:] {
		if arg == "--version" {
			fmt.Println("codex-fake 1.0.0")
			return
		}
	}
	var mu sync.Mutex
	write := func(value map[string]any) {
		data, _ := json.Marshal(value)
		mu.Lock()
		defer mu.Unlock()
		_, _ = os.Stdout.Write(append(data, '\n'))
	}
	notify := func(method string, params map[string]any) { write(map[string]any{"method": method, "params": params}) }
	logCall := func(text string) {
		f, err := os.OpenFile(os.Getenv("FAKE_ARGS"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		if err == nil {
			fmt.Fprintln(f, text)
			_ = f.Close()
		}
	}
	logCall("app-server started")
	// A killed worker leaves the server reading a FIFO that no one closes, so it
	// would outlive the run as an orphan. Tests remove their temporary
	// directory when they end; leaving with it keeps that from happening. A
	// straggling client can create the directory again before this check runs,
	// so the call log, which only the test's cleanup removes, is watched too.
	if args := os.Getenv("FAKE_ARGS"); args != "" {
		dir := filepath.Dir(args)
		start, statErr := os.Stat(dir)
		argsStart, argsErr := os.Stat(args)
		go func() {
			for {
				time.Sleep(250 * time.Millisecond)
				now, err := os.Stat(dir)
				if errors.Is(err, os.ErrNotExist) ||
					statErr == nil && err == nil && !os.SameFile(start, now) {
					os.Exit(0)
				}
				if nowArgs, err := os.Stat(args); errors.Is(err, os.ErrNotExist) ||
					argsErr == nil && err == nil && !os.SameFile(argsStart, nowArgs) {
					os.Exit(0)
				}
			}
		}()
	}
	if dump := os.Getenv("FAKE_ENV_DUMP"); dump != "" {
		if f, err := os.OpenFile(dump, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600); err == nil {
			for _, entry := range os.Environ() {
				if strings.HasPrefix(entry, "FAKE_") {
					fmt.Fprintln(f, entry)
				}
			}
			_ = f.Close()
		}
	}
	thread, turn := "thr-1", "turn-1"
	refuseSteer := 0
	message := func(text string) {
		notify("item/completed", map[string]any{"threadId": thread, "turnId": turn, "item": map[string]any{"type": "agentMessage", "text": text}})
	}
	complete := func() {
		notify("turn/completed", map[string]any{"threadId": thread, "turn": map[string]any{"id": turn, "status": "completed"}})
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
			Params struct {
				Ephemeral    bool   `json:"ephemeral"`
				Isolated     bool   `json:"isolatedDynamicTools"`
				Model        string `json:"model"`
				Provider     string `json:"modelProvider"`
				ThreadID     string `json:"threadId"`
				Effort       string `json:"effort"`
				ServiceTier  string `json:"serviceTierForTurn"`
				ClientID     string `json:"clientUserMessageId"`
				SubmissionID string `json:"queuedSubmissionId"`
				Input        []struct {
					Text string `json:"text"`
				} `json:"input"`
			} `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			continue
		}
		text := ""
		if len(req.Params.Input) > 0 {
			text = req.Params.Input[0].Text
		}
		line := req.Method + " thread=" + req.Params.ThreadID + " effort=" + req.Params.Effort
		if req.Params.ServiceTier != "" {
			line += " tier=" + req.Params.ServiceTier
		}
		logCall(line)
		switch req.Method {
		case "initialize":
			write(map[string]any{"id": req.ID, "result": map[string]any{"userAgent": "fake"}})
		case "thread/start":
			if req.Params.Ephemeral {
				thread = "draft-only"
				isolated := req.Params.Isolated && os.Getenv("FAKE_CODEX_DRAFT") != "unsupported"
				write(map[string]any{"id": req.ID, "result": map[string]any{"thread": map[string]any{"id": thread, "ephemeral": true}, "isolatedDynamicTools": isolated, "modelProvider": req.Params.Provider, "model": req.Params.Model}})
				continue
			}
			write(map[string]any{"id": req.ID, "result": map[string]any{"thread": map[string]any{"id": thread}}})
		case "thread/sample":
			if os.Getenv("FAKE_CODEX_HOLD_SAMPLE") == "" {
				write(map[string]any{"id": req.ID, "result": map[string]any{"sourceTurnId": turn, "text": "检查下一步"}})
			}
		case "thread/sample/cancel":
			write(map[string]any{"id": req.ID, "result": map[string]any{}})
		case "thread/read":
			if os.Getenv("FAKE_CODEX_DRAFT") != "" {
				write(map[string]any{"id": req.ID, "result": map[string]any{"thread": map[string]any{"id": req.Params.ThreadID, "modelProvider": "original-provider", "model": "original-model"}}})
				continue
			}
			path := "/test/sessions/2026/12/31/rollout.jsonl"
			if os.Getenv("FAKE_CODEX_ARCHIVED") != "" {
				path = "/test/archived_sessions/rollout.jsonl"
			}
			write(map[string]any{"id": req.ID, "result": map[string]any{"thread": map[string]any{"id": req.Params.ThreadID, "path": path}}})
		case "thread/archive", "thread/unarchive":
			if os.Getenv("FAKE_CODEX_ARCHIVE_ERROR") != "" {
				write(map[string]any{"id": req.ID, "error": map[string]any{"code": -32600, "message": "archive refused"}})
				continue
			}
			write(map[string]any{"id": req.ID, "result": map[string]any{}})
		case "thread/fork":
			thread = "thr-fork"
			write(map[string]any{"id": req.ID, "result": map[string]any{"thread": map[string]any{"id": thread}}})
		case "thread/resume":
			thread = req.Params.ThreadID
			if _, err := os.Stat(os.Getenv("FAKE_CODEX_WRITER")); err == nil {
				write(map[string]any{"id": req.ID, "error": map[string]any{
					"code": -32600, "message": "thread " + thread + " already has an active writer",
				}})
				continue
			}
			write(map[string]any{"id": req.ID, "result": map[string]any{}})
		case "thread/queue/add", "thread/queue/list", "thread/queue/delete", "thread/turns/list":
			if queuePath := os.Getenv("FAKE_CODEX_NATIVE_QUEUE"); queuePath != "" {
				fakeCodexQueue(req.Method, queuePath, req.Params.ThreadID, req.Params.ClientID, req.Params.SubmissionID, text, scanner.Bytes(), func(result any) {
					write(map[string]any{"id": req.ID, "result": result})
				})
				continue
			}
			write(map[string]any{"id": req.ID, "error": map[string]any{"code": -32601, "message": "method not found"}})
		case "turn/start":
			if thread == "draft-only" {
				path := os.Getenv("FAKE_CODEX_NATIVE_QUEUE")
				_ = os.WriteFile(path+".draft", []byte(text), 0600)
				if os.Getenv("FAKE_CODEX_DRAFT") == "stale" {
					_ = os.WriteFile(path+".advanced", nil, 0600)
				}
				write(map[string]any{"id": req.ID, "result": map[string]any{"turn": map[string]any{"id": turn}}})
				if os.Getenv("FAKE_CODEX_DRAFT") != "hang" {
					message("继续验证这次改动")
					complete()
				}
				continue
			}
			write(map[string]any{"id": req.ID, "result": map[string]any{"turn": map[string]any{"id": turn}}})
			notify("turn/started", map[string]any{"threadId": thread, "turn": map[string]any{"id": turn}})
			// A subthread's traffic shares this connection and must be ignored.
			notify("item/completed", map[string]any{"threadId": "child", "turnId": "turn-9", "item": map[string]any{"type": "agentMessage", "text": "child noise"}})
			switch text {
			case "hang":
				// Waits for turn/steer.
				message("ready")
			case "hang-no-steer":
				message("ready")
				refuseSteer = 1
			case "slow":
				message("part one")
				go func() {
					time.Sleep(time.Second)
					message("part two")
					complete()
				}()
			default:
				message("echo " + text)
				complete()
			}
		case "turn/steer":
			if path := os.Getenv("FAKE_CODEX_STEER_REQUEST"); path != "" {
				_ = os.WriteFile(path, scanner.Bytes(), 0600)
			}
			// The first refusal mimics a turn that moved on; the next steer ends the turn.
			if refuseSteer == 1 {
				refuseSteer = 2
				write(map[string]any{"id": req.ID, "error": map[string]any{"code": -32600, "message": "turn is not steerable"}})
				continue
			}
			write(map[string]any{"id": req.ID, "result": map[string]any{}})
			if refuseSteer == 2 {
				complete()
				continue
			}
			message("steered " + text)
			complete()
		}
	}
}
