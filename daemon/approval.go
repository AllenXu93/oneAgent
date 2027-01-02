//go:build darwin || linux

package daemon

import (
	"context"
	"errors"

	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/store"
)

func (f *Fleet) SetApproval(ctx context.Context, p daemonapi.FleetApproval) (string, error) {
	r, _, ok := f.controlRow(ctx, p.Key)
	if !ok || r.managed == "" || r.managed != p.Change.ManagedID {
		return "", errors.New("会话已变更，请刷新后重试")
	}
	switch r.kind {
	case fleetManaged:
		return f.manager.ChangeApproval(p.Change)
	case fleetRemote:
		if !p.Change.RemoteAllowed() {
			return "", errors.New("请在执行机上修改此权限")
		}
		client := f.remoteClient()
		if client == nil {
			return "", f.remoteUnavailable("修改权限")
		}
		return client.Dispatch(ctx, r.machine, store.Command{Kind: "set_approval", Engine: r.engine, NativeID: r.native, ApprovalChange: &p.Change})
	default:
		return "", errors.New("该会话由原生 CLI 管理")
	}
}

// Validate again at the owner. Command sources can be independent of the gateway.
func (d *daemon) setRemoteApproval(ctx context.Context, c store.Command) (string, error) {
	p := c.ApprovalChange
	if p == nil || !p.RemoteAllowed() || c.Engine == "" || c.NativeID == "" {
		return "", errors.New("不支持远程修改此权限")
	}
	ref := store.Ref{Machine: d.cfg.Machine, Engine: c.Engine, NativeID: c.NativeID}
	if _, err := d.db.GetSession(ctx, ref); err != nil {
		return "", err
	}
	id, err := d.sessions.ManagedConversationID(ctx, ref.Engine+":"+ref.NativeID)
	if err != nil {
		return "", err
	}
	if id != p.ManagedID {
		return "", errors.New("会话已变更，请刷新后重试")
	}
	return d.sessions.ChangeApproval(*p)
}
