package clis

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
)

// The kinds of failure a caller can tell apart with errors.Is. The text of each error
// is the message for the user.
var (
	ErrNotInstalled = errors.New("clis: not installed")
	ErrInstalled    = errors.New("clis: already installed")
	ErrNoNode       = errors.New("clis: npm is missing")
	// ErrUnsupported means the CLI has no install command or no usage report.
	ErrUnsupported = errors.New("clis: not supported")
)

type kindError struct {
	error
	kind error
}

func (e kindError) Unwrap() error { return e.error }

func (e kindError) Is(target error) bool { return target == e.kind }

func fail(kind error, format string, args ...any) error {
	return kindError{fmt.Errorf(format, args...), kind}
}

// Info is one CLI. Path and Version are set only when it is installed, and Version may
// stay empty if the CLI would not say.
type Info struct {
	CLI       string `json:"cli"`
	Name      string `json:"name"`
	Installed bool   `json:"installed"`
	Path      string `json:"path,omitempty"`
	Version   string `json:"version,omitempty"`
	// Latest is set by Check, or CheckError says why it could not be.
	Latest     string `json:"latest,omitempty"`
	CheckError string `json:"check_error,omitempty"`
	// Install is the command that installs a CLI which is not installed.
	Install string `json:"install,omitempty"`
}

// ListParams selects what List shows. All adds the CLIs that are not installed, with
// their install commands. Check looks up the newest version, which needs the network.
// Env is the environment in which each CLI is asked for its version; empty means
// engine.AgentEnv().
type ListParams struct {
	All   bool
	Check bool
	Env   []string
}

// List shows the installed CLIs. Without Check it asks the CLIs only for their version
// and uses no network.
func List(ctx context.Context, p ListParams) ([]Info, error) {
	env := probeEnv(p.Env)
	drivers := engine.All()
	infos := make([]Info, len(drivers))
	var wg sync.WaitGroup
	for i, d := range drivers {
		infos[i] = Info{CLI: d.ID(), Name: d.DisplayName()}
		found, err := engine.Detect(d, engine.DetectParams{Env: env})
		if err == nil {
			infos[i].Installed, infos[i].Path, infos[i].Version = true, found.Path, found.Version
		} else if script, ok := scriptFor(d); ok {
			infos[i].Install = script.Interpreter + " " + script.URL + " (downloaded, sha256 recorded)"
		} else if installer, ok := d.(engine.Installer); ok {
			infos[i].Install = strings.Join(installer.InstallCommand(), " ")
		}
		installer, ok := d.(engine.Installer)
		if p.Check && infos[i].Installed && ok {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if latest, err := installer.LatestVersion(ctx); err != nil {
					infos[i].CheckError = err.Error()
				} else {
					infos[i].Latest = latest
				}
			}()
		}
	}
	wg.Wait()
	if p.All {
		return infos, nil
	}
	installed := infos[:0]
	for _, info := range infos {
		if info.Installed {
			installed = append(installed, info)
		}
	}
	return installed, nil
}

// Action is a command that Install or Upgrade ran, or with DryRun would have. For a
// downloaded installer script, URL and SHA256 say what was fetched and hashed, and
// Command is the interpreter running the temporary copy of it. That temporary file is
// removed when the call returns, so Command is for display and is not runnable later.
type Action struct {
	CLI     string   `json:"cli"`
	Command []string `json:"command"`
	URL     string   `json:"url,omitempty"`
	SHA256  string   `json:"sha256,omitempty"`
	DryRun  bool     `json:"dry_run,omitempty"`
	Error   string   `json:"error,omitempty"`
}

// RunParams says what to run and where its output goes. Name is empty only for Upgrade,
// which then upgrades every installed CLI. Planned is called with each command before
// it runs, so the caller can show it. Env is the environment the command runs with;
// empty means engine.AgentEnv(), so a host's service credentials are not handed to an
// installer.
type RunParams struct {
	Name    string
	DryRun  bool
	Out     io.Writer
	Err     io.Writer
	Env     []string
	Planned func(Action)
}

// Install installs a CLI that is not installed yet. Installs of the same CLI in
// different processes are serialized: the second rechecks under the lock and reports
// ErrInstalled rather than installing it twice.
func Install(ctx context.Context, p RunParams) (Action, error) {
	driver, installer, err := installable(p.Name)
	if err != nil {
		return Action{}, err
	}
	env := probeEnv(p.Env)
	installed := func() (engine.Detection, bool) {
		found, err := engine.Detect(driver, engine.DetectParams{Env: env})
		return found, err == nil
	}
	if found, ok := installed(); ok {
		return Action{}, alreadyInstalled(driver.ID(), found.Path)
	}
	unlock, err := lock(ctx, driver.ID())
	if err != nil {
		return Action{}, err
	}
	defer unlock()
	// Another process may have installed it while this one waited for the lock.
	if found, ok := installed(); ok {
		return Action{}, alreadyInstalled(driver.ID(), found.Path)
	}
	if script, ok := scriptFor(driver); ok {
		return runScript(ctx, driver.ID(), script, p, env)
	}
	return run(ctx, driver.ID(), installer.InstallCommand(), p, env)
}

func alreadyInstalled(id, path string) error {
	return fail(ErrInstalled, "%s is already installed (%s); upgrade it with cli upgrade %s", id, path, id)
}

// Upgrade upgrades one installed CLI, or all of them. A running session keeps the old
// version until its next turn. With all of them, one failing does not stop the others;
// each Action says how it went, and the error joins the failures.
func Upgrade(ctx context.Context, p RunParams) ([]Action, error) {
	if p.Name != "" {
		driver, installer, err := installable(p.Name)
		if err != nil {
			return nil, err
		}
		action, err := upgrade(ctx, driver, installer, p)
		return []Action{action}, err
	}
	var actions []Action
	var failures []error
	for _, driver := range engine.All() {
		installer, ok := driver.(engine.Installer)
		if !ok {
			continue
		}
		action, err := upgrade(ctx, driver, installer, p)
		if errors.Is(err, ErrNotInstalled) || errors.Is(err, errBundledCLI) {
			continue
		}
		actions = append(actions, action)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", driver.ID(), err))
		}
	}
	return actions, errors.Join(failures...)
}

var errBundledCLI = errors.New("codex is managed by its desktop app; update the app to upgrade it")

// upgrade runs one CLI's upgrade under its install lock. A CLI with no upgrade command
// but a downloaded installer script is upgraded by running that script again.
func upgrade(ctx context.Context, driver engine.Driver, installer engine.Installer, p RunParams) (Action, error) {
	env := probeEnv(p.Env)
	if _, err := engine.Detect(driver, engine.DetectParams{Env: env}); err != nil {
		return Action{}, fail(ErrNotInstalled, "%s is not installed; install it with cli install %s", driver.ID(), driver.ID())
	}
	unlock, err := lock(ctx, driver.ID())
	if err != nil {
		return Action{}, err
	}
	defer unlock()
	// The lock may have waited for another process that removed the CLI.
	found, err := engine.Detect(driver, engine.DetectParams{Env: env})
	if err != nil {
		return Action{}, fail(ErrNotInstalled, "%s is not installed; install it with cli install %s", driver.ID(), driver.ID())
	}
	if driver.ID() == "codex" && strings.Contains(found.Path, ".app/Contents/Resources/") {
		// npm would install a second CLI instead of updating this binary.
		return Action{}, kindError{errBundledCLI, ErrUnsupported}
	}
	command, err := installer.UpgradeCommand()
	if err != nil {
		// The CLI was detected, but its binary could not be resolved again. Report that
		// rather than falling back to the installer script, which would reinstall it.
		return Action{}, fail(ErrNotInstalled, "%s is not installed any more: %v", driver.ID(), err)
	}
	if len(command) > 0 {
		return run(ctx, driver.ID(), command, p, env)
	}
	if script, ok := scriptFor(driver); ok {
		return runScript(ctx, driver.ID(), script, p, env)
	}
	return Action{}, fail(ErrUnsupported, "%s has no upgrade command", driver.ID())
}

// scriptFor is the driver's installer script for this OS, when it has one.
func scriptFor(driver engine.Driver) (engine.InstallScript, bool) {
	scripted, ok := driver.(engine.ScriptInstaller)
	if !ok {
		return engine.InstallScript{}, false
	}
	return scripted.InstallScript(runtime.GOOS)
}

func installable(name string) (engine.Driver, engine.Installer, error) {
	driver, err := engine.Lookup(name)
	if err != nil {
		return nil, nil, err
	}
	installer, ok := driver.(engine.Installer)
	if !ok {
		return nil, nil, fail(ErrUnsupported, "%s does not support install or upgrade", driver.ID())
	}
	return driver, installer, nil
}

// run starts the command with its output on p.Out and p.Err. A dry run only reports it,
// even when the command could not run here yet.
func run(ctx context.Context, id string, argv []string, p RunParams, env []string) (Action, error) {
	action := Action{CLI: id, Command: argv, DryRun: p.DryRun}
	if len(argv) == 0 {
		err := fail(ErrUnsupported, "%s has no install command for this system", id)
		action.Error = err.Error()
		return action, err
	}
	if p.DryRun {
		if p.Planned != nil {
			p.Planned(action)
		}
		return action, nil
	}
	if _, err := exec.LookPath(argv[0]); err != nil {
		if argv[0] == "npm" {
			err = fail(ErrNoNode, "installing %s needs Node.js with npm; oneagent does not install it for you", id)
		}
		action.Error = err.Error()
		return action, err
	}
	if p.Planned != nil {
		p.Planned(action)
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = p.Out, p.Err
	if err := cmd.Run(); err != nil {
		action.Error = err.Error()
		return action, fmt.Errorf("%s: %w", strings.Join(argv, " "), err)
	}
	return action, nil
}

// The bounds on a downloaded installer script.
const (
	scriptLimit  = 1 << 20
	downloadWait = 2 * time.Minute
)

// runScript downloads an installer script, hashes it, and runs its temporary copy with
// the script's fixed interpreter. The network content never goes through a shell's
// standard input. A dry run still downloads, so the URL and SHA-256 it reports are the
// ones that would run.
func runScript(ctx context.Context, id string, script engine.InstallScript, p RunParams, env []string) (Action, error) {
	action := Action{CLI: id, URL: script.URL, DryRun: p.DryRun}
	data, err := download(ctx, script.URL)
	if err != nil {
		action.Error = err.Error()
		return action, err
	}
	sum := sha256.Sum256(data)
	action.SHA256 = hex.EncodeToString(sum[:])
	path, cleanup, err := scriptFile(id, script.URL, data)
	if err != nil {
		action.Error = err.Error()
		return action, err
	}
	defer cleanup()
	interpreter, args, err := scriptRunner(script.Interpreter, path)
	if err != nil {
		action.Error = fmt.Sprintf("installing %s: %v", id, err)
		return action, errors.New(action.Error)
	}
	action.Command = append([]string{interpreter}, args...)
	if p.Planned != nil {
		p.Planned(action)
	}
	if p.DryRun {
		return action, nil
	}
	cmd := exec.CommandContext(ctx, interpreter, args...)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = p.Out, p.Err
	if err := cmd.Run(); err != nil {
		action.Error = err.Error()
		return action, fmt.Errorf("%s %s: %w", interpreter, script.URL, err)
	}
	return action, nil
}

// scriptRunner finds the interpreter and the arguments that run path with it.
// PowerShell 7 (pwsh) is not on Windows by default, so fall back to Windows
// PowerShell. -File keeps the script path from being parsed as a command, and
// -NoProfile keeps a user's profile out of the installer.
func scriptRunner(interpreter, path string) (string, []string, error) {
	if interpreter != "pwsh" {
		bin, err := exec.LookPath(interpreter)
		if err != nil {
			return "", nil, fmt.Errorf("needs %s on PATH", interpreter)
		}
		return bin, []string{path}, nil
	}
	bin, err := exec.LookPath("pwsh")
	if err != nil {
		if bin, err = exec.LookPath("powershell"); err != nil {
			return "", nil, errors.New("needs PowerShell (pwsh or powershell) on PATH")
		}
	}
	return bin, []string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-File", path}, nil
}

// downloadClient fetches installer scripts. It follows redirects only to https, since
// an installer script is code that will run.
var downloadClient = &http.Client{CheckRedirect: httpsRedirect}

// httpsRedirect rejects a redirect that leaves https.
func httpsRedirect(req *http.Request, via []*http.Request) error {
	if req.URL.Scheme != "https" {
		return fmt.Errorf("refusing to follow a redirect to %s", req.URL)
	}
	if len(via) >= 10 {
		return errors.New("too many redirects")
	}
	return nil
}

// download reads an installer script into memory, bounded in both time and size. The
// URL must be https: the script is executed after it is written to disk.
func download(ctx context.Context, url string) ([]byte, error) {
	parsed, err := neturl.Parse(url)
	if err != nil || parsed.Scheme != "https" {
		return nil, fmt.Errorf("download %s: an installer script must come over https", url)
	}
	ctx, cancel := context.WithTimeout(ctx, downloadWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := downloadClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: %s", url, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, scriptLimit+1))
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", url, err)
	}
	if len(data) > scriptLimit {
		return nil, fmt.Errorf("download %s: script is larger than %d bytes", url, scriptLimit)
	}
	return data, nil
}

// scriptFile writes data to a private temporary file. The suffix follows the URL so a
// .ps1 script is recognizable, and PowerShell still runs a file given explicitly.
func scriptFile(id, url string, data []byte) (string, func(), error) {
	suffix := filepath.Ext(url)
	if suffix != ".ps1" {
		suffix = ".sh"
	}
	f, err := os.CreateTemp("", "oneagent-"+id+"-install-*"+suffix)
	if err != nil {
		return "", func() {}, err
	}
	name := f.Name()
	cleanup := func() { _ = os.Remove(name) }
	if _, err = f.Write(data); err != nil {
		f.Close()
		cleanup()
		return "", func() {}, err
	}
	if err = f.Close(); err != nil {
		cleanup()
		return "", func() {}, err
	}
	return name, cleanup, nil
}

// UsageParams names a CLI, or all the installed ones when Name is empty.
type UsageParams struct {
	Name string
}

// UsageReport is one CLI's quota. A CLI that cannot report it has Supported false.
type UsageReport struct {
	CLI       string        `json:"cli"`
	Supported bool          `json:"supported"`
	Usage     *engine.Usage `json:"usage,omitempty"`
	Error     string        `json:"error,omitempty"`
}

// Usage asks the CLIs for their quota. One failing does not affect the others: its
// report carries the error.
func Usage(ctx context.Context, p UsageParams) ([]UsageReport, error) {
	var drivers []engine.Driver
	if p.Name != "" {
		driver, err := engine.Lookup(p.Name)
		if err != nil {
			return nil, err
		}
		drivers = append(drivers, driver)
	} else {
		drivers = engine.All()
	}
	var reports []UsageReport
	for _, driver := range drivers {
		report := UsageReport{CLI: driver.ID()}
		reporter, ok := driver.(engine.UsageReporter)
		report.Supported = ok
		bin, err := engine.Binary(driver, "")
		switch {
		case !ok:
		case err != nil:
			report.Error = "not installed"
		default:
			if usage, err := reporter.Usage(ctx, bin, engine.AgentEnv()); err != nil {
				report.Error = err.Error()
			} else {
				report.Usage = &usage
			}
		}
		// Without a name, only what is installed is of interest.
		if p.Name == "" && err != nil {
			continue
		}
		reports = append(reports, report)
	}
	return reports, nil
}
