//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/AllenXu93/oneAgent/clis"
)

// cliCommand runs the commands about the agent CLIs themselves.
func cliCommand(args []string, opts *options, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return flag.ErrHelp
	}
	name, rest := args[0], args[1:]
	switch name {
	case "list":
		return cliListCommand(rest, opts, stdout)
	case "install":
		return installCommand(rest, opts, stdout, stderr)
	case "upgrade":
		return upgradeCommand(rest, opts, stdout, stderr)
	case "models":
		return modelsCommand(rest, opts, stdout)
	case "usage":
		return usageCommand(rest, opts, stdout)
	}
	return fmt.Errorf("未知命令 cli %q；运行 oneagent help", name)
}

func modelsCommand(args []string, opts *options, stdout io.Writer) error {
	fs := newFlags("cli models", opts)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("用法: cli models NAME")
	}
	list, err := clis.Models(context.Background(), clis.ModelsParams{Name: fs.Arg(0)})
	if err != nil {
		return err
	}
	if opts.json {
		return output(list, opts, stdout)
	}
	fmt.Fprintf(stdout, "source: %s", list.Source)
	if list.Default != "" {
		fmt.Fprintf(stdout, "  default: %s", list.Default)
	}
	fmt.Fprintln(stdout)
	table := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "MODEL\tNAME\tEFFORTS\tIMAGES")
	for _, m := range list.Models {
		images := "no"
		if m.Images {
			images = "yes"
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", m.ID, m.Name, strings.Join(m.Efforts, ","), images)
	}
	return table.Flush()
}

func cliListCommand(args []string, opts *options, stdout io.Writer) error {
	fs := newFlags("cli list", opts)
	all := fs.Bool("all", false, "也列出没安装的，并显示安装命令")
	check := fs.Bool("check", false, "查最新版本（要访问网络）")
	remote := fs.Bool("remote", false, "查另一台机器的 daemon 上报的 CLI 和模型")
	machine := fs.String("machine", "", "机器名（配合 --remote）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("cli list 不接受位置参数")
	}
	if *remote || *machine != "" {
		if !*remote || *machine == "" {
			return errors.New("--remote 和 --machine 要一起用")
		}
		if *all || *check {
			return errors.New("--remote 不能和 --all、--check 一起用：对方只上报已安装的 CLI")
		}
		return listRemoteCLIs(*machine, opts, stdout)
	}
	infos, err := clis.List(context.Background(), clis.ListParams{All: *all, Check: *check})
	if err != nil {
		return err
	}
	if opts.json {
		return output(infos, opts, stdout)
	}
	table := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	header := "CLI\tVERSION\tPATH"
	if *check {
		header += "\tLATEST"
	}
	if *all {
		header += "\tINSTALL"
	}
	fmt.Fprintln(table, header)
	for _, info := range infos {
		version, path := info.Version, info.Path
		if !info.Installed {
			version, path = "not installed", "-"
		}
		row := info.CLI + "\t" + version + "\t" + path
		if *check {
			latest := info.Latest
			if info.CheckError != "" {
				latest = "?"
			}
			row += "\t" + latest
		}
		if *all {
			row += "\t" + strings.TrimPrefix(info.Install, "sh -c ")
		}
		fmt.Fprintln(table, row)
	}
	return table.Flush()
}

// runParams prints each command before it runs. With --json the command's own output
// goes to stderr, so stdout stays one JSON document.
func runParams(name string, dryRun bool, opts *options, stdout, stderr io.Writer) clis.RunParams {
	p := clis.RunParams{Name: name, DryRun: dryRun, Out: stdout, Err: stderr}
	if opts.json {
		p.Out = stderr
	}
	p.Planned = func(a clis.Action) {
		if !opts.json {
			fmt.Fprintln(stdout, "run:", strings.Join(a.Command, " "))
		}
	}
	return p
}

func installCommand(args []string, opts *options, stdout, stderr io.Writer) error {
	fs := newFlags("cli install", opts)
	dryRun := fs.Bool("dry-run", false, "只打印要执行的命令")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("用法: cli install [--dry-run] NAME")
	}
	action, err := clis.Install(context.Background(), runParams(fs.Arg(0), *dryRun, opts, stdout, stderr))
	if err != nil {
		return err
	}
	if opts.json {
		return output(action, opts, stdout)
	}
	return nil
}

func upgradeCommand(args []string, opts *options, stdout, stderr io.Writer) error {
	fs := newFlags("cli upgrade", opts)
	dryRun := fs.Bool("dry-run", false, "只打印要执行的命令")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		return errors.New("用法: cli upgrade [--dry-run] [NAME]")
	}
	name := ""
	if fs.NArg() == 1 {
		name = fs.Arg(0)
	}
	actions, err := clis.Upgrade(context.Background(), runParams(name, *dryRun, opts, stdout, stderr))
	if opts.json && actions != nil {
		if outErr := output(actions, opts, stdout); err == nil {
			err = outErr
		}
	}
	return err
}

func usageCommand(args []string, opts *options, stdout io.Writer) error {
	fs := newFlags("cli usage", opts)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		return errors.New("用法: cli usage [NAME]")
	}
	name := ""
	if fs.NArg() == 1 {
		name = fs.Arg(0)
	}
	reports, err := clis.Usage(context.Background(), clis.UsageParams{Name: name})
	if err != nil {
		return err
	}
	if opts.json {
		return output(reports, opts, stdout)
	}
	for _, r := range reports {
		switch {
		case !r.Supported:
			fmt.Fprintf(stdout, "%s: unsupported\n", r.CLI)
		case r.Error != "":
			fmt.Fprintf(stdout, "%s: failed: %s\n", r.CLI, r.Error)
		default:
			fmt.Fprintf(stdout, "%s: %s\n", r.CLI, r.Usage.Plan)
			for _, w := range r.Usage.Windows {
				resets := w.Resets
				if !w.ResetsAt.IsZero() {
					resets = w.ResetsAt.Local().Format("01-02 15:04")
				}
				fmt.Fprintf(stdout, "  %s: %.0f%% used, resets %s\n", w.Name, w.UsedPercent, resets)
			}
		}
	}
	return nil
}
