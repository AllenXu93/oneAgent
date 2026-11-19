package store

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

const managedCompletionPrefix = "~oneagent-"

// ManagedCompletionRef keeps the usual three-part route for results recorded
// before the CLI assigned a native ID. The route stays valid after a retry.
func ManagedCompletionRef(machine, engine, managed string) Ref {
	return Ref{Machine: machine, Engine: engine, NativeID: managedCompletionPrefix + managed}
}

func (r Ref) ManagedCompletionID() (string, bool) {
	id, ok := strings.CutPrefix(r.NativeID, managedCompletionPrefix)
	if !ok || len(id) != 24 {
		return "", false
	}
	_, err := hex.DecodeString(id)
	return id, err == nil
}

// TurnCompletion contains only notification metadata. ID belongs to the feed
// serving it. Consumers also key on Session and TurnID across transports.
type TurnCompletion struct {
	ID         int64     `json:"id"`
	Session    string    `json:"session"`
	TurnID     string    `json:"turn_id"`
	Status     string    `json:"status"`
	Title      string    `json:"title"`
	Machine    string    `json:"machine"`
	FinishedAt time.Time `json:"finished_at"`
}

type TurnCompletionPage struct {
	Items []TurnCompletion `json:"items"`
	Next  int64            `json:"next"`
}

func CompletionLimit(after int64, limit int) (int, error) {
	if after < 0 || limit < 0 {
		return 0, errors.New("negative completion cursor or limit")
	}
	if limit == 0 {
		limit = 100
	}
	return min(limit, 500), nil
}

type CompletionSink interface {
	WriteCompletion(context.Context, TurnCompletion) error
}

type NotificationDevice struct {
	// DeviceID is an opaque registration identifier. The mobile app generates
	// a new UUID per registration in its gateway and credential scope.
	// Claims keep this identifier through the Expo handoff.
	DeviceID      string `json:"device_id"`
	PushToken     string `json:"push_token"`
	PreviewTitles bool   `json:"preview_titles"`
}

type NotificationStore interface {
	CompletionSink
	TurnCompletions(ctx context.Context, after int64, limit int, machines []string) (TurnCompletionPage, error)
	SetNotificationDevice(ctx context.Context, owner string, device NotificationDevice, remove bool) error
}

var ErrPushTokenInUse = errors.New("push token is already registered to another device")

var ErrNotificationsUnavailable = errors.New("notification API unavailable")

func (e TurnCompletion) Valid() bool {
	return e.TurnID != "" && !e.FinishedAt.IsZero() && (e.Status == StatusCompleted || e.Status == StatusFailed)
}

// CompletionLabel matches completionText in the mobile client.
func CompletionLabel(status string) string {
	if status == StatusFailed {
		return "oneAgent · 任务失败"
	}
	return "oneAgent · 任务完成"
}

// PushDelivery is reserved for a device before contacting its push service.
type PushDelivery struct {
	Owner  string
	Device NotificationDevice
	Event  TurnCompletion
}

type PushStore interface {
	ClaimPush(ctx context.Context, owners, machines []string) (*PushDelivery, error)
	RemovePushToken(ctx context.Context, owner, device, token string) error
}

// CompletionLink identifies an already uploaded native event that the local
// reconciler matched to the worker. No transcript content crosses this API.
type CompletionLink struct {
	Offset int64  `json:"offset"`
	Index  int    `json:"index"`
	TurnID string `json:"turn_id"`
	Turn   int    `json:"turn"`
}

type CompletionLinks struct {
	Ref   Ref              `json:"ref"`
	Items []CompletionLink `json:"items"`
}

type CompletionLinkSink interface {
	LinkCompletionEvents(context.Context, CompletionLinks) error
}
