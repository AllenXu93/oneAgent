//go:build darwin || linux

// Package daemonentry handles the self-executed daemon child for standalone binaries.
package daemonentry

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/daemon"
	"github.com/AllenXu93/oneAgent/store"
)

func ServeIfRequested(open func(context.Context, string) (store.Store, error)) {
	if len(os.Args) < 2 || os.Args[1] != daemon.DaemonArg {
		return
	}
	fs := flag.NewFlagSet(daemon.DaemonArg, flag.ExitOnError)
	root := fs.String("state-dir", "", "")
	path := fs.String("config", "", "")
	_ = fs.Parse(os.Args[2:])
	cfg, err := config.Load(*path)
	if err == nil {
		opts := daemon.Options{Config: cfg, ConfigPath: *path, StateDir: *root, Log: os.Stderr}
		if open != nil && cfg.Database.URL != "" {
			opts.Open = func(ctx context.Context) (store.Sink, error) { return open(ctx, cfg.Database.URL) }
		} else {
			opts.Config.Remote.AcceptCommands = false
		}
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
		err = daemon.RunChild(ctx, opts)
		stop()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}
