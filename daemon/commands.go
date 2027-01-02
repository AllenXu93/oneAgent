//go:build darwin || linux

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/clis"
	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
	"github.com/AllenXu93/oneAgent/pkg/workspace"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

// commandsOnce runs pending commands through the same session manager that the local
// commands use, so a remote command behaves exactly like a local one. It does nothing
// while the Sink is not open; the uploader opens it.
func (d *daemon) commandsOnce(ctx context.Context) error {
	d.mu.Lock()
	source, _ := d.sink.(store.CommandSource)
	d.mu.Unlock()
	if source == nil {
		return nil
	}
	for {
		id, payload, err := source.Claim(ctx, d.cfg.Machine)
		if err != nil {
			return err
		}
		if id == 0 {
			return nil
		}
		output, failure := d.executeWithUploads(ctx, payload, source)
		if err = source.Finish(ctx, id, output, failure); err != nil && !errors.Is(err, store.ErrTransientResultGone) {
			return err
		}
	}
}

// execute returns the command's result as the JSON the matching local command prints.
func (d *daemon) execute(ctx context.Context, payload []byte) (string, string) {
	return d.executeWithUploads(ctx, payload, nil)
}

func (d *daemon) executeWithUploads(ctx context.Context, payload []byte, source store.CommandSource) (output, failure string) {
	var command store.Command
	if err := json.Unmarshal(payload, &command); err != nil {
		return "", err.Error()
	}
	if command.Version > store.CommandVersion {
		return "", fmt.Sprintf("command version %d is newer than this oneagent supports (%d)", command.Version, store.CommandVersion)
	}
	if (command.Kind == "run" || command.Kind == "fork" || command.Kind == "send") && len(command.Images) > 0 {
		if err := unpackCommandImages(command.Images); err != nil {
			return "", err.Error()
		}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	uploads, _ := source.(store.ImageUploadSource)
	if err := d.commandImages(ctx, &command, uploads); err != nil {
		return "", err.Error()
	}
	var result any
	var err error
	switch command.Kind {
	case "handoff-rules-import":
		result, err = readWorkspaceAgents(d.sessions.Root(), command.Workspace)
	case "handoff-scan", "handoff-capture", "handoff-start":
		result, err = d.handleHandoff(ctx, command)
	case "pull_review":
		result, err = d.commandPullReview(ctx, command)
	case "browse_dirs":
		result, err = d.browseDirectories(ctx, command.Path, command.After)
	case "read_file":
		result, err = d.readSessionFile(ctx, command)
	case "turn_result":
		result, err = d.commandResult(ctx, command)
	case "set_approval":
		result, err = d.setRemoteApproval(ctx, command)
	case "reply_action":
		err = d.replyAction(ctx, command)
		result = struct{}{}
	case "run", "fork":
		if command.CWD == "" && command.Workspace == "" && command.CreateWorkspace == "" {
			err = errors.New("cross-machine run needs --cwd or --workspace")
			break
		}
		// The command queue deduplicates requests before execution. The original
		// request waits for the worker, and retries replay that command's outcome.
		params := session.RunParams{
			Engine: command.Engine, CWD: command.CWD, Resume: command.Resume, Fork: command.Fork, ForkAt: command.ForkAt,
			Force: command.Force, Name: command.Name, Workspace: command.Workspace,
			CreateWorkspace: command.CreateWorkspace, Worktree: command.Worktree,
			Settings: session.SessionSettings{Model: command.Model, Effort: command.Effort, Interactive: command.Interactive},
			Turn:     session.TurnSpec{Prompt: imagePrompt(command.Prompt, command.Images), Images: command.Images, RuntimeContext: command.TaskContext, ServiceTier: command.ServiceTier},
		}
		if command.Kind == "fork" || command.Fork {
			if command.Version < command.RequiredVersion() {
				err = errors.New("分支需要更新网关和源机器的 oneAgent")
				break
			}
			target := legacyForkTarget(command.Engine, command.ForkAt)
			if command.Kind == "fork" {
				if command.ForkTarget == nil || !command.ForkTarget.Valid() || command.Resume == "" || command.Fork || command.ForkAt != "" {
					err = errors.New("无效的分支请求")
					break
				}
				target = *command.ForkTarget
			}
			if command.Kind == "fork" || command.IsAgyCopy() {
				row, lookupErr := d.db.GetSession(ctx, store.Ref{Engine: command.Engine, NativeID: command.Resume})
				if lookupErr != nil || row.Archived || row.Owner != "" || d.cfg.Excluded(row.CWD) {
					err = errors.New("找不到可分支的源会话")
					break
				}
			}
			params.Resume, params.Fork, params.ForkAt = "", false, ""
			var started session.Session
			started, err = forkSession(ctx, d.resultConversations(), command.Engine+":"+command.Resume, command.Resume, target, params)
			result = started
			if command.Kind == "fork" || command.IsAgyCopy() {
				result = gatewayapi.SessionReceipt{ID: started.ID, NativeID: started.NativeID, Engine: started.Engine, TurnID: started.TurnID}
			}
		} else {
			result, err = d.sessions.Run(ctx, params)
		}
	case "send_attachment", "send_message":
		result, err = d.sendToNative(ctx, command)
	case "send":
		send := session.SendParams{ID: command.ID, QueueOnly: command.Queue, Turn: session.TurnSpec{
			Prompt: imagePrompt(command.Text, command.Images), Images: command.Images, RuntimeContext: command.TaskContext, ServiceTier: command.ServiceTier,
		}}
		if command.Model != "" {
			send.Change = &session.SettingsChange{Model: &command.Model}
		}
		if command.Effort != "" {
			if send.Change == nil {
				send.Change = &session.SettingsChange{}
			}
			send.Change.Effort = &command.Effort
		}
		result, err = d.sessions.Send(ctx, send)
	case "steer":
		result, err = d.sessions.Steer(ctx, command.ID, command.TurnID)
	case "queue":
		if command.WithControls {
			var snap store.QueueSnapshot
			snap, err = d.sessions.QueueSnapshot(command.ID)
			snap.ApprovalOptions = slices.DeleteFunc(snap.ApprovalOptions, func(mode string) bool {
				return !(store.ApprovalChange{ManagedID: command.ID, Expected: snap.Approval, Mode: mode}).RemoteAllowed()
			})
			result = snap
		} else {
			result, err = d.sessions.Queued(command.ID)
		}
	case "remove":
		err = d.sessions.RemoveQueued(ctx, command.ID, command.TurnID)
		result = struct{}{}
	case "cancel":
		result, err = d.sessions.Cancel(ctx, command.ID, command.TurnID)
	case "compact":
		result, err = d.sessions.CompactWith(ctx, command.ID, command.Prompt)
	case "usage":
		// The quota belongs to the account of the CLI on this machine, so the
		// desk that asked may be on another one.
		var reports []clis.UsageReport
		reports, err = clis.Usage(ctx, clis.UsageParams{Name: command.Engine})
		if err == nil {
			if len(reports) == 0 {
				err = fmt.Errorf("未知 agent %s", command.Engine)
			} else {
				result = quotaFromReport(reports[0])
			}
		}
	case "workspace_create":
		result, err = d.createRemoteWorkspace(command)
	case "workspace_dirs":
		// Another machine's settings page edits this machine's registry. Only
		// this daemon may write it, so the change travels as a command and is
		// reported back at once.
		if command.Name == "" || len(command.Paths) == 0 {
			err = errors.New("workspace_dirs needs a workspace name and at least one directory")
			break
		}
		var registry *workspace.Registry
		if registry, err = workspace.Open(d.sessions.Root()); err != nil {
			break
		}
		if err = registry.SetDirectories(command.Name, command.Paths); err != nil {
			break
		}
		if d.workspaceChanged != nil {
			d.workspaceChanged()
		}
		result = struct{}{}
	case "stop":
		result, err = d.sessions.Stop(ctx, command.ID)
	case "rename":
		key := local.Key{Engine: command.Engine, NativeID: command.NativeID}
		if key.Engine == "" || key.NativeID == "" {
			err = errors.New("rename needs engine:native_id")
			break
		}
		c, e := d.sessions.Conversation(ctx, key.Engine+":"+key.NativeID)
		if e != nil {
			err = e
			break
		}
		managedID := ""
		if len(c.Managed) > 0 {
			managedID = c.Managed[len(c.Managed)-1].ID
		}
		err = renameLocalSession(ctx, d.sessions, d.db, managedID, key, command.Name)
		if err == nil && d.bus != nil {
			d.bus.PublishConversations(c.ID, key.Engine+":"+key.NativeID)
		}
		result = struct {
			Title string `json:"title"`
		}{Title: engine.Title(command.Name)}
	case "archive":
		if command.ID == "" && (command.Engine == "" || command.NativeID == "") {
			err = errors.New("archive needs a session ID or engine:native_id")
			break
		}
		result, err = d.sessions.ArchiveLocal(ctx, d.db, command.ID, local.Key{Engine: command.Engine, NativeID: command.NativeID}, command.Archived)
		if command.ID == "" {
			result = struct{}{}
		}
	default:
		err = fmt.Errorf("unsupported cross-machine command: %q", command.Kind)
	}
	if err != nil {
		return "", err.Error()
	}
	var out bytes.Buffer
	if err = json.NewEncoder(&out).Encode(result); err != nil {
		return "", err.Error()
	}
	return out.String(), ""
}

func (d *daemon) createRemoteWorkspace(command store.Command) (struct{}, error) {
	for _, path := range command.Paths {
		if !filepath.IsAbs(path) {
			return struct{}{}, fmt.Errorf("workspace directory must be absolute: %q", path)
		}
	}
	registry, err := workspace.Open(d.sessions.Root())
	if err != nil {
		return struct{}{}, err
	}
	if command.CreateMissing {
		_, err = registry.CreateDirectoriesAndParents(command.Name, command.Paths)
	} else {
		_, err = registry.CreateDirectories(command.Name, command.Paths)
	}
	if err == nil && d.workspaceChanged != nil {
		d.workspaceChanged()
	}
	return struct{}{}, err
}
