//go:build darwin || linux

package session

import (
	"context"
	"path/filepath"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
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

// SetApproval validates choices for CLI and UI settings. Remote callers
// must first restrict the change to the remote subset.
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

func (s Session) checkApprovalChange() error {
	if s.Status == StatusCancelled {
		return fail(ErrStopped, "会话已停止，继续对话后才能修改权限")
	}
	if s.Active != nil || len(s.Queue) != 0 || s.Status == StatusInProgress || s.Status == StatusHeld {
		return engine.ErrSessionBusy
	}
	return nil
}

// ChangeApproval tests the expected policy and writes the new one under
// the same metadata lock. This never starts a worker or sends a message.
func (m *Manager) ChangeApproval(p store.ApprovalChange) (string, error) {
	if p.Mode == "" || p.ManagedID == "" {
		return "", fail(ErrInvalid, "缺少会话或权限")
	}
	s, err := update(m.root, p.ManagedID, func(s *Session) error {
		if err := s.checkApprovalChange(); err != nil {
			return err
		}
		if s.ApprovalMode() != p.Expected {
			return fail(ErrInvalid, "权限已变更，请刷新后重试")
		}
		return s.SessionSettings.SetApproval(s.Engine, p.Mode)
	})
	if err != nil {
		return "", err
	}
	return s.ApprovalMode(), nil
}

// ApprovalOptions reports driver-supported choices only when the next
// turn has not yet been scheduled. Probe a copy, never the session.
func (s Session) approvalOptions() []string {
	if s.checkApprovalChange() != nil {
		return nil
	}
	var modes []string
	for _, mode := range []string{"default", "interactive", "no-tools", "bypass"} {
		if s.SessionSettings.SetApproval(s.Engine, mode) == nil {
			modes = append(modes, mode)
		}
	}
	return modes
}
