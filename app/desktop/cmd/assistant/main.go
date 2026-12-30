// Command assistant supervises the packaged agent-bot module. launchd starts
// this independently of the graphical app and the ordinary oneAgent daemon.
package main

import (
	"context"
	"errors"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/localassistant"
	"github.com/AllenXu93/oneAgent/config"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil && ctx.Err() == nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	entry := filepath.Join(filepath.Dir(exe), "../assistant/src/main.mjs")
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	cfg, err := config.Load("")
	if err != nil || !cfg.RemoteEnabled() || cfg.Remote.Token == "" {
		return errors.New("请配置 oneAgent 远程模式")
	}
	r := cfg.Remote.GatewayRoute
	loc := localassistant.Paths(home, r)
	if err := os.MkdirAll(loc.Dir, 0700); err != nil {
		return err
	}
	node, err := exec.LookPath("node")
	if err != nil {
		return errors.New("需要 Node.js 22.19+")
	}
	childCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(childCtx, node, entry)
	cmd.Dir = loc.Dir
	// Only the module can read the credential on stdin. Keep secrets out of
	// launchd, process arguments, inherited environment and the app bundle.
	cmd.Stdin = strings.NewReader(r.Token)
	cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "ONEAGENT_URL=" + r.URL,
		"BOT_OWNER=" + localassistant.Owner, "BOT_ASSISTANT_SOCKET=" + loc.Socket, "BOT_CONTROL=0"}
	if r.CA != "" {
		cmd.Env = append(cmd.Env, "NODE_EXTRA_CA_CERTS="+r.CA)
	}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-ticker.C:
			next, err := config.Load("")
			if err != nil || !next.RemoteEnabled() || next.Remote.GatewayRoute != r {
				cancel()
				<-done
				return nil
			}
		}
	}
}
