package store

import "context"

// This cursor belongs to the registered device and a single assistant store.
// Normal session completion IDs remain in their own sequence.
type AssistantDevice struct {
	NotificationDevice
	Owner, Scope string
	Cursor       int64
}
type AssistantPushStore interface {
	AssistantDevices(context.Context, []string) ([]AssistantDevice, error)
	AdvanceAssistant(context.Context, AssistantDevice, string, int64) (bool, error)
	RemovePushToken(context.Context, string, string, string) error
}
