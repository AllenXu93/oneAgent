//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

// NewSession starts a new managed session with its first message.
func (f *Fleet) NewSession(ctx context.Context, req FleetNewSession) (FleetSendResult, error) {
	machine := strings.TrimSpace(req.Machine)
	if req.RequestID == "" || (machine != "" && machine != f.cfg.Machine) {
		return f.newSession(ctx, req)
	}
	req.Machine = f.cfg.Machine
	// Complete the readiness check before recording the outcome. A retry can
	// reuse this receipt even if the first caller timed out while waiting.
	logical := req
	logical.PromptSuggestions = false
	return f.recordSend(ctx, "", req.RequestID, logical, func(ctx context.Context) (FleetSendResult, error) {
		return f.newSession(ctx, req)
	})
}

func (f *Fleet) newSession(ctx context.Context, req FleetNewSession) (FleetSendResult, error) {
	text := strings.TrimSpace(req.Text)
	if req.Engine == "" {
		return FleetSendResult{}, errors.New("新对话需要一个 agent")
	}
	machine := strings.TrimSpace(req.Machine)
	remote := machine != "" && machine != f.cfg.Machine
	if text == "" && len(req.Images) == 0 {
		return FleetSendResult{}, errors.New("新对话需要一条消息")
	}
	dir, ws := strings.TrimSpace(req.Dir), strings.TrimSpace(req.Workspace)
	create := strings.TrimSpace(req.CreateWorkspace)
	if dir == "" && ws == "" && create == "" {
		return FleetSendResult{}, errors.New("新对话需要一个目录或 workspace")
	}
	if remote {
		if create != "" && !filepath.IsAbs(dir) {
			return FleetSendResult{}, errors.New("在远程机器上创建 workspace 需要一个绝对目录")
		}
		return f.newRemoteSession(ctx, machine, req)
	}
	if text == "" {
		text = engine.ImageOnlyPrompt
	}
	req.Images = cacheDesktopImages(req.Images)
	started, err := f.manager.Run(ctx, session.RunParams{
		Engine:          req.Engine,
		CWD:             dir,
		Workspace:       ws,
		CreateWorkspace: create,
		Worktree:        strings.TrimSpace(req.Worktree),
		Settings: session.SessionSettings{
			Interactive: req.Interactive,
			Model:       strings.TrimSpace(req.Model),
			Effort:      strings.TrimSpace(req.Effort),
		},
		Turn: session.TurnSpec{PromptSuggestions: req.PromptSuggestions, Prompt: text, Images: req.Images, ServiceTier: strings.TrimSpace(req.ServiceTier)},
	})
	if err != nil {
		return FleetSendResult{}, err
	}
	// The caller lists after starting and sees the row anyway; another window
	// or a feed does not, and would wait for the one-minute alignment.
	f.bus.PublishList()
	return FleetSendResult{Key: started.ID, Mode: "started", ManagedID: started.ID, Kind: "managed", TurnID: started.TurnID}, nil
}

func (f *Fleet) newRemoteSession(ctx context.Context, machine string, req FleetNewSession) (FleetSendResult, error) {
	client := f.remoteClient()
	if client == nil {
		return FleetSendResult{}, f.remoteUnavailable("在机器 " + machine + " 上新建对话")
	}
	command := store.Command{
		Kind: "run", Engine: req.Engine, Interactive: req.Interactive, CWD: strings.TrimSpace(req.Dir), Workspace: strings.TrimSpace(req.Workspace),
		CreateWorkspace: strings.TrimSpace(req.CreateWorkspace), Worktree: strings.TrimSpace(req.Worktree),
		Prompt: strings.TrimSpace(req.Text), Images: req.Images, Model: strings.TrimSpace(req.Model), Effort: strings.TrimSpace(req.Effort),
		ServiceTier: strings.TrimSpace(req.ServiceTier),
	}
	if err := f.uploadDesktopImages(ctx, machine, &command, req.RequestID); err != nil {
		return FleetSendResult{}, err
	}
	out, err := gatewayclient.DispatchSession(ctx, client, machine, command)
	if err != nil {
		return FleetSendResult{}, err
	}
	return f.remoteRunResult(ctx, client, machine, req.Engine, req.Dir, out)
}

// remoteRunResult locates the newly created row even when the worker returned
// its receipt before the CLI assigned a native ID.
func (f *Fleet) remoteRunResult(ctx context.Context, client fleetBackend, machine, engineName, cwd string, started gatewayapi.SessionReceipt) (FleetSendResult, error) {
	key := ""
	if started.NativeID != "" {
		key = remoteKey(machine, firstNonEmpty(started.Engine, engineName), started.NativeID)
	}
	// Run answers once the worker starts, which may be before the CLI has
	// reported a native ID and before the row is uploaded. Wait for the row so
	// the window can select the conversation it just started.
	const waitForRow = 15 * time.Second
	deadline := time.Now().Add(waitForRow)
	for key == "" && started.ID != "" {
		rows, _, listErr := client.List(ctx, store.SessionQuery{Machine: machine})
		if listErr == nil {
			for _, row := range rows {
				if row.ManagedID != started.ID {
					continue
				}
				if row.NativeID != "" {
					started.NativeID = row.NativeID
					key = remoteKey(machine, firstNonEmpty(row.Engine, started.Engine, engineName), row.NativeID)
				}
				break
			}
		}
		if key != "" || ctx.Err() != nil || time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	if key != "" {
		f.mu.Lock()
		f.routes[key] = fleetRoute{
			kind: fleetRemote, engine: firstNonEmpty(started.Engine, engineName),
			native: started.NativeID, managed: started.ID, machine: machine,
			cwd: strings.TrimSpace(cwd),
		}
		f.mu.Unlock()
	}
	f.invalidateRemoteRefresh()
	return FleetSendResult{Key: key, Mode: "started", ManagedID: started.ID, Kind: "remote", TurnID: started.TurnID}, nil
}

// Send continues a session. A collected session is resumed as a managed one
// first; a remote one goes through its daemon's command queue.
func (f *Fleet) Send(ctx context.Context, req FleetSend) (FleetSendResult, error) {
	req.Text = strings.TrimSpace(req.Text)
	if req.Text == "" && len(req.Images) == 0 {
		return FleetSendResult{}, errors.New("消息为空")
	}
	prompt := req.Text
	if prompt == "" {
		prompt = engine.ImageOnlyPrompt
	}
	r, row, ok := f.controlRow(ctx, req.Key)
	if !ok {
		return FleetSendResult{}, fmt.Errorf("未知 session %s", req.Key)
	}
	if r.kind != fleetRemote && req.RequestID != "" {
		logical := req
		logical.PromptSuggestions = false
		return f.recordSend(ctx, req.Key, req.RequestID, logical, func(ctx context.Context) (FleetSendResult, error) {
			return f.continueSend(ctx, req, r, row, prompt)
		})
	}
	return f.continueSend(ctx, req, r, row, prompt)
}

func (f *Fleet) continueSend(ctx context.Context, req FleetSend, r fleetRoute, row store.Session, prompt string) (FleetSendResult, error) {
	if r.kind != fleetRemote {
		req.Images = cacheDesktopImages(req.Images)
	}
	switch r.kind {
	case fleetManaged:
		sent, err := f.manager.Send(ctx, session.SendParams{
			ID:        r.managed,
			Turn:      session.TurnSpec{PromptSuggestions: req.PromptSuggestions && row.Parent == "", Prompt: prompt, Images: req.Images, ServiceTier: strings.TrimSpace(req.ServiceTier)},
			Change:    changeOf(req.Model, req.Effort),
			QueueOnly: req.Queue,
		})
		if err == nil {
			// The turn or its queue changed before the worker wrote anything.
			f.publishConversation(req.Key)
			return FleetSendResult{Key: req.Key, Mode: sent.Mode, TurnID: sent.TurnID, Kind: "managed"}, nil
		}
		// A paused session resumes its native conversation under a new managed
		// session, the same way a collected one is adopted.
		if !errors.Is(err, session.ErrStopped) || r.native == "" || r.cwd == "" {
			return FleetSendResult{}, err
		}
		started, runErr := f.manager.ResumeStopped(ctx, r.managed, session.RunParams{
			Engine: r.engine, CWD: r.cwd, Resume: r.native, Force: true,
			AcceptOnLaunch: req.RequestID != "",
			Settings:       session.SessionSettings{Model: req.Model, Effort: req.Effort},
			Turn:           session.TurnSpec{PromptSuggestions: req.PromptSuggestions && row.Parent == "", Prompt: prompt, Images: req.Images, ServiceTier: strings.TrimSpace(req.ServiceTier)},
		})
		if runErr != nil {
			return FleetSendResult{}, runErr
		}
		f.adopt(req.Key, r, row, started)
		return FleetSendResult{Key: req.Key, Mode: "started", Kind: "managed", ManagedID: started.ID, TurnID: started.TurnID}, nil

	case fleetLocal:
		if r.native == "" {
			return FleetSendResult{}, errors.New("这个 session 没有原生 ID，无法接管")
		}
		if r.cwd == "" {
			return FleetSendResult{}, errors.New("这个 session 没有工作目录，无法接管")
		}
		started, err := f.manager.Run(ctx, session.RunParams{
			Engine: r.engine, CWD: r.cwd, Resume: r.native, Force: r.engine == "codex",
			AcceptOnLaunch: req.RequestID != "",
			Settings:       session.SessionSettings{Model: req.Model, Effort: req.Effort},
			Turn:           session.TurnSpec{PromptSuggestions: req.PromptSuggestions && row.Parent == "", Prompt: prompt, Images: req.Images, ServiceTier: strings.TrimSpace(req.ServiceTier)},
		})
		if err != nil {
			return FleetSendResult{}, err
		}
		f.adopt(req.Key, r, row, started)
		return FleetSendResult{Key: req.Key, Mode: "started", Kind: "managed", ManagedID: started.ID, TurnID: started.TurnID}, nil

	case fleetRemote:
		client := f.remoteClient()
		if client == nil {
			return FleetSendResult{}, f.remoteUnavailable("向远端 session 发送")
		}
		command := store.Command{
			Kind: "send", ID: r.managed, Engine: r.engine, NativeID: r.native,
			Text: prompt, Images: req.Images,
			Model: req.Model, Effort: req.Effort, ServiceTier: strings.TrimSpace(req.ServiceTier), Queue: req.Queue,
		}
		if r.managed == "" && len(req.Images) == 0 && req.RequestID == "" {
			if r.cwd == "" {
				return FleetSendResult{}, errors.New("这个远端 session 没有工作目录，无法接管")
			}
			command = store.Command{
				Kind: "run", Engine: r.engine, CWD: r.cwd, Resume: r.native, Force: r.engine == "codex",
				Prompt: prompt, Images: req.Images, Model: req.Model, Effort: req.Effort, ServiceTier: strings.TrimSpace(req.ServiceTier),
			}
		}
		if err := f.uploadDesktopImages(ctx, r.machine, &command, req.RequestID); err != nil {
			return FleetSendResult{}, err
		}
		receipt, err := gatewayclient.DispatchSession(ctx, client, r.machine, command)
		if err != nil {
			if req.RequestID != "" && gatewayclient.SendOutcomeUnknown(err) {
				err = fmt.Errorf("%w: %v", store.ErrSendUnknown, err)
			}
			return FleetSendResult{}, err
		}
		mode, turnID := "started", ""
		if command.Kind == "send" {
			if receipt.Mode != "" {
				mode = receipt.Mode
			}
			turnID = receipt.TurnID
			if req.RequestID != "" && turnID == "" {
				return FleetSendResult{}, store.ErrSendUnknown
			}
		} else {
			if receipt.ID != "" {
				f.mu.Lock()
				if saved, ok := f.routes[req.Key]; ok {
					saved.managed = receipt.ID
					f.routes[req.Key] = saved
				}
				f.mu.Unlock()
			}
		}
		f.invalidateRemoteRefresh()
		f.bus.PublishList()
		return FleetSendResult{Key: req.Key, Mode: mode, TurnID: turnID, Kind: "remote"}, nil
	}
	return FleetSendResult{}, fmt.Errorf("未知 session %s", req.Key)
}

// publishConversation wakes a follower after a control action changed the
// session. The list row changes too, so it is marked in the same notice.
func (f *Fleet) publishConversation(key string) {
	if key != "" {
		f.bus.PublishConversations(key)
	}
}

func (f *Fleet) adopt(key string, r fleetRoute, row store.Session, started session.Session) {
	defer f.publishConversation(key)
	f.mu.Lock()
	f.routes[key] = fleetRoute{
		kind: fleetManaged, engine: r.engine, native: r.native,
		managed: started.ID, machine: f.cfg.Machine, cwd: r.cwd,
	}
	row.ManagedID = started.ID
	row.Status = started.Status
	row.Updated = started.Updated
	f.rows[key] = row
	f.mu.Unlock()
}

// Queued returns the actual queue on the machine that owns the session.
func (f *Fleet) Queued(ctx context.Context, key string) ([]store.QueuedMessage, error) {
	out, err := f.QueueSnapshot(ctx, key)
	return out.Items, err
}

func (f *Fleet) QueueSnapshot(ctx context.Context, key string) (snapshot store.QueueSnapshot, err error) {
	r, _, ok := f.controlRow(ctx, key)
	if !ok {
		return snapshot, fmt.Errorf("未知 session %s", key)
	}
	switch {
	case r.kind == fleetManaged:
		return f.manager.QueueSnapshot(r.managed)
	case r.kind == fleetRemote && r.managed != "":
		client := f.remoteClient()
		if client == nil {
			return snapshot, f.remoteUnavailable("读取排队消息")
		}
		out, err := client.Dispatch(ctx, r.machine, store.Command{
			Kind: "queue", WithControls: true, ID: r.managed, Engine: r.engine, NativeID: r.native,
		})
		if err != nil {
			return snapshot, err
		}
		if strings.HasPrefix(strings.TrimSpace(out), "[") {
			err = json.Unmarshal([]byte(out), &snapshot.Items)
		} else {
			err = json.Unmarshal([]byte(out), &snapshot)
		}
		return snapshot, err
	default:
		return store.QueueSnapshot{Items: []store.QueuedMessage{}}, nil
	}
}

// Steer moves a queued message into the turn that is running now.
func (f *Fleet) Steer(ctx context.Context, key, turnID string) (FleetSendResult, error) {
	r, _, ok := f.controlRow(ctx, key)
	if !ok {
		return FleetSendResult{}, fmt.Errorf("未知 session %s", key)
	}
	switch r.kind {
	case fleetManaged:
		sent, err := f.manager.Steer(ctx, r.managed, turnID)
		if err != nil {
			return FleetSendResult{}, err
		}
		f.publishConversation(key)
		return FleetSendResult{Key: key, Mode: sent.Mode, TurnID: sent.TurnID, Kind: "managed"}, nil
	case fleetRemote:
		client := f.remoteClient()
		if client == nil {
			return FleetSendResult{}, f.remoteUnavailable("向远端 session 发送")
		}
		out, err := client.Dispatch(ctx, r.machine, store.Command{
			Kind: "steer", ID: r.managed, Engine: r.engine, NativeID: r.native, TurnID: turnID,
		})
		if err != nil {
			return FleetSendResult{}, err
		}
		var receipt session.SendResult
		if err = json.Unmarshal([]byte(out), &receipt); err != nil {
			return FleetSendResult{}, fmt.Errorf("读取远端回执: %w", err)
		}
		f.bus.PublishList()
		return FleetSendResult{Key: key, Mode: receipt.Mode, TurnID: receipt.TurnID, Kind: "remote"}, nil
	default:
		return FleetSendResult{}, errors.New("只有托管 session 支持转到当前 turn")
	}
}

// RemoveQueued takes a queued message out of the queue.
func (f *Fleet) RemoveQueued(ctx context.Context, key, turnID string) error {
	r, _, ok := f.controlRow(ctx, key)
	if !ok {
		return fmt.Errorf("未知 session %s", key)
	}
	switch r.kind {
	case fleetManaged:
		if err := f.manager.RemoveQueued(ctx, r.managed, turnID); err != nil {
			return err
		}
		f.publishConversation(key)
		return nil
	case fleetRemote:
		client := f.remoteClient()
		if client == nil {
			return f.remoteUnavailable("修改远端排队消息")
		}
		if r.managed == "" {
			return errors.New("这个远端 session 没有托管进程，无法修改排队消息")
		}
		_, err := client.Dispatch(ctx, r.machine, store.Command{
			Kind: "remove", ID: r.managed, Engine: r.engine, NativeID: r.native, TurnID: turnID,
		})
		if err == nil {
			f.bus.PublishList()
		}
		return err
	default:
		return errors.New("只有托管 session 支持修改排队消息")
	}
}

// CancelTurn ends the turn that is running now.
func (f *Fleet) CancelTurn(ctx context.Context, key, turnID string) error {
	if turnID == "" {
		return errors.New("不知道当前 turn 的 ID，暂时无法停止")
	}
	r, _, ok := f.controlRow(ctx, key)
	if !ok {
		return fmt.Errorf("未知 session %s", key)
	}
	switch r.kind {
	case fleetManaged:
		_, err := f.manager.Cancel(ctx, r.managed, turnID)
		if err == nil {
			f.publishConversation(key)
		}
		return err
	case fleetRemote:
		client := f.remoteClient()
		if client == nil {
			return f.remoteUnavailable("停止远端 session")
		}
		if r.managed == "" {
			return errors.New("这个远端 session 没有托管进程，无法停止")
		}
		_, err := client.Dispatch(ctx, r.machine, store.Command{
			Kind: "cancel", ID: r.managed, Engine: r.engine, NativeID: r.native, TurnID: turnID,
		})
		if err == nil {
			f.bus.PublishList()
		}
		return err
	default:
		return errors.New("这个 session 正在别的终端里运行，无法从这里停止")
	}
}

// Fork branches a session into a new managed one. at identifies the selected
// boundary: a driver-native point or a copy of the recorded Agy history.
func (f *Fleet) Fork(ctx context.Context, key, at, prompt string) (FleetSendResult, error) {
	r, ok := f.controlRoute(ctx, key)
	if !ok {
		return FleetSendResult{}, fmt.Errorf("未知 session %s", key)
	}
	return f.ForkTarget(ctx, key, legacyForkTarget(r.engine, at), prompt)
}

func (f *Fleet) ForkTarget(ctx context.Context, key string, target engine.ForkTarget, prompt string) (FleetSendResult, error) {
	if !target.Valid() {
		return FleetSendResult{}, errors.New("无效的分支位置")
	}
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return FleetSendResult{}, errors.New("分支需要一个起始消息")
	}
	r, row, ok := f.controlRow(ctx, key)
	if !ok {
		return FleetSendResult{}, fmt.Errorf("未知 session %s", key)
	}
	name := row.Title + " · 分支"
	switch r.kind {
	case fleetManaged, fleetLocal:
		params := session.RunParams{
			Engine: r.engine, CWD: r.cwd, Name: name,
			Settings: session.SessionSettings{Model: row.Model, Effort: row.Effort},
			Turn:     session.TurnSpec{Prompt: prompt},
		}
		started, err := forkSession(ctx, f.conversations, key, r.native, target, params)
		if err != nil {
			return FleetSendResult{}, err
		}
		f.publishConversation(started.ID)
		return FleetSendResult{Key: started.ID, Mode: "started", Kind: "managed", ManagedID: started.ID}, nil
	case fleetRemote:
		client := f.remoteClient()
		if client == nil {
			return FleetSendResult{}, f.remoteUnavailable("向远端 session 分支")
		}
		if r.cwd == "" {
			return FleetSendResult{}, errors.New("这个远端 session 没有工作目录，无法分支")
		}
		out, err := gatewayclient.DispatchSession(ctx, client, r.machine, store.Command{
			Kind: "fork", Engine: r.engine, CWD: r.cwd, Resume: r.native,
			ForkTarget: &target, Name: name, Prompt: prompt, Model: row.Model, Effort: row.Effort,
		})
		if err != nil {
			return FleetSendResult{}, err
		}
		result, err := f.remoteRunResult(ctx, client, r.machine, r.engine, r.cwd, out)
		if err == nil {
			f.bus.PublishList()
		}
		return result, err
	}
	return FleetSendResult{}, fmt.Errorf("未知 session %s", key)
}

// answerAside forks at the native end, including when the parent is busy.
// Wait on exactly the new turn, never the last assistant event in copied history.
func (f *Fleet) answerAside(ctx context.Context, key, question string) (string, error) {
	result, err := f.asideTurn(ctx, daemonapi.BTWTurnRequest{BTWRequest: daemonapi.BTWRequest{Key: key, Question: question}}, nil)
	return result.Answer, err
}

func (f *Fleet) asideTurn(ctx context.Context, p daemonapi.BTWTurnRequest, update func(engine.Event)) (daemonapi.BTWTurnResult, error) {
	r, row, ok := f.controlRow(ctx, p.Key)
	if !ok || (r.kind != fleetManaged && r.kind != fleetLocal) {
		return daemonapi.BTWTurnResult{}, errors.New("请选择本机会话进行临时提问")
	}
	id, answer, err := f.manager.AsideTurn(ctx, session.Aside{Engine: r.engine, CWD: r.cwd, ManagedID: r.managed, NativeID: r.native, Model: row.Model, Effort: row.Effort, Question: p.Question}, p.BranchID, f.publishConversation, update)
	return daemonapi.BTWTurnResult{BranchID: id, Answer: answer}, err
}

// Compact summarizes a conversation's context through its CLI. The CLI runs it
// as a job of its own, so it waits behind a running turn instead of competing
// with it. A collected session has no managed run to compact: sending one
// message adopts it, and the command can be repeated then. The prompt is the
// instruction the CLI follows, where it accepts one.
func (f *Fleet) Compact(ctx context.Context, key, prompt string) (FleetSendResult, error) {
	r, ok := f.controlRoute(ctx, key)
	if !ok {
		return FleetSendResult{}, fmt.Errorf("未知 session %s", key)
	}
	switch r.kind {
	case fleetManaged:
		queued, err := f.manager.CompactWith(ctx, r.managed, prompt)
		if err != nil {
			return FleetSendResult{}, err
		}
		f.publishConversation(key)
		return FleetSendResult{Key: key, Mode: queued.Mode, TurnID: queued.TurnID, Kind: "managed"}, nil
	case fleetLocal:
		return FleetSendResult{}, errors.New("这个 session 还没有被 oneAgent 托管，先发送一条消息再压缩上下文")
	case fleetRemote:
		client := f.remoteClient()
		if client == nil {
			return FleetSendResult{}, f.remoteUnavailable("压缩远端 session")
		}
		if r.managed == "" {
			return FleetSendResult{}, errors.New("远端 session 还没有托管，先发送一条消息再压缩上下文")
		}
		out, err := client.Dispatch(ctx, r.machine, store.Command{
			Kind: "compact", ID: r.managed, Engine: r.engine, NativeID: r.native, Prompt: prompt,
		})
		if err != nil {
			return FleetSendResult{}, err
		}
		var queued session.SendResult
		if err = json.Unmarshal([]byte(out), &queued); err != nil {
			return FleetSendResult{}, fmt.Errorf("读取远端回执: %w", err)
		}
		f.invalidateRemoteRefresh()
		f.bus.PublishList()
		return FleetSendResult{Key: key, Mode: queued.Mode, TurnID: queued.TurnID, Kind: "remote"}, nil
	}
	return FleetSendResult{}, fmt.Errorf("未知 session %s", key)
}

// Rename saves the title on the machine that owns the session.
func (f *Fleet) Rename(ctx context.Context, key, name string) error {
	r, _, ok := f.controlRow(ctx, key)
	if !ok {
		return fmt.Errorf("未知 session %s", key)
	}
	var err error
	if r.kind == fleetRemote {
		client := f.remoteClient()
		if client == nil {
			return f.remoteUnavailable("重命名会话")
		}
		_, err = client.Dispatch(ctx, r.machine, store.Command{
			Kind: "rename", Engine: r.engine, NativeID: r.native, Name: name,
		})
	} else {
		err = renameLocalSession(ctx, f.manager, f.db, r.managed, local.Key{Engine: r.engine, NativeID: r.native}, name)
	}
	if err == nil {
		f.invalidateLocalRows()
		f.publishConversation(key)
	}
	return err
}

func renameLocalSession(ctx context.Context, manager *session.Manager, db *local.Store, managedID string, key local.Key, name string) error {
	name = engine.Title(name)
	if managedID != "" {
		s, err := manager.Rename(managedID, name)
		if err != nil {
			return err
		}
		key = local.Key{Engine: s.Engine, NativeID: s.NativeID}
	}
	if db != nil && key.NativeID != "" {
		err := db.SetTitle(ctx, key, name)
		if managedID == "" || !errors.Is(err, local.ErrSessionNotCollected) {
			return err
		}
	}
	if managedID != "" {
		return nil
	}
	return errors.New("会话尚未进入本机列表")
}

// Archive hides or shows a session through the same stores the CLI uses.
func (f *Fleet) Archive(ctx context.Context, key string, archived bool) error {
	r, ok := f.controlRoute(ctx, key)
	if !ok {
		return fmt.Errorf("未知 session %s", key)
	}
	switch r.kind {
	case fleetManaged, fleetLocal:
		_, err := f.manager.ArchiveLocal(ctx, f.db, r.managed, local.Key{Engine: r.engine, NativeID: r.native}, archived)
		if err != nil {
			return err
		}
		f.invalidateLocalRows()
		f.publishConversation(key)
		return nil
	case fleetRemote:
		client := f.remoteClient()
		if client == nil {
			return f.remoteUnavailable("修改远端 session")
		}
		command := store.Command{Kind: "archive", Engine: r.engine, NativeID: r.native, Archived: archived}
		if r.managed != "" {
			command.ID = r.managed
		}
		rctx, cancel := context.WithTimeout(ctx, remoteQueryTimeout)
		defer cancel()
		if _, err := client.Dispatch(rctx, r.machine, command); err != nil {
			return err
		}
		f.invalidateRemoteRefresh()
		f.bus.PublishList()
		return nil
	}
	return fmt.Errorf("未知 session %s", key)
}

// AttachInfo returns what a window needs to open a terminal on a local
// session. A remote one cannot be attached from this machine.
func (f *Fleet) AttachInfo(ctx context.Context, key string) (FleetAttach, error) {
	r, _, ok := f.controlRow(ctx, key)
	if !ok {
		return FleetAttach{}, fmt.Errorf("未知 session %s", key)
	}
	if r.kind == fleetRemote {
		return FleetAttach{}, errors.New("attach 需要在拥有这个 session 的机器上运行")
	}
	var nativeID, binary, cwd string
	switch r.kind {
	case fleetManaged:
		managed, err := f.manager.Get(ctx, r.managed)
		if err != nil {
			return FleetAttach{}, err
		}
		if managed.NativeID == "" {
			return FleetAttach{}, errors.New("这个 session 还没有原生会话，暂时无法 attach")
		}
		nativeID, binary, cwd = managed.NativeID, managed.Binary, managed.CWD
	case fleetLocal:
		nativeID, binary, cwd = r.native, "", r.cwd
	default:
		return FleetAttach{}, errors.New("这个 session 无法 attach")
	}
	if err := f.manager.NativeInUse(r.engine, nativeID); err != nil {
		return FleetAttach{}, err
	}
	return FleetAttach{Engine: r.engine, NativeID: nativeID, Binary: binary, CWD: cwd}, nil
}

func changeOf(modelName, effort string) *session.SettingsChange {
	if modelName == "" && effort == "" {
		return nil
	}
	change := &session.SettingsChange{}
	if modelName != "" {
		change.Model = &modelName
	}
	if effort != "" {
		change.Effort = &effort
	}
	return change
}
