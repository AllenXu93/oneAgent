//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/fleet"
	"github.com/AllenXu93/oneAgent/handoff"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/workspace"
)

func (d *daemon) handleHandoff(ctx context.Context, c store.Command) (any, error) {
	if c.Kind == "handoff-start" {
		var delivery handoff.Delivery
		if err := json.Unmarshal(c.Handoff, &delivery); err != nil {
			return nil, err
		}
		return d.startReview(ctx, delivery)
	}
	var req handoff.Request
	if len(c.Handoff) > 0 {
		if err := json.Unmarshal(c.Handoff, &req); err != nil {
			return nil, err
		}
	}
	readMessages := !req.UseWorkspace || req.MessageRef != ""
	var s session.Session
	var transcript store.Transcript
	var err error
	if c.ID != "" {
		s, err = d.sessions.Get(ctx, c.ID)
		if err == nil && readMessages {
			transcript, err = d.sessions.Read(ctx, session.ReadParams{ID: s.ID, View: session.ViewChat})
		}
	} else {
		ref := store.Ref{Machine: d.cfg.Machine, Engine: c.Engine, NativeID: c.NativeID}
		var row store.Session
		row, err = d.db.GetSession(ctx, ref)
		if err == nil {
			s.CWD, s.NativeID = row.CWD, row.NativeID
			if readMessages {
				transcript, err = fleet.Read(ctx, d.db, fleet.ReadParams{Ref: ref, View: session.ViewChat})
			}
		}
	}
	if err != nil {
		return nil, err
	}
	registry, err := workspace.Open(d.sessions.Root())
	if err != nil {
		return nil, err
	}
	if s.CWD != c.CWD || s.NativeID != c.NativeID || registry.Resolver().ID(s.CWD) != c.Workspace || c.Workspace == "" {
		return nil, errors.New("source session or registered workspace changed")
	}
	revision, err := handoff.InspectRevision(ctx, s.CWD)
	if err != nil {
		return nil, err
	}
	base := s.ReviewBase
	if base == "" {
		base = revision.Head
	}
	var requirement, message string
	var refs []handoff.MessageRef
	for _, ev := range transcript.Events {
		if ev.Type != engine.TypeUser || ev.Imported || ev.Text == "" {
			continue
		}
		if requirement == "" {
			requirement = ev.Text
		}
		id := handoff.Digest([]byte(ev.Text))
		if req.MessageRef == id {
			message = ev.Text
		}
		if c.Kind == "handoff-scan" {
			preview := []rune(ev.Text)
			refs = append(refs, handoff.MessageRef{ID: id, Preview: string(preview[:min(80, len(preview))])})
		}
	}
	if req.MessageRef != "" && message == "" {
		return nil, errors.New("user message reference is not present in the source session")
	}
	if len(refs) > 20 {
		refs = refs[len(refs)-20:]
	}
	if req.UseWorkspace {
		subdir, err := handoff.RelativeDir(ctx, s.CWD)
		if err != nil {
			return nil, err
		}
		if c.Kind == "handoff-scan" {
			return handoff.Scope{SourceRevision: &revision, Subdir: subdir}, nil
		}
		if req.SourceRevision != nil && *req.SourceRevision != revision {
			return nil, errors.New("source branch or commit changed; reopen the handoff")
		}
		return handoff.CaptureResult{Message: message, Snapshot: handoff.Snapshot{Subdir: subdir}, SourceRevision: &revision}, nil
	}
	if c.Kind == "handoff-capture" {
		if req.Base != base {
			return nil, errors.New("review base changed; refresh the file selection")
		}
		if req.SourceRevision != nil && *req.SourceRevision != revision {
			return nil, errors.New("source branch or commit changed; refresh the file selection")
		}
		snapshot, err := handoff.Capture(ctx, s.CWD, base, req.Paths)
		return handoff.CaptureResult{Message: message, Snapshot: snapshot, Requirement: requirement, SourceRevision: &revision}, err
	}
	files, err := handoff.Changes(ctx, s.CWD, base)
	if err != nil {
		return nil, err
	}
	subdir, err := handoff.RelativeDir(ctx, s.CWD)
	if err != nil {
		return nil, err
	}
	return handoff.Scope{UserMessages: refs, Requirement: requirement, Base: base, Paths: files, KnownBaseline: s.ReviewBase != "", SourceRevision: &revision, Subdir: subdir}, nil
}
func (d *daemon) startReview(ctx context.Context, v handoff.Delivery) (handoff.Child, error) {
	r := v.Record
	var empty handoff.Child
	if !handoff.ValidID(r.ID) || r.Machine != d.cfg.Machine || r.Base != v.Snapshot.Base || r.Tree != v.Snapshot.Tree {
		return empty, errors.New("invalid handoff target")
	}
	registry, err := workspace.Open(d.sessions.Root())
	if err != nil {
		return empty, err
	}
	var target workspace.Workspace
	for _, member := range registry.List() {
		if member.ID == r.TargetWorkspace {
			target = member
			break
		}
	}
	if target.Kind != workspace.KindGit {
		return empty, errors.New("target git workspace is not registered")
	}
	root := registry.HandoffRoot(r.TargetWorkspace)
	if err = os.MkdirAll(root, 0700); err != nil {
		return empty, err
	}
	lock, err := os.OpenFile(filepath.Join(root, r.ID+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return empty, err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return empty, errors.New("this handoff is already being started; retry")
	}
	labels := map[string]string{"oneagent.handoff": r.ID}
	prior, err := d.sessions.List(ctx, session.ListOptions{Labels: labels})
	if err != nil {
		return empty, err
	}
	var child session.Session
	if len(prior) > 0 {
		child = prior[0]
	} else {
		var dir string
		if !r.UseWorkspace {
			dir, err = v.Snapshot.Restore(ctx, target.Path, root)
		} else if r.Source.Machine != d.cfg.Machine {
			dir, err = handoff.WorkingDir(target.Path, r.Subdir)
		} else {
			dir, err = handoff.WorkingDir(r.SourceDir, "")
			if err == nil && registry.Resolver().ID(dir) != target.ID {
				err = errors.New("source working directory no longer belongs to the selected workspace")
			}
		}
		if err != nil {
			return empty, err
		}
		child, err = d.sessions.Run(ctx, session.RunParams{
			Engine: r.Engine, CWD: dir,
			Settings: session.SessionSettings{Model: r.Model, Effort: r.Effort, Labels: labels, WorkspaceRules: &v.WorkspaceRules},
			Turn:     session.TurnSpec{Prompt: r.Prompt()},
		})
		if err != nil {
			return empty, err
		}
	}
	return handoff.Child{ID: child.ID, NativeID: child.NativeID, CWD: child.CWD, Status: child.Status}, nil
}
