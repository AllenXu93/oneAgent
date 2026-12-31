package engine

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

// The test binary stands in for every CLI, which keeps the fixtures portable: a driver
// runs it as <bin> <args>, and TestMain sends it here instead of to the tests.
//
// FAKE_MODE picks the scenario:
//
//	ok        a process message, then a terminal result
//	hold      the same, but the result waits for the file FAKE_GATE
//	fail      the CLI reports a failed turn
//	crash     the process prints to stderr and exits nonzero with no output
//	noresult  a process message, then a clean exit with no terminal result
//	reject    the CLI refuses the ID to resume
//	tools     a Codex probe model request that lists a tool
var fakeCLIs = map[string]func(){"claude": fakeClaude, "codex": fakeCodex, "agy": fakeAgy, "pi": fakePi, "grok": fakeGrok}

const (
	fakeReply   = "final answer"
	fakeProcess = "working"
	fakeNewID   = "new-session"
	fakeForkID  = "forked-session"
	fakeModel   = "fake-model"
)

func fakeMode() string { return os.Getenv("FAKE_MODE") }

func fakeLog(format string, args ...any) {
	f, err := os.OpenFile(os.Getenv("FAKE_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err == nil {
		fmt.Fprintf(f, format+"\n", args...)
		_ = f.Close()
	}
}

func fakeWaitGate() {
	for {
		if _, err := os.Stat(os.Getenv("FAKE_GATE")); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func fakePrint(lines ...string) {
	for _, line := range lines {
		fmt.Println(line)
	}
}

func fakeArg(args []string, name string) string {
	if i := slices.Index(args, name); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

func fakeCrash() {
	fmt.Fprintln(os.Stderr, "kaput")
	os.Exit(3)
}

func fakeClaude() {
	args := os.Args[1:]
	if slices.Contains(args, "/usage") {
		fakeLog("args %q", args)
		fakePrint(`{"type":"result","is_error":false,"local_command":"usage","result":"You are currently using your subscription to power your Claude Code usage\n\nCurrent session: 35% used · resets Nov 5, 11:39am (Asia/Singapore)"}`)
		return
	}
	// Started with stream-json input, Claude reads one message per line and stays up
	// after its result until stdin closes or it is signaled.
	stream := slices.Contains(args, "--input-format")
	input := bufio.NewReader(os.Stdin)
	var stdin []byte
	if stream {
		line, _ := input.ReadString('\n')
		stdin = []byte(line)
	} else {
		stdin, _ = io.ReadAll(input)
	}
	fakeLog("args %q", args)
	fakeLog("stdin %s", stdin)
	if strings.Contains(string(stdin), `"subtype":"get_usage"`) {
		if fakeMode() == "legacy" {
			fakePrint(`{"type":"control_response","response":{"request_id":"quota","subtype":"error","error":"get_usage is not supported"}}`)
		} else {
			fakePrint(`{"type":"system","subtype":"init"}`, `{"type":"control_response","response":{"request_id":"quota","subtype":"success","response":{"subscription_type":"max","rate_limits_available":true,"rate_limits":{"five_hour":{"utilization":35,"resets_at":"2027-01-01T08:30:00Z"}}}}}`)
		}
		return
	}
	id := fakeNewID
	if resume := fakeArg(args, "--resume"); resume != "" {
		id = resume
	}
	if slices.Contains(args, "--fork-session") {
		id = fakeForkID
	}
	system := fmt.Sprintf(`{"type":"system","subtype":"init","session_id":%q,"model":%q}`, id, fakeModel)
	assistant := fmt.Sprintf(`{"type":"assistant","message":{"model":%q,"content":[{"type":"text","text":%q}]}}`, fakeModel, fakeProcess)
	result := fmt.Sprintf(`{"type":"result","subtype":"success","session_id":%q,"result":%q}`, id, fakeReply)
	echo := func(text string) string {
		return fmt.Sprintf(`{"type":"user","message":{"role":"user","content":%q},"session_id":%q,"isReplay":true}`, text, id)
	}
	// message is the text of a stream-json user message.
	message := func(line string) string {
		var m struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		}
		_ = json.Unmarshal([]byte(line), &m)
		return m.Message.Content
	}
	if stream {
		system += "\n" + echo(message(string(stdin)))
	}
	// idle is where Claude waits after a result, when the CLI has not quit by itself.
	idle := func() {
		if stream {
			_, _ = io.Copy(io.Discard, input)
		}
	}
	if strings.TrimSpace(string(stdin)) == "/compact" {
		boundary := `{"type":"system","subtype":"compact_boundary","compact_metadata":{"trigger":"manual","pre_tokens":1000,"post_tokens":100}}`
		switch fakeMode() {
		case "ok":
			fakePrint(system, boundary, fmt.Sprintf(`{"type":"result","subtype":"success","session_id":%q,"result":""}`, id))
			return
		case "noboundary":
			fakePrint(system, fmt.Sprintf(`{"type":"result","subtype":"success","session_id":%q,"result":""}`, id))
			return
		}
	}
	switch fakeMode() {
	case "crash":
		fakeCrash()
	case "fail":
		fakePrint(system, `{"type":"result","is_error":true,"subtype":"error","result":"boom"}`)
		os.Exit(1)
	case "failed-steer":
		fakePrint(system, assistant)
		_, _ = input.ReadString('\n')
		fakePrint(`{"type":"result","is_error":true,"subtype":"error","result":"upstream 502","queued_turn_count":0}`)
		idle()
	case "reject":
		message := "No conversation found with session ID: " + id
		fmt.Fprintln(os.Stderr, message)
		fakePrint(fmt.Sprintf(`{"type":"result","is_error":true,"subtype":"error_during_execution","session_id":%q,"errors":[%q]}`, id, message))
		os.Exit(1)
	case "noresult":
		fakePrint(system, assistant)
	case "hold":
		fakePrint(system, assistant)
		fakeWaitGate()
		fakePrint(result)
		idle()
	case "steer":
		// The result waits for a steer, which Claude takes into the turn.
		fakePrint(system, assistant)
		line, _ := input.ReadString('\n')
		fakeLog("steer %s", line)
		text := message(line)
		fakePrint(echo(text), fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"text","text":%q}]}}`, "steered: "+text),
			fmt.Sprintf(`{"type":"result","subtype":"success","session_id":%q,"result":%q}`, id, "answer with "+text))
		idle()
	case "late":
		// A result comes before the steer is taken, so a second turn answers it.
		fakePrint(system, assistant)
		fakeWaitGate()
		fakePrint(result)
		line, _ := input.ReadString('\n')
		text := message(line)
		fakePrint(echo(text), fmt.Sprintf(`{"type":"result","subtype":"success","session_id":%q,"result":%q}`, id, "second answer to "+text))
		idle()
	default:
		fakePrint(system, assistant, result)
		idle()
	}
}

func fakeAgy() {
	args := os.Args[1:]
	if slices.Contains(args, "--help") {
		if fakeMode() != "legacy" {
			fakePrint("  usage    Show account quota usage")
		}
		return
	}
	if len(args) > 0 && args[0] == "usage" {
		fakeLog("args %q", args)
		fakePrint(`{"status":"SUCCESS","num_turns":0,"command":{"name":"usage","data":{"groups":[
			{"name":"Gemini Models","buckets":[{"window":"weekly","remaining_fraction":0.57,"reset_time":"2026-12-01T02:08:45Z"},{"window":"5h","remaining_fraction":1}]},
			{"name":"Claude and GPT models","buckets":[{"window":"5h","disabled":true},{"window":"weekly","remaining_fraction":-1}]}
		]}}}`)
		return
	}
	if slices.Contains(args, "models") {
		fakePrint("fast\tFast model", "deep\tDeep model", "")
		return
	}
	if slices.Contains(args, "acp") {
		fakeLog("args %q", args)
		if fakeMode() != "legacy" {
			fakeAgyACP()
		}
		return
	}
	fakeLog("args %q", args)
	id := fakeNewID
	if resume := fakeArg(args, "--conversation"); resume != "" {
		id = resume
	}
	init := fmt.Sprintf(`{"event":"init","init":{"conversation_id":%q}}`, id)
	text := fmt.Sprintf(`{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":%q}}`, fakeProcess)
	tool := `{"event":"step_update","step_update":{"step_index":1,"step_type":"tool","tool_name":"run","state":"RUNNING"}}`
	result := fmt.Sprintf(`{"event":"result","result":{"conversation_id":%q,"response":%q,"status":"SUCCESS"}}`, id, fakeReply)
	switch fakeMode() {
	case "crash":
		fakeCrash()
	case "fail", "reject":
		fakePrint(init, `{"event":"result","result":{"status":"ERROR","error":"boom"}}`)
		os.Exit(1)
	case "noresult":
		fakePrint(init, text, tool)
	case "hold":
		fakePrint(init, text, tool)
		fakeWaitGate()
		fakePrint(result)
	default:
		fakePrint(init, text, tool, result)
	}
}

// fakePi speaks pi's RPC on stdin and stdout. Like the real one it stays up after the
// turn settles, until stdin closes or it is signaled.
func fakePi() {
	args := os.Args[1:]
	if slices.Contains(args, "--list-models") {
		// Some pi versions print the table to stderr.
		fmt.Fprintln(os.Stderr, "provider  model       context  max-out  thinking  images")
		fmt.Fprintln(os.Stderr, "fake      fake-model  32K      4.1K     no        no")
		fmt.Fprintln(os.Stderr, "fake      deep-model  200K     8K       yes       yes")
		return
	}
	fakeLog("args %q", args)
	if fakeMode() == "crash" {
		fakeCrash()
	}
	id := fakeNewID
	if resume := fakeArg(args, "--session"); resume != "" {
		id = resume
		if fakeMode() == "reject" {
			fmt.Fprintf(os.Stderr, "No session found matching '%s'\n", id)
			os.Exit(1)
		}
	}
	if fork := fakeArg(args, "--fork"); fork != "" {
		id = fakeForkID
	}
	assistant := func(text, stop, errText string) string {
		return fmt.Sprintf(`{"type":"message_end","message":{"role":"assistant","provider":"fake","model":%q,"stopReason":%q,"errorMessage":%q,"content":[{"type":"text","text":%q}]}}`, fakeModel, stop, errText, text)
	}
	reply := func(command json.RawMessage, name, data string) {
		fakePrint(fmt.Sprintf(`{"id":%s,"type":"response","command":%q,"success":true,"data":%s}`, command, name, data))
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		fakeLog("rpc %s", scanner.Text())
		var command struct {
			ID   json.RawMessage `json:"id"`
			Type string          `json:"type"`
		}
		if json.Unmarshal(scanner.Bytes(), &command) != nil {
			continue
		}
		switch command.Type {
		case "get_state":
			state := id
			if fakeMode() == "noid" {
				state = ""
			}
			reply(command.ID, "get_state", fmt.Sprintf(`{"sessionId":%q,"model":{"id":%q,"provider":"fake"}}`, state, fakeModel))
		case "steer":
			reply(command.ID, "steer", `{"disposition":"queued"}`)
		case "compact":
			fakePrint(`{"type":"compaction_start","reason":"manual"}`)
			if fakeMode() == "fail" {
				fakePrint(`{"type":"compaction_end","reason":"manual","aborted":false,"willRetry":false,"errorMessage":"boom"}`,
					fmt.Sprintf(`{"id":%s,"type":"response","command":"compact","success":false,"error":"boom"}`, command.ID))
				continue
			}
			fakePrint(`{"type":"compaction_end","reason":"manual","result":{"tokensBefore":1000,"estimatedTokensAfter":100},"aborted":false,"willRetry":false}`)
			reply(command.ID, "compact", `{"tokensBefore":1000,"estimatedTokensAfter":100}`)
		case "prompt":
			if fakeMode() == "handled" {
				reply(command.ID, "prompt", `{"disposition":"handled"}`)
				continue
			}
			reply(command.ID, "prompt", `{"disposition":"started"}`)
			// Like pi, keep reading commands while the run goes on.
			go func() {
				fakePrint(`{"type":"agent_start"}`, assistant(fakeProcess, "toolUse", ""))
				switch fakeMode() {
				case "noresult":
					os.Exit(0)
				case "fail":
					fakePrint(assistant("", "error", "boom"), `{"type":"auto_retry_end","success":false,"attempt":3,"finalError":"boom"}`, `{"type":"agent_settled","aborted":false}`)
					return
				case "hold":
					fakeWaitGate()
				}
				fakePrint(`{"type":"tool_execution_start","toolCallId":"c1","toolName":"bash","args":{"command":"ls"}}`,
					`{"type":"tool_execution_end","toolCallId":"c1","toolName":"bash","result":{"content":[{"type":"text","text":"files"}]},"isError":false}`,
					assistant(fakeReply, "stop", ""), `{"type":"agent_end","messages":[],"willRetry":false}`, `{"type":"agent_settled","aborted":false}`)
			}()
		}
	}
}

var fakeBaseURL = regexp.MustCompile(`base_url="([^"]+)"`)

func fakeCodex() {
	args := os.Args[1:]
	if slices.Contains(args, "--version") {
		fmt.Println("codex-fake 1.0.0")
		return
	}
	if slices.Contains(args, "debug") {
		fmt.Printf(`{"models":[{"slug":%q,"display_name":"Fake","visibility":"list","supported_reasoning_levels":[{"effort":"low"},{"effort":"high"},{"effort":"ultra"}],"input_modalities":["text","image"],"service_tiers":[{"id":"priority"}]},{"slug":"internal","visibility":"hide"}]}`+"\n", fakeModel)
		return
	}
	fakeLog("args %q", args)
	if fakeMode() == "crash" {
		fakeCrash()
	}
	provider := ""
	if match := fakeBaseURL.FindStringSubmatch(strings.Join(args, " ")); match != nil {
		provider = match[1]
	}
	reply := func(id json.RawMessage, result string) { fakePrint(fmt.Sprintf(`{"id":%s,"result":%s}`, id, result)) }
	thread := ""
	notify := func(method, params string) {
		fakePrint(fmt.Sprintf(`{"method":%q,"params":{"threadId":%q,"turnId":"turn-1",%s}}`, method, thread, params))
	}
	message := func(text string) {
		phase := "final_answer"
		if text == fakeProcess {
			phase = "commentary"
		}
		notify("item/completed", fmt.Sprintf(`"item":{"type":"agentMessage","phase":%q,"text":%q}`, phase, text))
	}
	complete := func(turn string) {
		fakePrint(fmt.Sprintf(`{"method":"turn/completed","params":{"threadId":%q,"turn":%s}}`, thread, turn))
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		fakeLog("rpc %s", scanner.Text())
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				ThreadID string `json:"threadId"`
			} `json:"params"`
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			reply(req.ID, `{}`)
		case "account/rateLimits/read":
			reply(req.ID, `{"rateLimits":{"planType":"plus","primary":{"usedPercent":42,"windowDurationMins":300,"resetsAt":1793850000},"secondary":{"usedPercent":7,"resetsAt":null}}}`)
		case "config/read":
			reply(req.ID, fmt.Sprintf(`{"config":{"model":%q}}`, fakeModel))
		case "thread/start":
			thread = fakeNewID
			reply(req.ID, fmt.Sprintf(`{"thread":{"id":%q},"model":%q}`, thread, fakeModel))
		case "thread/read":
			dir, status := "sessions/2026/12/31", "idle"
			if fakeMode() == "archived" {
				dir = "archived_sessions"
			}
			if fakeMode() == "archive-active" {
				status = "active"
			}
			reply(req.ID, fmt.Sprintf(`{"thread":{"id":%q,"path":"/home/codex/%s/test.jsonl","status":{"type":%q}}}`, req.Params.ThreadID, dir, status))
		case "thread/archive", "thread/unarchive":
			if fakeMode() == "archive-error" {
				fakePrint(fmt.Sprintf(`{"id":%s,"error":{"code":-32600,"message":"cannot archive thread"}}`, req.ID))
				continue
			}
			reply(req.ID, `{}`)
		case "thread/fork":
			thread = fakeForkID
			switch fakeMode() {
			case "fork-empty":
				thread = ""
			case "fork-source":
				thread = req.Params.ThreadID
			case "fork-reject":
				fakePrint(fmt.Sprintf(`{"id":%s,"error":{"code":-32600,"message":"unsupported lastTurnId"}}`, req.ID))
				continue
			}
			reply(req.ID, fmt.Sprintf(`{"thread":{"id":%q},"model":%q}`, thread, fakeModel))
		case "thread/resume":
			thread = req.Params.ThreadID
			switch fakeMode() {
			case "reject":
				fakePrint(fmt.Sprintf(`{"id":%s,"error":{"code":-32600,"message":"no rollout found for thread id %s"}}`, req.ID, thread))
				continue
			case "busy":
				fakePrint(fmt.Sprintf(`{"id":%s,"error":{"code":-32600,"message":"thread %s already has an active writer"}}`, req.ID, thread))
				continue
			}
			reply(req.ID, fmt.Sprintf(`{"model":%q}`, fakeModel))
		case "thread/compact/start":
			reply(req.ID, `{}`)
			fakePrint(fmt.Sprintf(`{"method":"turn/started","params":{"threadId":%q,"turn":{"id":"turn-1"}}}`, thread))
			if fakeMode() == "fail" {
				complete(`{"id":"turn-1","status":"failed","error":{"message":"boom"}}`)
				continue
			}
			notify("item/completed", `"item":{"type":"contextCompaction"}`)
			complete(`{"id":"turn-1","status":"completed"}`)
		case "turn/start":
			reply(req.ID, `{"turn":{"id":"turn-1"}}`)
			fakePrint(fmt.Sprintf(`{"method":"turn/started","params":{"threadId":%q,"turn":{"id":"turn-1"}}}`, thread))
			if provider != "" {
				message(fakeModelTurn(provider))
				complete(`{"id":"turn-1","status":"completed"}`)
				continue
			}
			message(fakeProcess)
			switch fakeMode() {
			case "noresult":
				return
			case "fail":
				complete(`{"id":"turn-1","status":"failed","error":{"message":"boom"}}`)
				continue
			case "hold":
				fakeWaitGate()
			}
			message(fakeReply)
			complete(`{"id":"turn-1","status":"completed"}`)
		}
	}
}

func fakeGrok() {
	args := os.Args[1:]
	if slices.Contains(args, "models") {
		fakePrint("  - grok-4.7", "  * magpie/grok/grok-4.7 (default)", "")
		return
	}
	fakeLog("args %q", args)
	if slices.Contains(args, "stdio") {
		fakeGrokACP()
		return
	}
	id := fakeNewID
	if resume := fakeArg(args, "--resume"); resume != "" {
		id = resume
	}
	if slices.Contains(args, "--fork-session") {
		id = fakeForkID
	}
	working := fmt.Sprintf(`{"type":"text","data":%q}`, fakeProcess)
	// The tool line flushes the text, so a turn that never reaches end still
	// reports the process message. The same line is what lets a cancel test
	// see an event before the process waits.
	tool := `{"type":"tool_call","toolCallId":"c1","toolName":"read_file","rawInput":{}}`
	end := fmt.Sprintf(`{"type":"end","stopReason":"end_turn","sessionId":%q,"text":%q,"model":%q}`, id, fakeReply, fakeModel)
	switch fakeMode() {
	case "crash":
		fakeCrash()
	case "fail", "reject":
		fakePrint(`{"type":"error","message":"boom"}`)
		os.Exit(1)
	case "noresult":
		fakePrint(working, tool)
	case "hold":
		fakePrint(working, tool)
		fakeWaitGate()
		fakePrint(end)
	default:
		fakePrint(working, tool, end)
	}
}

func fakeGrokACP() {
	id := fakeNewID
	respond := func(id int64, result string) {
		fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":%s}\n", id, result)
	}
	refuse := func(id int64, code int, message string) {
		fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":%d,\"error\":{\"code\":%d,\"message\":%q}}\n", id, code, message)
	}
	update := func(body string) {
		fmt.Printf("{\"jsonrpc\":\"2.0\",\"method\":\"session/update\",\"params\":{\"sessionId\":%q,\"update\":%s}}\n", id, body)
	}
	message := func(text string) {
		update(fmt.Sprintf(`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":%q}}`, text))
	}
	var final atomic.Value
	final.Store(fakeReply)
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		fakeLog("%s", scanner.Bytes())
		var req struct {
			ID     int64
			Method string
			Params struct {
				SessionID string
				Text      string
			}
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			if fakeMode() == "crash" {
				fakeCrash()
			}
			if fakeMode() == "acp-no-images" {
				respond(req.ID, `{"protocolVersion":1}`)
			} else {
				respond(req.ID, `{"protocolVersion":1,"agentCapabilities":{"promptCapabilities":{"image":true}}}`)
			}
		case "_x.ai/session/fork":
			respond(req.ID, fmt.Sprintf(`{"newSessionId":%q}`, fakeForkID))
		case "session/new":
			respond(req.ID, fmt.Sprintf(`{"sessionId":%q}`, id))
		case "session/resume":
			if fakeMode() == "reject" {
				refuse(req.ID, -32603, "Path not found.")
				continue
			}
			id = req.Params.SessionID
			respond(req.ID, `{}`)
		case "session/prompt":
			if fakeMode() == "suggestion" {
				message(fakeReply)
				respond(req.ID, `{"stopReason":"end_turn"}`)
				fakeACPSuggestions(id)
				continue
			}
			message(fakeProcess)
			update(`{"sessionUpdate":"tool_call","toolCallId":"c1","title":"read_file"}`)
			switch fakeMode() {
			case "noresult":
				return
			case "fail":
				refuse(req.ID, -32603, "boom")
			case "hold", "steer", "steer-rejected":
				go func(callID int64) {
					fakeWaitGate()
					message(final.Load().(string))
					respond(callID, fmt.Sprintf(`{"stopReason":"end_turn","_meta":{"modelId":%q}}`, fakeModel))
				}(req.ID)
			default:
				message(fakeReply)
				respond(req.ID, fmt.Sprintf(`{"stopReason":"end_turn","_meta":{"modelId":%q}}`, fakeModel))
			}
		case "_x.ai/interject":
			if fakeMode() == "steer-rejected" {
				refuse(req.ID, -32601, "Method not found")
				continue
			}
			final.Store(req.Params.Text)
			respond(req.ID, `{"result":{"status":"queued"}}`)
		}
	}
}

// fakeModelTurn plays a CLI's side of a turn against the capability probe's endpoint.
func fakeModelTurn(url string) string {
	body := `{"tools":[]}`
	if fakeMode() == "tools" {
		body = `{"tools":[{"name":"shell"}]}`
	}
	for {
		resp, err := http.Post(url+"/responses", "application/json", strings.NewReader(body))
		if err != nil {
			return ""
		}
		data, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if !strings.Contains(string(data), "function_call") {
			return codexProbeReply
		}
	}
}
