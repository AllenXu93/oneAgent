package source

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/daemonclient"
)

type AttachCommand struct {
	Dir  string
	Args []string
}

// Attach opens a terminal window with the session's own CLI attached to its
// native session, so the user can take over the conversation interactively. The
// daemon supplies the native session and refuses one it is still driving; the
// window only starts the terminal.
func (s *Sessions) Attach(ctx context.Context, key string) error {
	cmd, err := s.AttachCommand(ctx, key)
	if err != nil {
		return err
	}
	return engine.OpenInTerminal(cmd.Dir, cmd.Args[0], cmd.Args[1:])
}

func (s *Sessions) AttachCommand(ctx context.Context, key string) (AttachCommand, error) {
	if route, ok := s.route(key); ok && route.kind == routeRemote {
		bin, err := os.Executable()
		if err != nil {
			return AttachCommand{}, err
		}
		return AttachCommand{Dir: filepath.Dir(bin), Args: []string{bin, daemonclient.TerminalArg, key}}, nil
	}
	info, err := s.conversations.AttachInfo(ctx, key)
	if err != nil {
		return AttachCommand{}, err
	}
	driver, err := engine.Lookup(info.Engine)
	if err != nil {
		return AttachCommand{}, err
	}
	attacher, ok := driver.(engine.Attacher)
	if !ok {
		return AttachCommand{}, fmt.Errorf("%s 没有可交互的终端程序", info.Engine)
	}
	binPath, err := engine.Binary(driver, info.Binary)
	if err != nil {
		return AttachCommand{}, err
	}
	argv, err := attacher.AttachArgs(ctx, binPath, info.NativeID)
	if err != nil {
		return AttachCommand{}, err
	}
	return AttachCommand{Dir: info.CWD, Args: append([]string{binPath}, argv...)}, nil
}
