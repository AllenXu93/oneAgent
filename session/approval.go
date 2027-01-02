//go:build darwin || linux

package session

import (
	"context"
	"path/filepath"

	"github.com/AllenXu93/oneAgent/engine"
)

func (s Session) nativePermissions() bool {
	return !s.ManagedDefaults && s.ResumedFrom != "" && s.NativeID == s.ResumedFrom
}

// ApprovalMode reports the policy requested by oneAgent, never a guess at
// the native CLI's effective sandbox or the permissions of child processes.
func (s Session) ApprovalMode() string {
	switch {
	case s.NoTools:
		return "no-tools"
	case s.Interactive:
		return "interactive"
	case s.UnsafeBypass:
		return "bypass"
	case s.nativePermissions() && (s.Engine == "codex" || s.Engine == "claude" || s.Engine == "agy" || s.Engine == "grok"):
		return "native"
	default:
		return "default"
	}
}

// SetApproval is for explicit local CLI choices. Remote protocols only
// expose the interactive opt-in and cannot request bypass.
func (s *SessionSettings) SetApproval(id, mode string) error {
	switch mode {
	case "default", "interactive":
	case "no-tools":
		if !engine.CapabilitiesOf(id).NoTools {
			return fail(ErrInvalid, "%s cannot disable tools", id)
		}
	case "bypass":
		switch id {
		case "claude", "codex", "agy", "grok":
		default:
			return fail(ErrInvalid, "%s does not support approval bypass", id)
		}
	default:
		return fail(ErrInvalid, "unsupported approval mode %q", mode)
	}
	s.Interactive, s.UnsafeBypass, s.NoTools = mode == "interactive", mode == "bypass", mode == "no-tools"
	return nil
}

// ResumeStopped continues the same conversation when Stop has permanently
// closed its worker. Read the policy from local state, never the send payload.
func (m *Manager) ResumeStopped(ctx context.Context, id string, p RunParams) (Session, error) {
	previous, err := readSession(m.root, id)
	if err != nil {
		return Session{}, err
	}
	if err := previous.restoreApproval(&p); err != nil {
		return Session{}, err
	}
	return m.Run(ctx, p)
}

func (s Session) restoreApproval(p *RunParams) error {
	if s.Status != StatusCancelled || s.Engine != p.Engine || s.NativeID == "" || s.NativeID != p.Resume || p.Fork || p.ForkAt != "" ||
		p.Workspace != "" || p.CreateWorkspace != "" || p.Worktree != "" || p.CWD == "" || s.CWD != p.CWD {
		return fail(ErrInvalid, "cannot resume stopped session with a different target")
	}
	p.Settings.ManagedDefaults = !s.nativePermissions()
	p.Settings.NoTools = s.NoTools
	p.Settings.Interactive = s.Interactive && !s.NoTools
	p.Settings.UnsafeBypass = s.UnsafeBypass && !s.Interactive && !s.NoTools
	if p.Settings.UnsafeBypass {
		if !filepath.IsAbs(s.Binary) {
			return fail(ErrInvalid, "cannot restore local approval without the original CLI path")
		}
		// Do not transfer an explicit local grant to another executable.
		p.Bin = s.Binary
	}
	return nil
}
