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
func cliCommand(args []string, opts *options, stdout io.Writer) error {
	if len(args) == 0 {
		return flag.ErrHelp
	}
	name, rest := args[0], args[1:]
	switch name {
	case "models":
		return modelsCommand(rest, opts, stdout)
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
	fmt.Fprintf(stdout, "来源: %s", list.Source)
	if list.Default != "" {
		fmt.Fprintf(stdout, "  默认: %s", list.Default)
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
