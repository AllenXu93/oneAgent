//go:build darwin || linux

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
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
		output, failure := d.execute(ctx, payload)
		if err = source.Finish(ctx, id, output, failure); err != nil {
			return err
		}
	}
}

// execute returns the command's result as the JSON the matching local command prints.
func (d *daemon) execute(ctx context.Context, payload []byte) (output, failure string) {
	var command store.Command
	if err := json.Unmarshal(payload, &command); err != nil {
		return "", err.Error()
	}
	if command.Version > store.CommandVersion {
		return "", fmt.Sprintf("command version %d is newer than this oneagent supports (%d)", command.Version, store.CommandVersion)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var result any
	var err error
	switch command.Kind {
	case "run":
		if command.CWD == "" && command.Workspace == "" && command.CreateWorkspace == "" {
			err = errors.New("cross-machine run needs --cwd or --workspace")
			break
		}
		result, err = d.sessions.Run(ctx, session.RunParams{
			Engine: command.Engine, CWD: command.CWD, Resume: command.Resume, Fork: command.Fork,
			Force: command.Force, Name: command.Name, Workspace: command.Workspace,
			CreateWorkspace: command.CreateWorkspace, Worktree: command.Worktree,
			Settings: session.SessionSettings{Model: command.Model, Effort: command.Effort},
			Turn:     session.TurnSpec{Prompt: command.Prompt},
		})
	case "send":
		send := session.SendParams{ID: command.ID, Turn: session.TurnSpec{Prompt: command.Text}}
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
	case "compact":
		result, err = d.sessions.Compact(ctx, command.ID)
	case "stop":
		result, err = d.sessions.Stop(ctx, command.ID)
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
