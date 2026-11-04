// Command oneagent manages agent CLI sessions through one set of commands.
package main

import (
	"os"

	"oneagent/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr))
}
