// Command oneagent manages agent CLI sessions through one set of commands.
package main

import (
	"context"
	"os"

	"github.com/AllenXu93/oneAgent/app/cli"
	"github.com/AllenXu93/oneAgent/internal/daemonentry"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/postgres"
)

func main() {
	// A worker is this program started again by a manager; it exits from here.
	session.ServeWorkerIfRequested()
	cli.OpenStore = func(ctx context.Context, url string) (store.Store, error) {
		return postgres.Open(ctx, url)
	}
	daemonentry.ServeIfRequested(cli.OpenStore)
	os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr))
}
