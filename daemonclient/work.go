//go:build darwin || linux

package daemonclient

import (
	"context"

	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// ConnectWork prepares the local socket client without starting or restarting a daemon.
func ConnectWork(opts Options) (*ConversationClient, error) {
	root, err := session.StateRoot(opts.StateDir)
	if err != nil {
		return nil, err
	}
	path, err := session.ExistingDaemonSocket(root)
	if err != nil {
		return nil, err
	}
	return socketConversationClient(path), nil
}

func (c *ConversationClient) WorkReport(ctx context.Context, req store.WorkRequest) (store.WorkReceipt, error) {
	var out store.WorkReceipt
	err := c.post(ctx, "/work/report", req, &out)
	return out, err
}

func (c *ConversationClient) WorkList(ctx context.Context) ([]store.WorkItem, error) {
	var out []store.WorkItem
	err := c.post(ctx, "/work/list", struct{}{}, &out)
	return out, err
}

func (c *ConversationClient) RegisterWorkFile(ctx context.Context, req store.WorkFileRequest) (store.WorkItem, error) {
	var item store.WorkItem
	err := c.post(ctx, "/work/register", req, &item)
	return item, err
}

func (c *ConversationClient) PrepareWork(ctx context.Context, req store.WorkPrepareRequest) (store.WorkPrepared, error) {
	var out store.WorkPrepared
	err := c.post(ctx, "/work/prepare", req, &out)
	return out, err
}

func (c *ConversationClient) AttachWork(ctx context.Context, req store.WorkAttachRequest) (store.WorkItem, error) {
	var out store.WorkItem
	err := c.post(ctx, "/work/attach", req, &out)
	return out, err
}
