//go:build darwin || linux

package session

import "github.com/AllenXu93/oneAgent/engine"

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
	case s.ResumedFrom != "" && s.NativeID == s.ResumedFrom && (s.Engine == "codex" || s.Engine == "claude"):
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
