//go:build darwin || linux

package daemon

import (
	"context"
	"fmt"
	"slices"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

const geminiWorkWakePrefix = "work-gemini:"
const geminiWorkRetryKey = geminiWorkWakePrefix + "retry"

func (d *daemon) reportGeminiWork(ctx context.Context, req store.WorkRequest) (store.WorkReceipt, error) {
	if req.NativeID != "" || req.ManagedID != "" {
		return store.WorkReceipt{}, errWorkUnavailable
	}
	req.NativeID = engine.GeminiWorkProject(req.CWD)
	if req.NativeID == "" {
		return store.WorkReceipt{}, errWorkUnavailable
	}
	receipt, err := d.work.Report(ctx, req)
	if err == nil {
		d.bus.PublishConversation(geminiWorkWakePrefix + req.NativeID)
	}
	return receipt, err
}

func (d *daemon) matchGeminiWork(ctx context.Context, item store.WorkPending, keys []string, align bool) {
	if item.ManagedID != "" || (!align && !slices.Contains(keys, geminiWorkWakePrefix+item.NativeID) &&
		!slices.Contains(keys, geminiWorkRetryKey)) {
		return
	}
	evidence, found := engine.FindGeminiWorkReceipt(ctx, item.NativeID, item.Receipt, item.CreatedAt, func(cwd string) bool {
		return d.workPath(cwd, true)
	}, func(output string) bool {
		return workReceiptOutput(output, item.Receipt)
	})
	if !found {
		return
	}
	if workOptOut(evidence.Prompt) {
		if err := d.work.Discard(ctx, item.Receipt); err != nil && ctx.Err() == nil {
			fmt.Fprintln(d.log, "local work receipt could not be discarded")
		}
		return
	}
	ref := store.Ref{Engine: "gemini", NativeID: evidence.SessionID}
	err := d.work.Match(ctx, store.WorkMatch{Receipt: item.Receipt, Engine: ref.Engine, NativeID: ref.NativeID,
		ConversationID: conversationRefKey(ref), TurnID: evidence.UserMessageID, CallID: evidence.CallID,
		ObservedAt: evidence.ObservedAt})
	if err != nil && ctx.Err() == nil {
		fmt.Fprintln(d.log, "local work receipt could not be reconciled")
	}
}
