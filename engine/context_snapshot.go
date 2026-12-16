package engine

import "encoding/json"

// ContextSnapshot is a gauge from a single model call, independent of the
// billable usage delta. The existing usage event payload passes through both
// transcript stores without adding a second charge or a visible chat message.
type ContextSnapshot struct {
	Tokens  int64           `json:"tokens"`
	Window  int64           `json:"window"`
	Model   string          `json:"model,omitempty"`
	Servers []ContextServer `json:"servers,omitempty"`
}

// Only the public identity and reported state belong in a transcript.
type ContextServer struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

const ContextSnapshotKind = "context_snapshot"

func (s ContextSnapshot) event() Event {
	data, _ := json.Marshal(s)
	return Event{Type: TypeUsage, Kind: ContextSnapshotKind, Input: data}
}

func (e Event) ContextSnapshot() (s ContextSnapshot, ok bool) {
	if e.Type != TypeUsage || e.Kind != ContextSnapshotKind || json.Unmarshal(e.Input, &s) != nil || s.Tokens < 0 || s.Window < 0 {
		return ContextSnapshot{}, false
	}
	return s, true
}

func (u TokenUsage) ContextTokens() int64 {
	if u.Input < 0 || u.Output < 0 || u.CacheRead < 0 || u.CacheWrite < 0 || u.Input+u.CacheRead+u.CacheWrite <= 0 {
		return 0
	}
	return max(0, u.Input+u.Output+u.CacheRead+u.CacheWrite)
}
