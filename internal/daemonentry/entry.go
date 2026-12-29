//go:build darwin || linux

// Package daemonentry handles the self-executed daemon child for standalone binaries.
package daemonentry

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/daemon"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/httpsink"
)

// Options builds the daemon options from a config. [upload] sends what it collects to
// a gateway; [database] opens the shared database directly. Upload wins when both are
// set, since it needs no database credentials. open is the host's database opener.
//
// A daemon that has neither backend cannot queue the commands it would receive, so it
// does not accept them. That matters for a daemon a window starts for itself: it is a
// full daemon, not a read-only one, and must sync like the one a service starts.
func Options(cfg config.Config, configPath, stateDir string, log io.Writer, open func(context.Context, string) (store.Store, error)) (daemon.Options, error) {
	opts := daemon.Options{Config: cfg, ConfigPath: configPath, StateDir: stateDir, Log: log}
	if cfg.Upload.URL != "" {
		sink, err := httpsink.Open(httpsink.Options{
			URL: cfg.Upload.URL, Token: cfg.Upload.Token, CA: cfg.Upload.CA, Machine: cfg.Machine,
			RequireTLS: cfg.Upload.RequireTLS, DisableCompression: cfg.Upload.DisableCompression,
		})
		if err != nil {
			return opts, err
		}
		opts.Open = func(context.Context) (store.Sink, error) { return sink, nil }
		return opts, nil
	}
	if cfg.Database.URL != "" {
		if open == nil {
			return opts, errors.New("this program is not connected to the shared database")
		}
		opts.Open = func(ctx context.Context) (store.Sink, error) { return open(ctx, cfg.Database.URL) }
		return opts, nil
	}
	opts.Config.Remote.AcceptCommands = false
	return opts, nil
}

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
		var opts daemon.Options
		opts, err = Options(cfg, *path, *root, os.Stderr, open)
		if err == nil {
			ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
			err = daemon.RunChild(ctx, opts)
			stop()
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}
