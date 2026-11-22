package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

const (
	SendPending  = "pending"
	SendAccepted = "accepted"
	SendRejected = "rejected"
	SendUnknown  = "unknown"
)

// SendReceipt records what is known about accepting a request for execution.
// Its result is the owner's original send response.
type SendReceipt struct {
	State   string          `json:"state"`
	Result  json.RawMessage `json:"result,omitempty"`
	Failure string          `json:"failure,omitempty"`
}

var ErrSendUnknown = errors.New("send result unknown")

type CommandReceiptStore interface {
	CommandReceipt(ctx context.Context, ref Ref, requestKey string) (SendReceipt, error)
}

func NativeMessageIdentity(ref Ref, offset int64, index int) string {
	return MessageIdentity(fmt.Sprintf("n/%s/%d/%d", ref.String(), offset, index))
}

func MessageIdentity(source string) string {
	sum := sha256.Sum256([]byte(source))
	return "msg_" + hex.EncodeToString(sum[:16])
}

func CommandSendReceipt(output, failure string, finished bool) SendReceipt {
	if !finished {
		return SendReceipt{State: SendPending}
	}
	if failure != "" {
		return SendReceipt{State: SendRejected, Failure: failure}
	}
	if !json.Valid([]byte(output)) {
		return SendReceipt{State: SendUnknown}
	}
	return SendReceipt{State: SendAccepted, Result: json.RawMessage(output)}
}
