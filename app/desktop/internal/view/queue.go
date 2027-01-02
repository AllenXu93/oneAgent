package view

import (
	"context"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

type queueSource interface {
	Queued(context.Context, string) ([]store.QueuedMessage, error)
}

func (a *App) followQueued() {
	if _, ok := a.src.(queueSource); !ok {
		return
	}
	tick := time.NewTicker(4 * time.Second)
	defer tick.Stop()
	for range tick.C {
		a.onMain(func() {
			key := a.selected
			if row, ok := a.session(key); ok && (row.Active || len(a.pendings(key)) > 0) {
				a.refreshQueued(key)
			}
		})
	}
}

func (a *App) queueBusy(key string) bool {
	return (a.approvalEdit != nil && a.approvalEdit.key == key && a.approvalEdit.saving) || a.inflight[key] || a.steering != "" || a.pendingBusy != ""
}

func (a *App) refreshQueued(key string) {
	src, ok := a.src.(queueSource)
	if !ok || a.win == nil || a.selected != key || a.queueReadKey == key || a.queueBusy(key) {
		return
	}
	row, ok := a.session(key)
	if !ok || row.ManagedID == "" {
		return
	}
	a.queueReadKey = key
	a.queueReadID++
	request, revision := a.queueReadID, a.pendingRevision
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		var snap store.QueueSnapshot
		var err error
		if reader, ok := src.(interface {
			QueueSnapshot(context.Context, string) (store.QueueSnapshot, error)
		}); ok {
			snap, err = reader.QueueSnapshot(ctx, key)
		} else {
			snap.Items, err = src.Queued(ctx, key)
		}
		a.onMain(func() {
			if request != a.queueReadID {
				return
			}
			a.queueReadKey = ""
			if a.selected != key || err != nil || a.queueBusy(key) {
				return
			}
			if a.pendingRevision != revision {
				a.refreshQueued(key)
				return
			}
			if current, ok := a.session(key); !ok || current.ManagedID != row.ManagedID {
				a.refreshQueued(key)
				return
			}
			a.approvalKey, a.approvalMode = key, snap.Approval
			a.approvalManaged, a.approvalOptions = row.ManagedID, snap.ApprovalOptions
			if ed := a.approvalEdit; ed != nil && (ed.managed != row.ManagedID || ed.expected != snap.Approval || len(snap.ApprovalOptions) == 0) {
				a.approvalEdit = nil
			}
			a.applyQueued(key, snap.Items)
			a.win.Invalidate()
		})
	}()
}

func (a *App) applyQueued(key string, items []store.QueuedMessage) {
	echo := a.echo[key]
	previous := make(map[string]pendingSend)
	kept := a.pending[:0]
	for _, message := range a.pending {
		if message.Key == key {
			previous[message.TurnID] = message
		} else {
			kept = append(kept, message)
		}
	}
	for _, item := range items {
		if hasStartedPrompt(a.details[key], item.TurnID) ||
			(echo.Accepted && !echo.Steered && echo.TurnID != "" && echo.TurnID == item.TurnID) {
			continue
		}
		message, ok := previous[item.TurnID]
		if !ok || item.TurnID == "" {
			message = pendingSend{Key: key, TurnID: item.TurnID, Text: item.Text, Uneditable: item.SeparateTurn || item.HasImages}
		}
		message.ExternalWriter = item.ExternalWriter
		if !item.ExternalWriter && !item.Steerable && message.SteerReason == "" && message.ServiceTier != "" {
			message.SteerReason = speedSteerReason
		} else if item.Steerable && message.SteerReason == speedSteerReason {
			message.SteerReason = ""
		}
		message.Steerable = item.Steerable && !item.ExternalWriter && message.SteerReason == ""
		kept = append(kept, message)
	}
	a.pending = kept
}
