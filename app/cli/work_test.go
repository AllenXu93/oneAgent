//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/workitem"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

const reportJSON = `{"goal":"交付模板","progress":"已写入模板","outputs":["docs/template.md"]}`

func TestWorkReportInputIsStrict(t *testing.T) {
	if report, err := decodeWorkReport(strings.NewReader(reportJSON), "json"); err != nil || report.Goal != "交付模板" || len(report.Outputs) != 1 {
		t.Fatalf("valid report = %+v, %v", report, err)
	}
	for _, input := range []string{
		`null`, `[]`, `{"goal":"x"}`, `{"goal":"x","progress":" "}`,
		`{"Goal":"x","progress":"y"}`, `{"goal":"x","goal":"y","progress":"z"}`,
		`{"goal":"x","progress":"y","next":null}`, `{"goal":"x","progress":"y","outputs":[null]}`,
		`{"goal":"x","progress":"y","outputs":["a",2]}`,
		`{"goal":"x","progress":"y","unknown-debug-value":"body-must-stay-private"}`,
		`{"goal":"x","progress":"password=body-must-stay-private"}`,
		`{"goal":"x","progress":"y"}` + "\xff",
		reportJSON + " {}",
		strings.Repeat(" ", workitem.MaxReportBytes) + reportJSON,
	} {
		if _, err := decodeWorkReport(strings.NewReader(input), "json"); err == nil || strings.Contains(err.Error(), "body-must-stay-private") || strings.Contains(err.Error(), "unknown-debug-value") {
			t.Errorf("invalid input was accepted or echoed: %v", err)
		}
	}
}

func TestWorkReportLinesIsStrictAndOptIn(t *testing.T) {
	const valid = "goal: 交付模板\r\nprogress: 已写入\r\nnext: 评审\r\noutput: doc:a.md\r\noutput: doc-b.md\r\nreference: 旧模板\r\n"
	report, err := decodeWorkReport(strings.NewReader(valid), "lines")
	if err != nil || report.Goal != "交付模板" || report.Progress != "已写入" || report.Next != "评审" ||
		strings.Join(report.Outputs, ",") != "doc:a.md,doc-b.md" || strings.Join(report.References, ",") != "旧模板" {
		t.Fatalf("valid lines report = %+v, %v", report, err)
	}
	for _, input := range []string{
		"goal: x\n", "goal: x\nprogress:   \n",
		"goal: x\ngoal: y\nprogress: z\n", "goal: x\nprogress: y\nprogress: z\n",
		"goal: x\nprogress: y\nnext: z\nnext: f\n", "goal: x\nprogress: y\nnext:\nnext: f\n",
		"goal: x\nprogress: y\noutputs: body-must-stay-private\n", "Goal: x\nprogress: y\n",
		"goal: x\nprogress y\n", "goal: x\nprogress: y\n\n", "goal: x\nprogress: y\x00\n",
		"goal: x\nprogress: password=body-must-stay-private\n", "goal: x\nprogress: y\xff\n",
		strings.Repeat(" ", workitem.MaxReportBytes) + valid, reportJSON,
	} {
		if _, err := decodeWorkReport(strings.NewReader(input), "lines"); err == nil || strings.Contains(err.Error(), "body-must-stay-private") {
			t.Errorf("invalid lines input was accepted or echoed: %v", err)
		}
	}
	for _, flags := range [][]string{nil, {"--format", "body-must-stay-private"}} {
		out, err := executeWorkCLI(valid, append([]string{"work", "report", "--stdin"}, flags...)...)
		if out != "" || err == nil || strings.Contains(err.Error(), "body-must-stay-private") || strings.Contains(err.Error(), "local work service") {
			t.Fatalf("non-opted-in CLI input reached the daemon or leaked text: %q, %v", out, err)
		}
	}
}

func TestWorkReportIdentityHints(t *testing.T) {
	t.Setenv("GEMINI_CLI", "")
	t.Setenv("CODEX_THREAD_ID", "codex-run")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv(session.SessionIDEnv, "managed-run")
	t.Setenv(session.StateDirEnv, t.TempDir())
	req := workRequest(&options{}, store.WorkReport{})
	if req.Engine != "codex" || req.NativeID != "codex-run" || req.ManagedID != "managed-run" || req.CWD == "" || req.RequestID == "" {
		t.Fatalf("native and managed hints = %+v", req)
	}
	req = workRequest(&options{state: t.TempDir()}, store.WorkReport{})
	if req.ManagedID != "" || req.NativeID != "codex-run" {
		t.Fatalf("managed hint crossed state directories: %+v", req)
	}
	t.Setenv("CLAUDE_CODE_SESSION_ID", "claude-run")
	req = workRequest(&options{}, store.WorkReport{})
	if req.Engine != "" || req.NativeID != "" || req.ManagedID != "" {
		t.Fatalf("ambiguous hints were forwarded: %+v", req)
	}
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv(session.StateDirEnv, "")
	req = workRequest(&options{}, store.WorkReport{})
	if req.Engine != "" || req.NativeID != "" || req.ManagedID != "" {
		t.Fatalf("missing hints were replaced: %+v", req)
	}
}

func TestWorkReportGeminiIdentityDoesNotClaimNativeSession(t *testing.T) {
	t.Setenv("GEMINI_CLI", "1")
	t.Setenv("GEMINI_SESSION_ID", "hook-only-hint")
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv(session.SessionIDEnv, "inherited-managed")
	t.Setenv(session.StateDirEnv, t.TempDir())
	req := workRequest(&options{}, store.WorkReport{})
	if req.Engine != "gemini" || req.NativeID != "" || req.ManagedID != "" {
		t.Fatalf("unexpected Gemini identity: %+v", req)
	}
	t.Setenv("CODEX_THREAD_ID", "inherited-codex")
	req = workRequest(&options{}, store.WorkReport{})
	if req.Engine != "" || req.NativeID != "" || req.ManagedID != "" {
		t.Fatalf("ambiguous identities were forwarded: %+v", req)
	}
}

func TestWorkCLIWithIsolatedSocket(t *testing.T) {
	t.Setenv("GEMINI_CLI", "")
	t.Setenv("CODEX_THREAD_ID", "codex-run")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv(session.SessionIDEnv, "")
	t.Setenv(session.StateDirEnv, "")
	state := t.TempDir()
	if err := os.Chmod(state, 0700); err != nil {
		t.Fatal(err)
	}
	path, err := session.DaemonSocket(state)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(path)) })
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	received := make(chan store.WorkRequest, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /work/register", func(w http.ResponseWriter, r *http.Request) {
		var req store.WorkFileRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.CWD == "" || len(req.Report.Outputs) != 1 {
			http.Error(w, "invalid file", http.StatusBadRequest)
			return
		}
		fmt.Fprintln(w, `{"origin":"file","id":"local-file"}`)
	})
	mux.HandleFunc("POST /work/report", func(w http.ResponseWriter, r *http.Request) {
		var req store.WorkRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		switch req.Report.Goal {
		case "old":
			http.Error(w, "body-must-stay-private", http.StatusNotFound)
		case "slow":
			<-r.Context().Done()
		default:
			received <- req
			fmt.Fprintln(w, `{"state":"received","receipt":"local-receipt"}`)
		}
	})
	mux.HandleFunc("POST /work/list", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, `[{"id":"work_1","goal":"交付模板","progress":"已写入","next":"评审"}]`)
	})
	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	run := func(input string, args ...string) (string, error) {
		t.Helper()
		return executeWorkCLI(input, append(args, "--state-dir", state)...)
	}
	output, err := run(reportJSON, "work", "report", "--stdin")
	if err != nil || output != "{\"state\":\"received\",\"receipt\":\"local-receipt\"}\n" {
		t.Fatalf("report output = %q, %v", output, err)
	}
	if req := <-received; req.RequestID == "" || req.Engine != "codex" || req.NativeID != "codex-run" || req.Report.Progress != "已写入模板" {
		t.Fatalf("daemon request = %+v", req)
	}
	output, err = run("goal: 交付模板\nprogress: 已写入模板\noutput: docs/template.md\n", "work", "report", "--stdin", "--format", "lines")
	if err != nil || output != "{\"state\":\"received\",\"receipt\":\"local-receipt\"}\n" {
		t.Fatalf("lines report output = %q, %v", output, err)
	}
	if req := <-received; req.Report.Goal != "交付模板" || strings.Join(req.Report.Outputs, ",") != "docs/template.md" {
		t.Fatalf("daemon did not receive the canonical report: %+v", req)
	}
	output, err = run(reportJSON, "work", "register", "--stdin")
	if err != nil || !strings.Contains(output, `"state":"registered"`) {
		t.Fatalf("explicit file registration: %s %v", output, err)
	}
	output, err = run(reportJSON, "work", "report", "--stdin", "--file-fallback")
	if err != nil || !strings.Contains(output, "local-receipt") {
		t.Fatalf("linked reporting must win: %s %v", output, err)
	}
	<-received
	t.Setenv("CODEX_THREAD_ID", "")
	output, err = run(reportJSON, "work", "report", "--stdin", "--file-fallback")
	if err != nil || !strings.Contains(output, `"state":"registered"`) {
		t.Fatalf("opt-in fallback: %s %v", output, err)
	}
	t.Setenv("CODEX_THREAD_ID", "codex-run")
	output, err = run("", "work", "list", "--json")
	if err != nil || !strings.Contains(output, `"id":"work_1"`) {
		t.Fatalf("list output = %q, %v", output, err)
	}
	output, err = run("", "work", "list")
	if err != nil || !strings.Contains(output, "Next: 评审") {
		t.Fatalf("list output = %q, %v", output, err)
	}
	output, err = run(`{"goal":"old","progress":"y"}`, "work", "report", "--stdin")
	if err == nil || output != "" || !strings.Contains(err.Error(), "versions") || strings.Contains(err.Error(), "body-must-stay-private") {
		t.Fatalf("old daemon output = %q, %v", output, err)
	}
	start := time.Now()
	output, err = run(`{"goal":"slow","progress":"y"}`, "work", "report", "--stdin")
	if err == nil || output != "" || !strings.Contains(err.Error(), "timed out") || time.Since(start) > 2*time.Second {
		t.Fatalf("slow daemon output = %q, %v after %v", output, err, time.Since(start))
	}
}

func TestWorkSocketPermissionErrorKeepsPathPrivate(t *testing.T) {
	for _, errno := range []error{syscall.EPERM, syscall.EACCES} {
		wrapped := fmt.Errorf("local read failed: %w", &net.OpError{
			Op:   "dial",
			Net:  "unix",
			Addr: &net.UnixAddr{Name: "/private/daemon.sock", Net: "unix"},
			Err:  &os.SyscallError{Syscall: "connect", Err: errno},
		})
		for _, classified := range []error{workConnectError(wrapped), workServiceError(context.Background(), wrapped)} {
			if classified != errWorkSocketPermission || strings.Contains(classified.Error(), "/private/daemon.sock") {
				t.Errorf("unexpected or unsafe socket diagnosis: %v", classified)
			}
		}
	}
}
func TestWorkCLIOfflineLeavesStateUntouched(t *testing.T) {
	state := filepath.Join(t.TempDir(), "absent")
	out, err := executeWorkCLI(reportJSON, "work", "report", "--stdin", "--state-dir", state)
	if err == nil || out != "" {
		t.Fatalf("offline report = %q, %v", out, err)
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatalf("offline report created state: %v", err)
	}
}

func TestWorkInstructionsIsolatedHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, "custom-codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "custom-claude"))
	override := filepath.Join(os.Getenv("CODEX_HOME"), "AGENTS.override.md")
	ordinary := filepath.Join(os.Getenv("CODEX_HOME"), "AGENTS.md")
	claude := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "CLAUDE.md")
	original := "Existing personal rule without a trailing newline"
	for _, file := range []string{override, ordinary} {
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(original), 0640); err != nil {
			t.Fatal(err)
		}
	}
	run := func(action, engine string, flags ...string) (string, error) {
		t.Helper()
		return executeWorkCLI("", append([]string{"work", "instructions", action, engine}, flags...)...)
	}
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	preview, err := run("install", "codex")
	if err != nil || !strings.Contains(preview, override) || !strings.Contains(preview, "+## OneAgent 工作记录") || strings.Contains(preview, original) || read(override) != original {
		t.Fatalf("preview = %q, %v", preview, err)
	}
	for _, engine := range []string{"codex", "claude"} {
		if _, err := run("install", engine, "--apply"); err != nil {
			t.Fatal(err)
		}
		again, err := run("install", engine, "--apply")
		if err != nil || !strings.Contains(again, "No changes.") {
			t.Fatalf("reinstall %s = %q, %v", engine, again, err)
		}
	}
	if read(ordinary) != original || !strings.HasPrefix(read(override), original) ||
		!strings.Contains(read(claude), "work report --stdin --format lines <<'REPORT'") ||
		!strings.Contains(read(claude), "沿用原来的 goal") || !strings.Contains(read(override), "完整的 HTTPS URL") ||
		strings.Contains(read(claude), "<<'JSON'") || strings.Contains(read(claude), "functions.exec") {
		t.Fatal("installation changed the wrong instruction files")
	}
	if info, err := os.Stat(override); err != nil || info.Mode().Perm() != 0640 {
		t.Fatalf("instruction file mode was lost: %v, %v", info, err)
	}
	if _, err := run("remove", "codex"); err != nil || read(override) == original {
		t.Fatalf("remove preview changed the instructions: %v", err)
	}
	if _, err := run("remove", "codex", "--apply"); err != nil || read(override) != original {
		t.Fatalf("Codex removal did not restore original content: %v", err)
	}
	edited := strings.Replace(read(claude), "脱敏事实", "手改事实", 1)
	if err := os.WriteFile(claude, []byte(edited), 0600); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"install", "remove"} {
		if _, err := run(action, "claude", "--apply"); err == nil || read(claude) != edited {
			t.Fatalf("edited Claude block was overwritten or accepted during %s: %v", action, err)
		}
	}
}

func TestWorkInstructionsUseEngineHomesAndConfiguredRoots(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("GEMINI_CLI_HOME", filepath.Join(home, "custom-gemini"))
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, "custom-pi"))
	t.Setenv("GROK_HOME", filepath.Join(home, "custom-grok"))
	configFile := filepath.Join(home, "settings.toml")
	if err := os.WriteFile(configFile, []byte("description = 'unrelated test setting'\n[work]\nroots = ['~/Projects', '/work/release']\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for engine, relativePath := range map[string]string{
		"gemini": "custom-gemini/.gemini/GEMINI.md", "agy": ".gemini/GEMINI.md",
		"pi": "custom-pi/AGENTS.md", "grok": "custom-grok/AGENTS.md", "opencode": "config/opencode/AGENTS.md",
	} {
		t.Run(engine, func(t *testing.T) {
			out, err := executeWorkCLI("", "work", "instructions", "generate", engine, "--config", configFile)
			if err != nil || !strings.Contains(out, "--format lines --file-fallback") || !strings.Contains(out, "~/Projects") ||
				!strings.Contains(out, "/work/release") || strings.Contains(out, "unrelated test setting") {
				t.Fatalf("generate = %q, %v", out, err)
			}
			path := filepath.Join(home, relativePath)
			if _, err := executeWorkCLI("", "work", "instructions", "install", engine, "--config", configFile, "--apply"); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(data), out) {
				t.Fatalf("expected generated rule at %s: %v", path, err)
			}
		})
	}
}

func executeWorkCLI(input string, args ...string) (string, error) {
	var output bytes.Buffer
	root := newRoot(&options{})
	root.SetArgs(args)
	root.SetIn(strings.NewReader(input))
	root.SetOut(&output)
	root.SetErr(&output)
	err := root.Execute()
	return output.String(), err
}
