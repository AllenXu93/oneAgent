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
var fakeCLIs = map[string]func(){"claude": fakeClaude, "codex": fakeCodex, "agy": fakeAgy}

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
	stdin, _ := io.ReadAll(os.Stdin)
	fakeLog("args %q", args)
	fakeLog("stdin %s", stdin)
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
	switch fakeMode() {
	case "crash":
		fakeCrash()
	case "fail":
		fakePrint(system, `{"type":"result","is_error":true,"subtype":"error","result":"boom"}`)
		os.Exit(1)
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
	default:
		fakePrint(system, assistant, result)
	}
}

func fakeAgy() {
	args := os.Args[1:]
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

var fakeBaseURL = regexp.MustCompile(`base_url="([^"]+)"`)

func fakeCodex() {
	args := os.Args[1:]
	if slices.Contains(args, "--version") {
		fmt.Println("codex-fake 1.0")
		return
	}
	if slices.Contains(args, "debug") {
		fmt.Printf(`{"models":[{"slug":%q}]}`+"\n", fakeModel)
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
		notify("item/completed", fmt.Sprintf(`"item":{"type":"agentMessage","text":%q}`, text))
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
		case "config/read":
			reply(req.ID, fmt.Sprintf(`{"config":{"model":%q}}`, fakeModel))
		case "thread/start":
			thread = fakeNewID
			reply(req.ID, fmt.Sprintf(`{"thread":{"id":%q},"model":%q}`, thread, fakeModel))
		case "thread/resume":
			thread = req.Params.ThreadID
			if fakeMode() == "reject" {
				fakePrint(fmt.Sprintf(`{"id":%s,"error":{"code":-32600,"message":"no rollout found for thread id %s"}}`, req.ID, thread))
				continue
			}
			reply(req.ID, fmt.Sprintf(`{"model":%q}`, fakeModel))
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
