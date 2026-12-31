// Package gatewayapi defines the HTTP command bodies shared by gateway and client.
package gatewayapi

import "github.com/AllenXu93/oneAgent/engine"

type RunRequest struct {
	Machine         string   `json:"machine"`
	Engine          string   `json:"engine"`
	CWD             string   `json:"cwd"`
	Workspace       string   `json:"workspace"`
	CreateWorkspace string   `json:"create_workspace"`
	Worktree        string   `json:"worktree"`
	Resume          string   `json:"resume"`
	Fork            bool     `json:"fork"`
	ForkAt          string   `json:"fork_at"`
	Force           bool     `json:"force"`
	Name            string   `json:"name"`
	Prompt          string   `json:"prompt"`
	Model           string   `json:"model"`
	Effort          string   `json:"effort"`
	ServiceTier     string   `json:"service_tier,omitempty"`
	Images          []string `json:"images"`
	AttachmentIDs   []string `json:"attachment_ids"`
	RequestID       string   `json:"request_id"`
}

type SendRequest struct {
	Text          string   `json:"text"`
	Images        []string `json:"images"`
	Model         string   `json:"model"`
	Effort        string   `json:"effort"`
	ServiceTier   string   `json:"service_tier,omitempty"`
	Queue         bool     `json:"queue"`
	TurnID        string   `json:"turn_id"`
	ManagedID     string   `json:"managed_id"`
	AttachmentIDs []string `json:"attachment_ids"`
	RequestID     string   `json:"request_id"`
}

type CommandReply[T any] struct {
	Result T `json:"result"`
}

type ForkRequest struct {
	RunRequest
	Target engine.ForkTarget `json:"target"`
}

// SessionReceipt contains the identity of a started session or an accepted send.
type SessionReceipt struct {
	Mode     string `json:"mode,omitempty"`
	ID       string `json:"id"`
	NativeID string `json:"native_id,omitempty"`
	Engine   string `json:"engine"`
	TurnID   string `json:"turn_id,omitempty"`
}
