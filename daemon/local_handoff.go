//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// Older gateways reject directory-only handoffs before dispatch. Never retry
// a transport failure locally: the gateway may already have published it.
func (f *Fleet) legacyDirectory(route fleetRoute, err error) bool {
	return f.links != nil && route.machine == f.cfg.Machine && gatewayclient.IsStatus(err, http.StatusBadRequest) &&
		err.Error() == "handoff requires a session in a registered workspace"
}

type localLinks struct {
	docs    *handoff.Directory
	start   func(context.Context, handoff.Delivery) (handoff.Child, error)
	mu      sync.Mutex
	changed context.Context
	wake    context.CancelFunc
	version int
}

func (d *daemon) openLocalLinks() *localLinks {
	docs, err := handoff.OpenDirectory(filepath.Join(d.sessions.Root(), "local-handoffs"))
	if err != nil {
		return nil
	}
	l := &localLinks{docs: docs, start: d.startReview}
	l.changed, l.wake = context.WithCancel(context.Background())
	return l
}

func directoryScope(ctx context.Context, route fleetRoute) (handoff.ReviewScope, error) {
	var scope handoff.ReviewScope
	dir, err := handoff.WorkingDir(route.cwd, "")
	if err != nil {
		return scope, err
	}
	scope.Targets = []store.WorkspaceRef{{Machine: route.machine, Path: dir}}
	if rev, err := handoff.InspectRevision(ctx, dir); err == nil {
		scope.SourceRevision = &rev
	}
	return scope, nil
}

func (l *localLinks) publish(ctx context.Context, ref store.Ref, route fleetRoute, req handoff.Request, requirement string) (handoff.Record, error) {
	var empty handoff.Record
	if req.Engine == "" || req.MessageRef != "" || req.Base != "" || len(req.Paths) != 0 || req.Worktree != "" {
		return empty, errors.New("本机关联仅支持在当前目录发送新消息")
	}
	if err := session.CheckText(req.Instruction); err != nil {
		return empty, err
	}
	scope, err := directoryScope(ctx, route)
	if err != nil {
		return empty, err
	}
	if req.SourceRevision != nil && (scope.SourceRevision == nil || *req.SourceRevision != *scope.SourceRevision) {
		return empty, errors.New("来源分支或提交已变更，请重新打开关联对话")
	}
	req.SourceRevision = scope.SourceRevision
	return handoff.Publish(ctx, l.docs, handoff.Record{Request: req, Requirement: requirement, Source: ref, SourceDir: route.cwd}, handoff.Snapshot{})
}

func (f *Fleet) launchReview(ctx context.Context, b reviewBackend, id string) error {
	l := f.links
	if l == nil || !handoff.ValidID(id) {
		_, err := b.StartReview(ctx, id)
		return err
	}
	rec, err := handoff.Load(ctx, l.docs, id)
	if errors.Is(err, fs.ErrNotExist) {
		_, err = b.StartReview(ctx, id)
		return err
	}
	if err != nil {
		return err
	}
	_, err = f.launchLocalReview(ctx, rec)
	return err
}

func (f *Fleet) launchLocalReview(ctx context.Context, rec handoff.Record) (string, error) {
	l := f.links
	child, err := l.start(ctx, handoff.Delivery{Record: rec})
	if err != nil {
		return "", err
	}
	child.Status, child.NativeID = "", ""
	receipt, err := json.Marshal(child)
	if err != nil {
		return "", err
	}
	if err = l.docs.PutHandoff(ctx, "child", rec.ID, receipt); err != nil {
		return "", err
	}
	l.mu.Lock()
	l.version++
	l.wake()
	l.changed, l.wake = context.WithCancel(context.Background())
	l.mu.Unlock()
	f.invalidateLocalRows()
	f.bus.PublishList()
	return child.ID, nil
}

func (l *localLinks) localFeed(ctx context.Context, after string) (handoff.Feed, error) {
	l.mu.Lock()
	changed, revision := l.changed, "local:"+strconv.Itoa(l.version)
	l.mu.Unlock()
	if after != revision {
		return handoff.Feed{Revision: revision, Tasks: l.tasks(ctx)}, nil
	}
	select {
	case <-ctx.Done():
		return handoff.Feed{}, ctx.Err()
	case <-changed.Done():
		return l.localFeed(ctx, "")
	case <-time.After(20 * time.Second):
		return handoff.Feed{Revision: revision}, nil
	}
}

func (l *localLinks) tasks(ctx context.Context) []handoff.Task {
	ids, _ := l.docs.ListHandoffs(ctx, "record")
	var tasks []handoff.Task
	for _, id := range ids {
		data, err := l.docs.GetHandoff(ctx, "child", id)
		var child handoff.Child
		if err != nil || json.Unmarshal(data, &child) != nil {
			continue
		}
		if rec, err := handoff.Load(ctx, l.docs, id); err == nil {
			tasks = append(tasks, handoff.Task{Record: rec, Child: &child})
		}
	}
	return tasks
}

func (f *Fleet) reviewFeed(ctx context.Context, b reviewBackend, after string) (handoff.Feed, error) {
	l := f.links
	if l == nil {
		return b.ReviewFeed(ctx, "", after)
	}
	for {
		l.mu.Lock()
		changed, version := l.changed, strconv.Itoa(l.version)
		l.mu.Unlock()
		remote, local, _ := strings.Cut(after, ":")
		if local != version {
			remote = ""
		}
		poll, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(changed, cancel)
		page, err := b.ReviewFeed(poll, "", remote)
		stop()
		cancel()
		if changed.Err() != nil && ctx.Err() == nil {
			continue
		}
		if err == nil {
			page.Revision += ":" + version
			if page.Tasks != nil {
				page.Tasks = append(page.Tasks, l.tasks(ctx)...)
			}
		}
		return page, err
	}
}
