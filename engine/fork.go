package engine

import "fmt"

// ForkTarget identifies a boundary independently of the machine executing it.
// Native also serves legacy clients and CLI turn selectors.
type ForkTarget struct {
	Kind string `json:"kind"`
	ID   string `json:"id,omitempty"`
}

const (
	ForkEnd    = "end"
	ForkBefore = "before"
	ForkAfter  = "after"
	ForkNative = "native"
)

func (t ForkTarget) Valid() bool {
	switch t.Kind {
	case ForkEnd:
		return t.ID == ""
	case ForkBefore, ForkAfter, ForkNative:
		return t.ID != ""
	}
	return false
}

// ForkMessage describes a displayed or source-verified transcript boundary.
type ForkMessage struct {
	Role, MessageID, NativeID, PreviousNative string
	// PreviousReply is the durable ID of the last assistant reply before this
	// message. A driver without native forks, such as Agy, copies the transcript
	// through that reply when the user branches at a prompt.
	PreviousReply    string
	Final, Completed bool
}

type ForkPlan struct {
	NativeAt      string
	CopyThrough   string
	CompletedOnly bool
	Fresh         bool
}

// ForkPlanner lets a driver extend the native fork capabilities with its own
// checkpoint rules. The host owns history, attachments and worker lifecycle.
type ForkPlanner interface {
	PlanFork(ForkTarget, ForkLookup) (ForkPlan, error)
}
type ForkLookup func() (ForkMessage, error)

func PlanFork(driver Driver, t ForkTarget, lookup ForkLookup) (ForkPlan, error) {
	if !t.Valid() {
		return ForkPlan{}, fmt.Errorf("invalid fork target %q", t.Kind)
	}
	return planFork(driver, t, lookup)
}

func planFork(driver Driver, t ForkTarget, lookup ForkLookup) (ForkPlan, error) {
	if p, ok := driver.(ForkPlanner); ok {
		return p.PlanFork(t, lookup)
	}
	return nativeFork(driver.Capabilities(), t, lookup)
}
func nativeFork(c Capabilities, t ForkTarget, lookup ForkLookup) (ForkPlan, error) {
	var m ForkMessage
	if c.ForkAt && (t.Kind == ForkBefore || t.Kind == ForkAfter) {
		var err error
		m, err = lookup()
		if err != nil {
			return ForkPlan{}, err
		}
	}
	if c.Fork {
		switch t.Kind {
		case ForkEnd:
			return ForkPlan{}, nil
		case ForkNative:
			if c.ForkAt {
				return ForkPlan{NativeAt: t.ID}, nil
			}
		case ForkBefore:
			if c.ForkAt && m.Role == TypeUser {
				return ForkPlan{NativeAt: m.PreviousNative, Fresh: m.PreviousNative == ""}, nil
			}
		case ForkAfter:
			if c.ForkAt && m.Role == TypeAssistant && m.NativeID != "" {
				return ForkPlan{NativeAt: m.NativeID}, nil
			}
		}
	}
	return ForkPlan{}, fmt.Errorf("%w: unsupported fork boundary", ErrUnsupported)
}

type ForkAction struct {
	Target        ForkTarget `json:"target"`
	Copy          bool       `json:"copy,omitempty"`
	Fresh         bool       `json:"fresh,omitempty"`
	CompletedOnly bool       `json:"completed_only,omitempty"`
}

// MessageFork selects the action available on one user or assistant message.
func MessageFork(d Driver, m ForkMessage) (ForkAction, bool) {
	kind := ForkAfter
	if m.Role == TypeUser {
		kind = ForkBefore
	}
	target := ForkTarget{Kind: kind, ID: m.MessageID}
	// Older summaries can carry just the native checkpoint. Check the same
	// driver policy before using that checkpoint as a compatibility target.
	plan, err := planFork(d, target, func() (ForkMessage, error) { return m, nil })
	if err != nil {
		if kind == ForkBefore && d.Capabilities().Fork && !d.Capabilities().ForkAt {
			return ForkAction{Target: ForkTarget{Kind: ForkEnd}}, true
		}
		return ForkAction{}, false
	}
	if target.ID == "" {
		if plan.CopyThrough != "" {
			return ForkAction{}, false
		}
		target = ForkTarget{Kind: ForkNative, ID: plan.NativeAt}
	}
	return ForkAction{Target: target, Copy: plan.CopyThrough != "", Fresh: plan.Fresh && m.MessageID == "", CompletedOnly: plan.CompletedOnly}, true
}
