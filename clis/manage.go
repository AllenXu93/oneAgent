package clis

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"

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

// Action is a command that Install or Upgrade ran, or with DryRun would have.
type Action struct {
	CLI     string   `json:"cli"`
	Command []string `json:"command"`
	DryRun  bool     `json:"dry_run,omitempty"`
	Error   string   `json:"error,omitempty"`
}

// RunParams says what to run and where its output goes. Name is empty only for Upgrade,
// which then upgrades every installed CLI. Planned is called with each command before
// it runs, so the caller can show it.
type RunParams struct {
	Name    string
	DryRun  bool
	Out     io.Writer
	Err     io.Writer
	Planned func(Action)
}

// Install installs a CLI that is not installed yet.
func Install(ctx context.Context, p RunParams) (Action, error) {
	driver, installer, err := installable(p.Name)
	if err != nil {
		return Action{}, err
	}
	if found, err := engine.Detect(driver, engine.DetectParams{}); err == nil {
		return Action{}, fail(ErrInstalled, "%s is already installed (%s); upgrade it with cli upgrade %s", driver.ID(), found.Path, driver.ID())
	}
	return run(ctx, driver.ID(), installer.InstallCommand(), p)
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
		if _, err = engine.Detect(driver, engine.DetectParams{}); err != nil {
			return nil, fail(ErrNotInstalled, "%s is not installed; install it with cli install %s", driver.ID(), driver.ID())
		}
		action, err := run(ctx, driver.ID(), installer.UpgradeCommand(), p)
		return []Action{action}, err
	}
	var actions []Action
	var failures []error
	for _, driver := range engine.All() {
		installer, ok := driver.(engine.Installer)
		if !ok {
			continue
		}
		if _, err := engine.Detect(driver, engine.DetectParams{}); err != nil {
			continue
		}
		action, err := run(ctx, driver.ID(), installer.UpgradeCommand(), p)
		actions = append(actions, action)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", driver.ID(), err))
		}
	}
	return actions, errors.Join(failures...)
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
func run(ctx context.Context, id string, argv []string, p RunParams) (Action, error) {
	action := Action{CLI: id, Command: argv, DryRun: p.DryRun}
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
	cmd.Stdout, cmd.Stderr = p.Out, p.Err
	if err := cmd.Run(); err != nil {
		action.Error = err.Error()
		return action, fmt.Errorf("%s: %w", strings.Join(argv, " "), err)
	}
	return action, nil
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
