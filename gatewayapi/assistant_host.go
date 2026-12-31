package gatewayapi

import (
	"crypto/sha256"
	"fmt"
)

// The public routing key is not a registration credential. Reconnecting
// requires the private installation nonce and a control token for this owner.
func AssistantHostID(nonce string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte("assistant-v1/"+nonce)))[:32]
}

type AssistantHello struct {
	Nonce   string
	Machine string
}
type AssistantCall struct {
	ID      string
	Request AssistantRequest
}
type AssistantResult struct {
	ID       string
	Snapshot AssistantSnapshot
	Error    string
}

// Neither model secrets nor permission changes are accepted over a relay.
func (r AssistantRequest) RemoteAllowed() bool {
	if r.HostID == "" || r.Config != nil || r.Share || r.AllSessions {
		return false
	}
	switch r.Op {
	case "directories", "list", "open", "profile", "save_profile", "send", "create", "archive", "restore", "rename", "notifications":
		return true
	}
	return false
}
