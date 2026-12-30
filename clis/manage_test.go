package clis

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/engine"
)

// toolDriver is a CLI that only the tests know. Its commands are shell one-liners that
// leave marks, so nothing is installed on this machine.
type toolDriver struct {
	id      string
	install []string
	upgrade []string
	latest  string
}

func (d toolDriver) ID() string          { return d.id }
func (d toolDriver) DisplayName() string { return "Tool " + d.id }
func (d toolDriver) Command() string     { return d.id }
func (toolDriver) Capabilities() engine.Capabilities {
	return engine.Capabilities{Steer: engine.SteerNone}
}
func (toolDriver) Sessions() engine.SessionFiles { return nil }
func (toolDriver) Models(context.Context, string, []string) engine.Catalog {
	return engine.Catalog{Source: "unavailable"}
}
func (toolDriver) Start(context.Context, engine.Request, engine.Sink) (*engine.Turn, error) {
	return nil, engine.ErrUnsupported
}
func (d toolDriver) InstallCommand() []string          { return d.install }
func (d toolDriver) UpgradeCommand() ([]string, error) { return d.upgrade, nil }
func (d toolDriver) LatestVersion(context.Context) (string, error) {
	if d.latest == "" {
		return "", engine.ErrNoLatest
	}
	return d.latest, nil
}

func sh(script string) []string { return []string{"/bin/sh", "-c", script} }

// scriptURL is the installer script server a test starts. scriptDriver asks for it so
// the download path has a driver without touching the network.
var scriptURL string

// scriptDriver installs from a downloaded script, like Claude and agy.
type scriptDriver struct{ toolDriver }

func (d scriptDriver) InstallScript(string) (engine.InstallScript, bool) {
	return engine.InstallScript{URL: scriptURL, Interpreter: "sh"}, true
}
func (scriptDriver) InstallCommand() []string { return nil }

// brokenUpgradeDriver looks installed until its upgrade asks for the binary, which it
// cannot resolve. Its installer script must not be run as a fallback.
type brokenUpgradeDriver struct{ scriptDriver }

func (brokenUpgradeDriver) UpgradeCommand() ([]string, error) {
	return nil, errors.New("binary vanished")
}

// The commands leave their marks in the file named by TOOL_MARKS.
func init() {
	engine.Register(toolDriver{id: "toolold", install: sh(`echo old-install >> "$TOOL_MARKS"`), upgrade: sh(`echo old-upgrade; echo old-upgrade >> "$TOOL_MARKS"`), latest: "2.0"})
	engine.Register(toolDriver{id: "toolnew", install: sh(`echo installing; echo new-install >> "$TOOL_MARKS"`), upgrade: sh(`exit 9`)})
	engine.Register(toolDriver{id: "toolbad", install: sh(`exit 1`), upgrade: sh(`echo bad >&2; exit 3`)})
	engine.Register(toolDriver{id: "toolnpm", install: []string{"npm", "install", "-g", "toolnpm"}, upgrade: []string{"toolnpm", "update"}})
	engine.Register(toolDriver{id: "toolenv", install: sh(`echo "$TOOL_MARKS" > "$MARK_TARGET"`)})
	engine.Register(scriptDriver{toolDriver{id: "toolscript", install: sh(`exit 99`), upgrade: sh(`exit 98`)}})
	engine.Register(brokenUpgradeDriver{scriptDriver{toolDriver{id: "toolgone"}}})
	// The install leaves a binary behind and holds the lock long enough for a second
	// installer to wait for it. OA_BIN and TOOL_MARKS come from the test's environment.
	engine.Register(toolDriver{
		id: "toolproc",
		install: sh(`echo ran >> "$TOOL_MARKS"; sleep 0.3; ` +
			`printf '#!/bin/sh\necho toolproc 1.0.0\n' > "$OA_BIN/toolproc"; chmod +x "$OA_BIN/toolproc"`),
	})
}

// tempCache keeps install locks out of the developer's cache directory, and gives child
// processes the same directory, since the helpers below are read from the environment.
func tempCache(t *testing.T) {
	t.Helper()
	cache := t.TempDir()
	t.Setenv("HOME", cache)
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("LOCALAPPDATA", cache)
}

// environment gives a PATH with only the named fake CLIs on it, each printing a version,
// and returns the file their commands write marks to.
func environment(t *testing.T, installed ...string) string {
	t.Helper()
	tempCache(t)
	bin, marksFile := t.TempDir(), filepath.Join(t.TempDir(), "marks")
	for _, name := range installed {
		script := "#!/bin/sh\necho '" + name + " 1.2.0'\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	// Keep discovery inside the fixture even when macOS has ChatGPT installed.
	t.Setenv("ONEAGENT_BIN_CODEX", filepath.Join(bin, "codex"))
	t.Setenv("TOOL_MARKS", marksFile)
	return marksFile
}

func marksOf(t *testing.T, path string) string {
	t.Helper()
	data, _ := os.ReadFile(path)
	return string(data)
}

func find(infos []Info, id string) *Info {
	for i := range infos {
		if infos[i].CLI == id {
			return &infos[i]
		}
	}
	return nil
}

func TestList(t *testing.T) {
	environment(t, "toolold", "claude")
	infos, err := List(context.Background(), ListParams{})
	if err != nil || len(infos) != 2 {
		t.Fatalf("installed = %+v, %v", infos, err)
	}
	if old := find(infos, "toolold"); old == nil || old.Version != "1.2.0" || !filepath.IsAbs(old.Path) || old.Latest != "" {
		t.Fatalf("toolold = %+v", old)
	}

	all, err := List(context.Background(), ListParams{All: true})
	if err != nil {
		t.Fatal(err)
	}
	if fresh := find(all, "toolnew"); fresh == nil || fresh.Installed || !strings.Contains(fresh.Install, "new-install") {
		t.Fatalf("toolnew = %+v", fresh)
	}
	if claude := find(all, "claude"); claude.Install != "" || !claude.Installed {
		t.Fatalf("an installed CLI shows no install command: %+v", claude)
	}
	if pi := find(all, "pi"); pi == nil || pi.Installed || pi.Install != "npm install -g @earendil-works/pi-coding-agent" {
		t.Fatalf("pi = %+v", pi)
	}

	checked, err := List(context.Background(), ListParams{Check: true})
	if err != nil {
		t.Fatal(err)
	}
	if old := find(checked, "toolold"); old.Latest != "2.0" || old.CheckError != "" {
		t.Fatalf("checked toolold = %+v", old)
	}
}

func TestInstall(t *testing.T) {
	marksFile := environment(t, "toolold")
	var out, errOut bytes.Buffer
	var planned []Action
	p := RunParams{Name: "toolnew", DryRun: true, Out: &out, Err: &errOut, Planned: func(a Action) { planned = append(planned, a) }}

	action, err := Install(context.Background(), p)
	if err != nil || !action.DryRun || len(planned) != 1 || marksOf(t, marksFile) != "" || out.Len() != 0 {
		t.Fatalf("dry run: %+v %v planned=%d marks=%q out=%q", action, err, len(planned), marksOf(t, marksFile), out.String())
	}

	p.DryRun = false
	if action, err = Install(context.Background(), p); err != nil || action.DryRun {
		t.Fatalf("install: %+v %v", action, err)
	}
	if got := marksOf(t, marksFile); got != "new-install\n" || out.String() != "installing\n" || len(planned) != 2 {
		t.Fatalf("marks %q, out %q, planned %d", got, out.String(), len(planned))
	}

	if _, err = Install(context.Background(), RunParams{Name: "toolold"}); !errors.Is(err, ErrInstalled) {
		t.Fatalf("installed twice: %v", err)
	}
	if _, err = Install(context.Background(), RunParams{Name: "toolbad", Out: &out, Err: &errOut}); err == nil {
		t.Fatal("a failing installer reported success")
	}
	if _, err = Install(context.Background(), RunParams{Name: "nope"}); err == nil {
		t.Fatal("unknown CLI")
	}
}

func TestInstallWithoutNodeSaysSo(t *testing.T) {
	environment(t)
	_, err := Install(context.Background(), RunParams{Name: "toolnpm"})
	if !errors.Is(err, ErrNoNode) || !strings.Contains(err.Error(), "Node.js") {
		t.Fatal(err)
	}
	// A dry run only says what would run, so it works before Node is installed.
	if _, err = Install(context.Background(), RunParams{Name: "toolnpm", DryRun: true}); err != nil {
		t.Fatal(err)
	}
}

func TestUpgrade(t *testing.T) {
	marksFile := environment(t, "toolold", "toolbad", "toolnew", "toolgone")
	var out, errOut bytes.Buffer
	p := RunParams{Name: "toolold", DryRun: true, Out: &out, Err: &errOut}
	if actions, err := Upgrade(context.Background(), p); err != nil || len(actions) != 1 || marksOf(t, marksFile) != "" {
		t.Fatalf("dry run: %+v %v", actions, err)
	}
	// A binary that cannot be resolved must be reported, not trigger a reinstall.
	if _, err := Upgrade(context.Background(), RunParams{Name: "toolgone"}); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("unresolvable binary: %v", err)
	}
	if marksOf(t, marksFile) != "" {
		t.Fatalf("a failed upgrade ran its installer: %q", marksOf(t, marksFile))
	}
	p.DryRun = false
	if _, err := Upgrade(context.Background(), p); err != nil || marksOf(t, marksFile) != "old-upgrade\n" || out.String() != "old-upgrade\n" {
		t.Fatalf("upgrade: %v marks=%q out=%q", err, marksOf(t, marksFile), out.String())
	}
	if _, err := Upgrade(context.Background(), RunParams{Name: "toolnpm"}); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("not installed: %v", err)
	}

	// All of them: toolbad and toolnew fail, and toolold still ran.
	out.Reset()
	actions, err := Upgrade(context.Background(), RunParams{Out: &out, Err: &errOut})
	if err == nil || !strings.Contains(err.Error(), "toolbad") || !strings.Contains(err.Error(), "toolnew") {
		t.Fatalf("failures not reported: %v", err)
	}
	failed := map[string]bool{}
	for _, a := range actions {
		failed[a.CLI] = a.Error != ""
	}
	if len(actions) != 3 || failed["toolold"] || !failed["toolbad"] || !failed["toolnew"] || !strings.Contains(errOut.String(), "bad") {
		t.Fatalf("actions = %+v, stderr %q", actions, errOut.String())
	}
}

func TestUsage(t *testing.T) {
	environment(t, "claude", "pi")
	script := `#!/bin/sh
printf '%s\n' '{"type":"control_response","response":{"subtype":"success","request_id":"quota","response":{"subscription_type":"subscription","rate_limits":{"five_hour":{"utilization":10}}}}}'
`
	if err := os.WriteFile(filepath.Join(os.Getenv("PATH"), "claude"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	reports, err := Usage(context.Background(), UsageParams{})
	if err != nil {
		t.Fatal(err)
	}
	// Only the installed CLIs, and pi is one that cannot say.
	if len(reports) != 2 {
		t.Fatalf("reports = %+v", reports)
	}
	for _, r := range reports {
		switch r.CLI {
		case "claude":
			if !r.Supported || r.Usage == nil || r.Usage.Plan != "subscription" || len(r.Usage.Windows) != 1 || r.Error != "" {
				t.Fatalf("claude = %+v", r)
			}
		case "pi":
			if r.Supported || r.Usage != nil {
				t.Fatalf("pi = %+v", r)
			}
		default:
			t.Fatalf("unexpected %+v", r)
		}
	}
	named, err := Usage(context.Background(), UsageParams{Name: "codex"})
	if err != nil || len(named) != 1 || !named[0].Supported || named[0].Error == "" {
		t.Fatalf("codex not installed = %+v, %v", named, err)
	}
	if _, err = Usage(context.Background(), UsageParams{Name: "nope"}); err == nil {
		t.Fatal("unknown CLI")
	}
}

// pathWithShell gives the test's binaries and the system's own, so an installer script
// can find sh and the commands it uses, while a CLI probe still finds only the fakes.
func pathWithShell(t *testing.T) string {
	t.Helper()
	tempCache(t)
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/bin"+string(os.PathListSeparator)+"/usr/bin")
	return bin
}

// useTLSDownloads is the download client for an installer script test server. The
// default client trusts the system roots, not the test server's certificate.
func useTLSDownloads(t *testing.T, server *httptest.Server) {
	t.Helper()
	client := server.Client()
	client.CheckRedirect = httpsRedirect
	old := downloadClient
	downloadClient = client
	t.Cleanup(func() { downloadClient = old })
}

func TestInstallScriptIsHashed(t *testing.T) {
	body := []byte("#!/bin/sh\necho script-install >> \"$TOOL_MARKS\"\n")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	defer server.Close()
	useTLSDownloads(t, server)
	scriptURL = server.URL + "/install.sh"

	pathWithShell(t)
	marksFile := filepath.Join(t.TempDir(), "marks")
	t.Setenv("TOOL_MARKS", marksFile)

	var planned []Action
	p := RunParams{Name: "toolscript", DryRun: true, Planned: func(a Action) { planned = append(planned, a) }}
	action, err := Install(context.Background(), p)
	sum := sha256.Sum256(body)
	if err != nil || len(planned) != 1 || action.URL != scriptURL || action.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("dry run: %+v, %v", action, err)
	}
	if len(action.Command) != 2 || filepath.Base(action.Command[0]) != "sh" || marksOf(t, marksFile) != "" {
		t.Fatalf("script command = %v, marks = %q", action.Command, marksOf(t, marksFile))
	}

	p.DryRun = false
	if action, err = Install(context.Background(), p); err != nil || action.Error != "" {
		t.Fatalf("install: %+v, %v", action, err)
	}
	if got := marksOf(t, marksFile); got != "script-install\n" {
		t.Fatalf("marks = %q", got)
	}
}

func TestInstallRunsWithTheGivenEnvironment(t *testing.T) {
	pathWithShell(t)
	hostMarks := filepath.Join(t.TempDir(), "host-marks")
	t.Setenv("TOOL_MARKS", hostMarks)
	ownMarks := filepath.Join(t.TempDir(), "own-marks")
	target := filepath.Join(t.TempDir(), "target")

	_, err := Install(context.Background(), RunParams{
		Name: "toolenv",
		Env:  []string{"TOOL_MARKS=" + ownMarks, "MARK_TARGET=" + target},
	})
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(target); string(data) != ownMarks+"\n" {
		t.Fatalf("installer saw %q, want the given environment", data)
	}
	if data, _ := os.ReadFile(hostMarks); len(data) != 0 {
		t.Fatalf("installer used the host's TOOL_MARKS: %q", data)
	}
}

// TestInstallScriptRequiresHTTPS checks that an installer script is only fetched over
// https, and that a redirect cannot downgrade it.
func TestInstallScriptRequiresHTTPS(t *testing.T) {
	pathWithShell(t)
	marksFile := filepath.Join(t.TempDir(), "marks")
	t.Setenv("TOOL_MARKS", marksFile)

	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("#!/bin/sh\necho plain >> \"$TOOL_MARKS\"\n"))
	}))
	defer plain.Close()
	scriptURL = plain.URL + "/install.sh"
	if _, err := Install(context.Background(), RunParams{Name: "toolscript"}); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("plain http: %v", err)
	}

	redirect := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/install.sh", http.StatusFound)
	}))
	defer redirect.Close()
	useTLSDownloads(t, redirect)
	scriptURL = redirect.URL + "/install.sh"
	if _, err := Install(context.Background(), RunParams{Name: "toolscript"}); err == nil || !strings.Contains(err.Error(), "redirect") {
		t.Fatalf("redirect to http: %v", err)
	}
	if marksOf(t, marksFile) != "" {
		t.Fatalf("a script ran: %q", marksOf(t, marksFile))
	}
}

// TestConcurrentInstallsRunOnce runs the installer in two processes, since that is the
// case the lock exists for. The helper process runs this same test.
func TestConcurrentInstallsRunOnce(t *testing.T) {
	if os.Getenv("ONEAGENT_TEST_INSTALL_HELPER") == "1" {
		_, err := Install(context.Background(), RunParams{Name: "toolproc"})
		switch {
		case err == nil:
			os.Exit(0)
		case errors.Is(err, ErrInstalled):
			os.Exit(3)
		default:
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}

	bin := pathWithShell(t)
	marksFile := filepath.Join(t.TempDir(), "marks")
	t.Setenv("TOOL_MARKS", marksFile)
	t.Setenv("OA_BIN", bin)

	command := func() *exec.Cmd {
		cmd := exec.Command(os.Args[0], "-test.run=^TestConcurrentInstallsRunOnce$")
		cmd.Env = append(os.Environ(), "ONEAGENT_TEST_INSTALL_HELPER=1")
		return cmd
	}
	first, second := command(), command()
	for _, cmd := range []*exec.Cmd{first, second} {
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
	}
	codes := []int{waitCode(first.Wait()), waitCode(second.Wait())}
	ran, installed := 0, 0
	for _, code := range codes {
		switch code {
		case 0:
			ran++
		case 3:
			installed++
		default:
			t.Fatalf("installer exited with %d; codes %v", code, codes)
		}
	}
	if ran != 1 || installed != 1 || marksOf(t, marksFile) != "ran\n" {
		t.Fatalf("ran=%d installed=%d marks=%q", ran, installed, marksOf(t, marksFile))
	}
}

// waitCode is a command's exit status, or -1 when it did not exit normally.
func waitCode(err error) int {
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	return -1
}

func TestSkipBundledCodexUpgrade(t *testing.T) {
	environment(t)
	path := filepath.Join(t.TempDir(), "ChatGPT.app", "Contents", "Resources", "codex")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho 'codex 1.2.3'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONEAGENT_BIN_CODEX", path)
	if _, err := Upgrade(t.Context(), RunParams{Name: "codex", DryRun: true}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("upgrade = %v", err)
	}
	if actions, err := Upgrade(t.Context(), RunParams{DryRun: true}); err != nil || len(actions) != 0 {
		t.Fatalf("unexpected bundled upgrade %v %v", actions, err)
	}
}
