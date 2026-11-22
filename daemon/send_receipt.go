//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/turnresult"
)

type FleetSendReceipt struct {
	Key       string `json:"key"`
	RequestID string `json:"request_id"`
}

type sendReceiptBackend interface {
	SendReceipt(context.Context, store.Ref, string) (store.SendReceipt, error)
}

func (f *Fleet) SendReceipt(ctx context.Context, req FleetSendReceipt) (store.SendReceipt, error) {
	if !turnresult.ValidID(req.RequestID) {
		return store.SendReceipt{}, turnresult.ErrInvalid
	}
	if r, _, ok := f.lookup(req.Key); ok && r.kind == fleetRemote {
		client, ok := f.remoteClient().(sendReceiptBackend)
		if !ok {
			return store.SendReceipt{State: store.SendUnknown}, nil
		}
		receipt, err := client.SendReceipt(ctx, store.Ref{Machine: r.machine, Engine: r.engine, NativeID: r.native}, req.RequestID)
		if err != nil || receipt.State != store.SendAccepted {
			return receipt, err
		}
		var accepted struct {
			Mode   string `json:"mode"`
			ID     string `json:"id"`
			TurnID string `json:"turn_id"`
		}
		if err = json.Unmarshal(receipt.Result, &accepted); err != nil {
			return store.SendReceipt{State: store.SendUnknown}, nil
		}
		receipt.Result, err = json.Marshal(FleetSendResult{Key: req.Key, Mode: accepted.Mode, TurnID: accepted.TurnID, ManagedID: accepted.ID, Kind: "remote"})
		return receipt, err
	}
	return f.db.SendReceipt(ctx, req.Key, req.RequestID)
}

func (f *Fleet) recordSend(ctx context.Context, scope, key string, payload any, send func(context.Context) (FleetSendResult, error)) (FleetSendResult, error) {
	if !turnresult.ValidID(key) {
		return FleetSendResult{}, turnresult.ErrInvalid
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return FleetSendResult{}, err
	}
	started, err := f.db.BeginSend(ctx, scope, key, turnresult.Digest(data))
	if err != nil {
		return FleetSendResult{}, err
	}
	if !started {
		receipt, err := f.db.SendReceipt(ctx, scope, key)
		if err != nil {
			return FleetSendResult{}, err
		}
		switch receipt.State {
		case store.SendAccepted:
			var result FleetSendResult
			err = json.Unmarshal(receipt.Result, &result)
			return result, err
		case store.SendRejected:
			return FleetSendResult{}, errors.New(receipt.Failure)
		default:
			return FleetSendResult{}, store.ErrSendUnknown
		}
	}

	result, sendErr := send(context.WithoutCancel(ctx))
	var receipt store.SendReceipt
	if sendErr == nil {
		receipt.Result, err = json.Marshal(result)
		if err != nil {
			return FleetSendResult{}, err
		}
	} else {
		receipt.Failure = sendErr.Error()
	}
	saved, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := f.db.FinishSend(saved, key, receipt); err != nil {
		return FleetSendResult{}, fmt.Errorf("%w: %v", store.ErrSendUnknown, err)
	}
	return result, sendErr
}
