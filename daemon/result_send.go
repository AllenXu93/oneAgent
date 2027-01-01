//go:build darwin || linux

package daemon

import (
	"context"
	"crypto/rand"
	"errors"
	"path/filepath"
	"strings"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

func (d *daemon) commandImages(ctx context.Context, command *store.Command, source store.ImageUploadSource) error {
	if len(command.AttachmentIDs) == 0 {
		return nil
	}
	if source == nil || len(command.Images) > 0 || len(command.AttachmentIDs) > turnresult.MaxImages ||
		!turnresult.ValidID(command.AttachmentOwner) || !turnresult.ValidID(command.RequestKey) ||
		(command.Kind != "run" && command.Kind != "send_attachment") {
		return turnresult.ErrInvalid
	}
	for _, id := range command.AttachmentIDs {
		if !strings.HasPrefix(id, "up_") || !turnresult.ValidID(id) {
			return turnresult.ErrInvalid
		}
		content, err := source.GetImageUpload(ctx, d.cfg.Machine, command.AttachmentOwner, id)
		if err != nil {
			return err
		}
		mime, err := turnresult.ImageType(content.Data)
		if err != nil || "up_"+turnresult.Digest(content.Data) != id {
			return turnresult.ErrUpload
		}
		path, err := engine.SaveImage(content.Data, mime)
		if err != nil {
			return err
		}
		command.Images = append(command.Images, path)
	}
	if strings.TrimSpace(command.Prompt) == "" {
		command.Prompt = engine.ImageOnlyPrompt
	}
	if strings.TrimSpace(command.Text) == "" {
		command.Text = engine.ImageOnlyPrompt
	}
	return nil
}

func (d *daemon) sendToNative(ctx context.Context, command store.Command) (session.SendResult, error) {
	var out session.SendResult
	if command.Engine == "" || command.NativeID == "" || (command.Kind == "send_attachment" && len(command.AttachmentIDs) == 0) {
		return out, turnresult.ErrInvalid
	}
	ref := store.Ref{Engine: command.Engine, NativeID: command.NativeID}
	row, err := d.db.GetSession(ctx, ref)
	if err != nil || row.Archived || row.Owner != "" || d.cfg.Excluded(row.CWD) {
		return out, turnresult.ErrNotFound
	}
	// Collector status may still point to an older run immediately after adoption.
	conversation, err := resolveConversation(ctx, d.sessions, d.db, row.Engine+":"+row.NativeID)
	if err != nil {
		return out, err
	}
	if len(conversation.Managed) > 0 {
		row.ManagedID = conversation.Managed[len(conversation.Managed)-1].ID
	}
	var stopped bool
	if row.ManagedID != "" {
		out, err = d.sessions.Send(ctx, session.SendParams{
			ID: row.ManagedID, Turn: session.TurnSpec{Prompt: command.Text, Images: command.Images, RuntimeContext: command.TaskContext, ServiceTier: command.ServiceTier},
			Change: changeOf(command.Model, command.Effort), QueueOnly: command.Queue,
		})
		stopped = errors.Is(err, session.ErrStopped)
		if !stopped && !errors.Is(err, session.ErrNotFound) {
			return out, err
		}
	}
	if row.CWD == "" {
		return out, errors.New("target session has no working directory")
	}
	params := session.RunParams{
		Engine: row.Engine, CWD: row.CWD, Resume: row.NativeID, Force: row.ManagedID != "" || row.Engine == "codex",
		AcceptOnLaunch: command.RequestKey != "",
		Settings:       session.SessionSettings{Model: command.Model, Effort: command.Effort},
		Turn:           session.TurnSpec{Prompt: command.Text, Images: command.Images, RuntimeContext: command.TaskContext, ServiceTier: command.ServiceTier},
	}
	var run session.Session
	if stopped {
		run, err = d.sessions.ResumeStopped(ctx, row.ManagedID, params)
	} else {
		run, err = d.sessions.Run(ctx, params)
	}
	return session.SendResult{Mode: "started", TurnID: run.TurnID}, err
}

func (f *Fleet) uploadDesktopImages(ctx context.Context, machine string, command *store.Command, requestID string) error {
	command.RequestKey = requestID
	if len(command.Images) == 0 {
		return nil
	}
	client, ok := f.remoteClient().(resultBackend)
	if !ok {
		return f.remoteUnavailable("上传图片")
	}
	if len(command.Images) > turnresult.MaxImages {
		return turnresult.ErrUpload
	}
	for _, path := range command.Images {
		if !filepath.IsAbs(path) {
			return turnresult.ErrInvalid
		}
		data, err := readResultFile(filepath.Dir(path), filepath.Base(path), turnresult.MaxImage)
		if err != nil {
			return err
		}
		mime, err := turnresult.ImageType(data)
		if err != nil {
			return err
		}
		id, err := client.UploadImage(ctx, turnresult.Upload{Machine: machine, MIME: mime, Data: data})
		if err != nil {
			return err
		}
		command.AttachmentIDs = append(command.AttachmentIDs, id)
	}
	if requestID == "" {
		requestID = rand.Text()
	}
	command.Images = nil
	command.RequestKey = requestID
	return nil
}

// Desktop attachments were explicitly selected on this machine. Keep an
// immutable copy when possible so history doesn't depend on the original.
func cacheDesktopImages(paths []string) []string {
	var out []string
	for _, path := range paths {
		cached := path
		if filepath.IsAbs(path) {
			data, err := readResultFile(filepath.Dir(path), filepath.Base(path), turnresult.MaxImage)
			if err == nil {
				if mime, err := turnresult.ImageType(data); err == nil {
					if saved, err := engine.SaveImage(data, mime); err == nil {
						cached = saved
					}
				}
			}
		}
		out = append(out, cached)
	}
	return out
}
