package source

import (
	"context"
	"errors"
	"fmt"

	"github.com/AllenXu93/oneAgent/engine"
)

// Attach opens a terminal window with the session's own CLI attached to its
// native session, so the user can take over the conversation interactively. It
// runs on the machine that owns the session, and refuses a session oneagent is
// still driving, so two writers cannot share one conversation.
func (s *Sessions) Attach(ctx context.Context, key string) error {
	r, _, ok := s.lookup(key)
	if !ok {
		return fmt.Errorf("未知 session %s", key)
	}
	if r.kind == routeRemote {
		return errors.New("attach 需要在拥有这个 session 的机器上运行")
	}

	var nativeID, binary, cwd string
	switch r.kind {
	case routeManaged:
		// The managed session holds the native ID the CLI reported and the binary
		// that ran it; a session that is still starting has neither yet.
		managed, err := s.manager.Get(ctx, r.managed)
		if err != nil {
			return err
		}
		if managed.NativeID == "" {
			return errors.New("这个 session 还没有原生会话，暂时无法 attach")
		}
		nativeID, binary, cwd = managed.NativeID, managed.Binary, managed.CWD
	case routeLocal:
		nativeID, binary, cwd = r.native, "", r.cwd
	default:
		return errors.New("这个 session 无法 attach")
	}

	// Attach is how a person takes over an idle conversation; a session oneagent
	// is still running must not get a second writer.
	if err := s.manager.NativeInUse(r.engine, nativeID); err != nil {
		return err
	}

	driver, err := engine.Lookup(r.engine)
	if err != nil {
		return err
	}
	attacher, ok := driver.(engine.Attacher)
	if !ok {
		return fmt.Errorf("%s 没有可交互的终端程序", r.engine)
	}
	binPath, err := engine.Binary(driver, binary)
	if err != nil {
		return err
	}
	argv, err := attacher.AttachArgs(ctx, binPath, nativeID)
	if err != nil {
		return err
	}
	return engine.OpenInTerminal(cwd, binPath, argv)
}
