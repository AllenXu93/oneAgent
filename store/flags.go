package store

import "context"

// SessionFlag retains an explicit off value so an offline device cannot
// restore a pin or follow that another device removed. At is Unix milliseconds.
type SessionFlag struct {
	Value bool  `json:"value"`
	At    int64 `json:"at"`
}

type SessionFlags struct {
	Pin    SessionFlag `json:"pin,omitzero"`
	Follow SessionFlag `json:"follow,omitzero"`
}

type SessionFlagStore interface {
	SessionFlags(context.Context, []Ref) (map[string]SessionFlags, error)
	SetSessionFlags(context.Context, map[string]SessionFlags) error
}
