// Command oneagent manages agent CLI sessions through one set of commands.
package main

import (
	"context"
	"os"

	"github.com/AllenXu93/oneAgent/cli"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/postgres"
)

func main() {
	cli.OpenStore = func(ctx context.Context, url string) (store.Store, error) {
		return postgres.Open(ctx, url)
	}
	os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr))
}
