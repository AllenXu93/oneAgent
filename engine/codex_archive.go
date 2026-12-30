package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"
)

// SetArchived uses a control-only connection. In particular, never resume a
// thread to archive it: that would compete for its writer and could start work.
func (d codexDriver) SetArchived(ctx context.Context, target ArchiveTarget, archived bool) error {
	if target.NativeID == "" {
		return errors.New("codex archive needs a thread ID")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	req, err := resolveBin(d, Request{Bin: target.Bin, Env: target.Env})
	if err != nil {
		return err
	}
	if req.Env == nil {
		req.Env = AgentEnv()
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rpc, err := startRPC(ctx, "codex app-server", jsonRPC, req, Sink{}.withDefaults(), []string{"app-server", "--listen", "stdio://"}, rpcHandlers{
		notify: func(string, json.RawMessage, json.RawMessage) {}, request: func(string) {},
	})
	if err != nil {
		return err
	}
	defer closeHeld(rpc.stdin, rpc.proc)()
	if err = initializeCodex(ctx, rpc, false); err != nil {
		return err
	}

	// Archive and unarchive reject repeated calls. Read only thread metadata
	// so a retry can finish syncing oneAgent even after the native move succeeded.
	params := map[string]string{"threadId": target.NativeID}
	var info struct {
		Thread struct {
			ID     string `json:"id"`
			Path   string `json:"path"`
			Status struct {
				Type string `json:"type"`
			} `json:"status"`
		} `json:"thread"`
	}
	if err = rpc.call(ctx, "thread/read", params, &info); err != nil {
		return fmt.Errorf("codex thread/read: %w", err)
	}
	if info.Thread.ID != target.NativeID || info.Thread.Path == "" {
		return errors.New("codex did not identify the stored thread")
	}
	if (filepath.Base(filepath.Dir(info.Thread.Path)) == "archived_sessions") == archived {
		return nil
	}
	if info.Thread.Status.Type == "active" {
		return fmt.Errorf("%w: Codex 正在使用该对话，结束后再归档", ErrSessionBusy)
	}
	method := "thread/archive"
	if !archived {
		method = "thread/unarchive"
	}
	if err = rpc.call(ctx, method, params, nil); err != nil {
		return fmt.Errorf("codex %s: %w", method, err)
	}
	return nil
}
