//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/fleet"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/AllenXu93/oneAgent/pkg/workspace"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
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
	directoryOnly := c.Workspace == ""
	if directoryOnly && (!req.UseWorkspace || req.Worktree != "" || (c.Kind == "handoff-capture" && req.Machine != d.cfg.Machine)) {
		return nil, errors.New("unregistered directory requires a same-machine handoff")
	}
	readMessages := !directoryOnly || req.MessageRef != ""
	var s session.Session
	var transcript store.Transcript
	var err error
	if c.ID != "" {
		s, err = d.sessions.Get(ctx, c.ID)
		if err == nil && readMessages {
			view := session.ViewChat
			if req.UseWorkspace && req.MessageRef == "" {
				view = session.ViewDefault
			}
			transcript, err = d.sessions.Read(ctx, session.ReadParams{ID: s.ID, View: view})
		}
	} else {
		ref := store.Ref{Machine: d.cfg.Machine, Engine: c.Engine, NativeID: c.NativeID}
		var row store.Session
		row, err = d.db.GetSession(ctx, ref)
		if err == nil {
			s.Engine, s.CWD, s.NativeID = row.Engine, row.CWD, row.NativeID
			if readMessages {
				view := session.ViewChat
				if req.UseWorkspace && req.MessageRef == "" {
					view = session.ViewDefault
				}
				transcript, err = fleet.Read(ctx, d.db, fleet.ReadParams{Ref: ref, View: view})
			}
		}
	}
	if err != nil {
		return nil, err
	}
	if s.CWD != c.CWD || s.NativeID != c.NativeID || s.Engine != c.Engine {
		return nil, errors.New("source session changed")
	}
	var sourceWS workspace.Workspace
	if directoryOnly {
		if _, err := handoff.WorkingDir(s.CWD, ""); err != nil {
			return nil, err
		}
	} else {
		registry, err := workspace.Open(d.sessions.Root())
		if err != nil {
			return nil, err
		}
		if registry.Resolver().ID(s.CWD) != c.Workspace {
			return nil, errors.New("source session or registered workspace changed")
		}
		for _, member := range registry.List() {
			if member.ID == c.Workspace {
				sourceWS = member
				break
			}
		}
	}
	var revPtr *handoff.Revision
	if revision, revErr := handoff.InspectRevision(ctx, s.CWD); revErr == nil {
		revPtr = &revision
	} else if !req.UseWorkspace {
		return nil, revErr
	}
	base := s.ReviewBase
	if base == "" && revPtr != nil {
		base = revPtr.Head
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
	if directoryOnly {
		if c.Kind == "handoff-scan" {
			return handoff.Scope{SourceRevision: revPtr}, nil
		}
		return handoff.CaptureResult{Message: message, SourceRevision: revPtr}, nil
	}
	if req.UseWorkspace {
		dirIdx, sourceRoot := matchWorkspaceDir(sourceWS, s.CWD)
		sourceRemote := workspace.GitRemote(sourceRoot)
		if sourceRemote == "" && revPtr != nil {
			sourceRemote = workspace.GitRemote(s.CWD)
		}
		subdir, err := workspaceRelativeDir(ctx, s.CWD, sourceRoot, revPtr != nil)
		if err != nil {
			return nil, err
		}
		detectedWT, detectedWTPath := "", ""
		var wtRevPtr *handoff.Revision
		if revPtr != nil {
			detectedWT, detectedWTPath = detectSessionWorktree(s.CWD, transcript.Events)
			if detectedWTPath != "" {
				if wtRev, wtErr := handoff.InspectRevision(ctx, detectedWTPath); wtErr == nil {
					wtRevPtr = &wtRev
				}
			}
		}
		if c.Kind == "handoff-scan" {
			scanRev := revPtr
			if wtRevPtr != nil {
				scanRev = wtRevPtr
			}
			return handoff.Scope{
				SourceRevision: scanRev,
				Subdir:         subdir,
				Worktree:       detectedWT,
				WorktreePath:   detectedWTPath,
			}, nil
		}
		effectiveRev := revPtr
		if req.SourceRevision != nil {
			switch {
			case revPtr != nil && *req.SourceRevision == *revPtr:
				effectiveRev = revPtr
			case wtRevPtr != nil && *req.SourceRevision == *wtRevPtr:
				effectiveRev = wtRevPtr
			default:
				return nil, errors.New("source branch or commit changed; reopen the handoff")
			}
		} else if wtRevPtr != nil && req.Worktree != "" && req.Worktree == detectedWT {
			effectiveRev = wtRevPtr
		}
		return handoff.CaptureResult{
			Message:        message,
			Snapshot:       handoff.Snapshot{Subdir: subdir},
			SourceRevision: effectiveRev,
			SourceDirIndex: dirIdx,
			SourceRemote:   sourceRemote,
		}, nil
	}
	if c.Kind == "handoff-capture" {
		if req.Base != base {
			return nil, errors.New("review base changed; refresh the file selection")
		}
		if req.SourceRevision != nil && (revPtr == nil || *req.SourceRevision != *revPtr) {
			return nil, errors.New("source branch or commit changed; refresh the file selection")
		}
		snapshot, err := handoff.Capture(ctx, s.CWD, base, req.Paths)
		return handoff.CaptureResult{Message: message, Snapshot: snapshot, Requirement: requirement, SourceRevision: revPtr, SourceRemote: workspace.GitRemote(s.CWD)}, err
	}
	files, err := handoff.Changes(ctx, s.CWD, base)
	if err != nil {
		return nil, err
	}
	subdir, err := handoff.RelativeDir(ctx, s.CWD)
	if err != nil {
		return nil, err
	}
	return handoff.Scope{UserMessages: refs, Requirement: requirement, Base: base, Paths: files, KnownBaseline: s.ReviewBase != "", SourceRevision: revPtr, Subdir: subdir}, nil
}

// detectSessionWorktree inspects the git repository's worktrees and the source
// session's transcript (newest events first) to detect whether the session is
// actively working in a non-main git worktree (including external worktrees
// created via `git worktree add` inside the session).
func detectSessionWorktree(cwd string, events []engine.Event) (branch, wtPath string) {
	if strings.TrimSpace(cwd) == "" {
		return "", ""
	}
	wts, err := workspace.ListWorktreeRefs(cwd)
	if err != nil || len(wts) <= 1 {
		return "", ""
	}
	canon := func(p string) string {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Clean(real)
		}
		return filepath.Clean(p)
	}
	cwdCanon := canon(cwd)
	mainPath := canon(wts[0].Path)
	// If cwd itself is already inside a non-main worktree, use it directly.
	for _, wt := range wts[1:] {
		if wt.Path == "" {
			continue
		}
		if store.UnderDir(cwdCanon, canon(wt.Path)) && wt.Branch != "" {
			return wt.Branch, wt.Path
		}
	}
	if !store.UnderDir(cwdCanon, mainPath) {
		return "", ""
	}
	isDefaultBranch := func(b string) bool {
		switch strings.ToLower(strings.TrimSpace(b)) {
		case "", "main", "master", "develop", "dev", "head":
			return true
		}
		return false
	}
	type candidate struct {
		branch string
		path   string
		canon  string
	}
	var candidates []candidate
	for _, wt := range wts[1:] {
		if wt.Path == "" || wt.Branch == "" {
			continue
		}
		candidates = append(candidates, candidate{
			branch: wt.Branch,
			path:   wt.Path,
			canon:  canon(wt.Path),
		})
	}
	if len(candidates) == 0 {
		return "", ""
	}
	// Scan events newest-first so the most recently referenced worktree wins.
	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		haystacks := []string{ev.Path, ev.Command, ev.Text, string(ev.Input)}
		for _, h := range haystacks {
			if h == "" {
				continue
			}
			for _, cand := range candidates {
				if strings.Contains(h, cand.path) || (cand.canon != cand.path && strings.Contains(h, cand.canon)) {
					return cand.branch, cand.path
				}
			}
		}
		for _, h := range haystacks {
			if h == "" {
				continue
			}
			for _, cand := range candidates {
				if !isDefaultBranch(cand.branch) && strings.Contains(h, cand.branch) {
					return cand.branch, cand.path
				}
			}
		}
	}
	return "", ""
}

func matchWorkspaceDir(w workspace.Workspace, cwd string) (int, string) {
	dirs := w.Directories()
	bestIdx, bestLen := 0, -1
	bestPath := w.Path
	for i, d := range dirs {
		if d.Path != "" && store.UnderDir(cwd, d.Path) && len(d.Path) > bestLen {
			bestIdx, bestLen, bestPath = i, len(d.Path), d.Path
		}
	}
	if bestLen >= 0 {
		return bestIdx, bestPath
	}
	if cwdRemote := workspace.GitRemote(cwd); cwdRemote != "" {
		for i, d := range dirs {
			if d.Path != "" && workspace.GitRemote(d.Path) == cwdRemote {
				return i, d.Path
			}
		}
	}
	return 0, w.Path
}

func resolveTargetWorkspaceDir(target workspace.Workspace, sourceDirIndex int, sourceRemote string) string {
	dirs := target.Directories()
	if sourceRemote != "" {
		for _, d := range dirs {
			if d.Path != "" && workspace.GitRemote(d.Path) == sourceRemote {
				return d.Path
			}
		}
	}
	if sourceDirIndex >= 0 && sourceDirIndex < len(dirs) && dirs[sourceDirIndex].Path != "" {
		return dirs[sourceDirIndex].Path
	}
	return target.Path
}

func workspaceRelativeDir(ctx context.Context, cwd, wsRoot string, isGit bool) (string, error) {
	if isGit {
		return handoff.RelativeDir(ctx, cwd)
	}
	if wsRoot == "" {
		return "", nil
	}
	rel, err := filepath.Rel(wsRoot, cwd)
	if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) || len(rel) >= 3 && rel[:3] == "../" {
		return "", nil
	}
	return filepath.ToSlash(rel), nil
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
	directoryOnly := r.TargetWorkspace == "" && r.UseWorkspace && r.Source.Machine == d.cfg.Machine && r.Worktree == ""
	if !directoryOnly && (target.ID == "" || (!r.UseWorkspace && target.Kind != workspace.KindGit)) {
		return empty, errors.New("target workspace is not registered")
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
		if directoryOnly {
			rows, _, lookupErr := d.sessions.ListMerged(ctx, d.db, session.ListOptions{
				Refs: []store.Ref{r.Source}, IncludeArchived: true, SkipWorkspaceResolution: true,
			})
			if lookupErr != nil {
				return empty, lookupErr
			}
			if len(rows) != 1 || rows[0].CWD != r.SourceDir {
				return empty, errors.New("source session directory changed; reopen the handoff")
			}
			dir, err = handoff.WorkingDir(r.SourceDir, "")
		} else if !r.UseWorkspace {
			if r.SourceRemote != "" && workspace.GitRemote(target.Path) != r.SourceRemote {
				return empty, errors.New("snapshot source and target have different git remotes")
			}
			dir, err = v.Snapshot.Restore(ctx, target.Path, root)
		} else if r.Source.Machine != d.cfg.Machine {
			baseDir := resolveTargetWorkspaceDir(target, r.SourceDirIndex, r.SourceRemote)
			subdir := r.Subdir
			if r.SourceRemote != workspace.GitRemote(baseDir) {
				subdir = ""
			}
			if r.Worktree != "" {
				var wt string
				wt, err = workspace.CreateWorktreeAt(baseDir, filepath.Join(d.sessions.Root(), "worktrees"), target.ID, target.Name, r.Worktree)
				if err == nil {
					dir, err = handoff.WorkingDir(wt, subdir)
				}
			} else {
				dir, err = handoff.WorkingDir(baseDir, subdir)
			}
		} else {
			if r.Worktree != "" {
				var wt string
				wt, err = workspace.CreateWorktreeAt(r.SourceDir, filepath.Join(d.sessions.Root(), "worktrees"), target.ID, target.Name, r.Worktree)
				if err == nil {
					dir, err = handoff.WorkingDir(wt, r.Subdir)
				}
			} else {
				dir, err = handoff.WorkingDir(r.SourceDir, "")
			}
			if err == nil && registry.Resolver().ID(dir) != target.ID {
				err = errors.New("source working directory no longer belongs to the selected workspace")
			}
		}
		if err != nil {
			return empty, err
		}
		initialContext := v.TaskContext
		if initialContext == "" {
			initialContext = d.initialLinkedTaskContext(ctx, r, dir)
		}
		child, err = d.sessions.Run(ctx, session.RunParams{
			Engine: r.Engine, CWD: dir,
			Settings: session.SessionSettings{Model: r.Model, Effort: r.Effort, Labels: labels, WorkspaceRules: &v.WorkspaceRules},
			Turn:     session.TurnSpec{Prompt: r.Prompt(), RuntimeContext: initialContext},
		})
		if err != nil {
			return empty, err
		}
	}
	return handoff.Child{ID: child.ID, NativeID: child.NativeID, CWD: child.CWD, Status: child.Status}, nil
}
