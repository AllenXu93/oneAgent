package source

import (
	"context"
	"fmt"

	"github.com/AllenXu93/oneAgent/engine"
)

// Attach opens a terminal window with the session's own CLI attached to its
// native session, so the user can take over the conversation interactively. The
// daemon supplies the native session and refuses one it is still driving; the
// window only starts the terminal.
func (s *Sessions) Attach(ctx context.Context, key string) error {
	info, err := s.conversations.AttachInfo(ctx, key)
	if err != nil {
		return err
	}
	driver, err := engine.Lookup(info.Engine)
	if err != nil {
		return err
	}
	attacher, ok := driver.(engine.Attacher)
	if !ok {
		return fmt.Errorf("%s 没有可交互的终端程序", info.Engine)
	}
	binPath, err := engine.Binary(driver, info.Binary)
	if err != nil {
		return err
	}
	argv, err := attacher.AttachArgs(ctx, binPath, info.NativeID)
	if err != nil {
		return err
	}
	return engine.OpenInTerminal(info.CWD, binPath, argv)
}
