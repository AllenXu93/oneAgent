//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/gateway"
	"github.com/AllenXu93/oneAgent/internal/gatewaytoken"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/coordinator"
)

// gatewayTokens copies every scope into the gateway's token map. A dropped
// scope silently turns a working device token into a read-only one.
func gatewayTokens(cfg config.Config) map[string]gateway.Token {
	tokens := make(map[string]gateway.Token, len(cfg.Gateway.Tokens))
	for name, token := range cfg.Gateway.Tokens {
		tokens[name] = gateway.Token{
			AssistantOwner: token.AssistantOwner,
			Secret:         token.Secret, Control: token.Control, HandoffOnly: token.HandoffOnly, Ingest: token.Ingest, Machine: token.Machine,
		}
	}
	return tokens
}

// serveCommand starts the HTTP gateway a phone or another device talks to. It
// reads the shared database, so every machine's daemon keeps uploading as
// usual. The gateway never runs an agent itself.
func serveCommand(opts *options) *cobra.Command {
	var listen string
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "serve the mobile gateway API",
		Long: "serve the mobile gateway API\n\n" +
			"A phone reads sessions and sends messages through this HTTP server instead of\n" +
			"holding database credentials. Mode tailnet binds to a Tailscale address, where\n" +
			"the network already encrypts the connection; mode public needs TLS here or\n" +
			"behind a reverse proxy. Both modes serve the same API, and the binary also\n" +
			"serves the phone client at /app/ when it was built from app/web/.\n\n" +
			"Tokens live under [gateway.tokens]; only a token with control = true can\n" +
			"change state. Machines accepting commands still need accept_commands = true.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(opts.config)
			if err != nil {
				return err
			}
			if listen != "" {
				cfg.Gateway.Listen = listen
			}
			if err = cfg.CheckGateway(); err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
			defer stop()
			var db store.Store
			switch {
			case cfg.Database.URL != "":
				if OpenStore == nil {
					return errors.New("this program is not connected to the shared database")
				}
				db, err = OpenStore(ctx, cfg.Database.URL)
			case cfg.Gateway.HandoffDirectory != "":
				dir := opts.state
				if dir == "" {
					home, e := os.UserHomeDir()
					if e != nil {
						return e
					}
					dir = filepath.Join(home, ".local", "state", "oneagent")
				}
				db, err = coordinator.Open(ctx, filepath.Join(dir, "gateway"))
			default:
				return errors.New("serve needs [database] url or [gateway] handoff_directory")
			}
			if err != nil {
				return err
			}
			defer db.Close()

			tokens := gatewayTokens(cfg)
			var docs handoff.Documents
			if cfg.Gateway.HandoffDirectory != "" {
				docs, err = handoff.OpenDirectory(cfg.Gateway.HandoffDirectory)
				if err != nil {
					return err
				}
			}
			handler, err := gateway.New(gateway.Options{Handoffs: docs,
				AssistantSocket: cfg.Gateway.AssistantSocket,
				Store:           db,
				SharedStreams:   true,
				Mode:            gateway.Mode(cfg.Gateway.Mode),
				Tokens:          tokens,
				AllowMachines:   cfg.Gateway.AllowMachines,
				Log:             cmd.ErrOrStderr(),
			})
			if err != nil {
				return err
			}

			workerCtx, cancelWorkers := context.WithCancel(ctx)
			var workers sync.WaitGroup
			workers.Go(func() { handler.RunSchedules(workerCtx) })
			workers.Go(func() { handler.RunStreams(workerCtx) })
			defer func() { cancelWorkers(); workers.Wait() }()

			if cfg.Gateway.ExpoPush {
				pushCtx, cancelPush := context.WithCancel(ctx)
				var push sync.WaitGroup
				push.Go(func() { handler.RunExpoPush(pushCtx, os.Getenv("ONEAGENT_EXPO_ACCESS_TOKEN")) })
				defer func() { cancelPush(); push.Wait() }()
			}

			server := &http.Server{
				Addr:              cfg.Gateway.Listen,
				Handler:           handler,
				ReadHeaderTimeout: 5 * time.Second,
			}
			done := make(chan error, 1)
			go func() {
				fmt.Fprintf(cmd.ErrOrStderr(), "oneagent gateway: mode=%s listen=%s tokens=%d\n",
					cfg.Gateway.Mode, cfg.Gateway.Listen, len(tokens))
				if cfg.Gateway.TLSCert != "" && cfg.Gateway.TLSKey != "" {
					done <- server.ListenAndServeTLS(cfg.Gateway.TLSCert, cfg.Gateway.TLSKey)
					return
				}
				done <- server.ListenAndServe()
			}()

			select {
			case <-ctx.Done():
				shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				return server.Shutdown(shutdown)
			case err = <-done:
				if errors.Is(err, http.ErrServerClosed) {
					return nil
				}
				return err
			}
		},
	}
	cmd.AddCommand(&cobra.Command{
		Use: "token", Short: "generate one random device secret for [gateway.tokens]",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintln(cmd.OutOrStdout(), gatewaytoken.Generate())
			return err
		},
	})
	cmd.Flags().StringVar(&listen, "listen", "", "address to listen on (overrides [gateway].listen)")
	return cmd
}
