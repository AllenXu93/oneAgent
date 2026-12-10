//go:build darwin || linux

package daemon

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/fleet"
	"github.com/AllenXu93/oneAgent/gatewayclient"
	"github.com/AllenXu93/oneAgent/handoff"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

const taskContextCacheTTL = 5 * time.Second

type taskFeedCache struct {
	mu      sync.Mutex
	tasks   []handoff.Task
	fetched time.Time
}

func (d *daemon) invalidateTaskContext() {
	d.taskFeed.mu.Lock()
	d.taskFeed.fetched = time.Time{}
	d.taskFeed.mu.Unlock()
}

func (d *daemon) taskContextFor(ctx context.Context, machine, engineName, nativeID, managedID, cwd string) string {
	tasks := d.cachedReviewTasks(ctx)
	if len(tasks) == 0 {
		return ""
	}
	return d.buildLocalTaskContext(ctx, tasks, machine, engineName, nativeID, managedID, cwd)
}

func (d *daemon) allKnownSessions(ctx context.Context) []store.Session {
	var sessions []store.Session
	if d.db != nil {
		if list, err := d.db.ListSessions(ctx, "", 0); err == nil {
			sessions = append(sessions, list...)
		}
	}
	if d.fleet != nil {
		if remote, err := d.fleet.cachedRemote(); err == nil && len(remote) > 0 {
			seen := make(map[store.Ref]bool, len(sessions))
			for _, s := range sessions {
				seen[s.Ref] = true
			}
			for _, s := range remote {
				if !seen[s.Ref] {
					sessions = append(sessions, s)
				}
			}
		}
	}
	return sessions
}

func (d *daemon) buildLocalTaskContext(ctx context.Context, tasks []handoff.Task, machine, engineName, nativeID, managedID, cwd string) string {
	return handoff.BuildTaskContext(handoff.TaskContextInput{
		Tasks:     tasks,
		Sessions:  d.allKnownSessions(ctx),
		Self:      store.Ref{Machine: machine, Engine: engineName, NativeID: nativeID},
		ManagedID: managedID,
		CWD:       cwd,
		SourceSummary: func(source store.Ref) string {
			return d.sourceSummaryFor(ctx, source)
		},
		ReadCommand: func(source store.Ref) string {
			return handoff.SourceReadCommand(source, machine)
		},
	})
}

func (d *daemon) sourceSummaryFor(ctx context.Context, source store.Ref) string {
	if source.NativeID == "" {
		return ""
	}
	if source.Machine == d.cfg.Machine && d.db != nil {
		if items, _, err := d.db.CollectedEvents(ctx, source); err == nil && len(items) > 0 {
			events := make([]engine.Event, len(items))
			for i, item := range items {
				events[i] = item.Event
			}
			return handoff.SummarizeTranscript(events, 0)
		}
	}
	if d.fleet != nil {
		if client := d.fleet.remoteClient(); client != nil {
			qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			if t, err := client.Read(qctx, fleet.ReadParams{Ref: source, View: session.ViewChat, Tail: 80}); err == nil && len(t.Events) > 0 {
				return handoff.SummarizeTranscript(t.Events, 0)
			}
		}
	}
	return ""
}

func (d *daemon) reviewReader() reviewBackend {
	if d.fleet != nil {
		if b, ok := d.fleet.remoteClient().(reviewBackend); ok {
			return b
		}
	}
	opts := gatewayclient.Options{URL: d.cfg.Upload.URL, Token: d.cfg.Upload.Token, CA: d.cfg.Upload.CA}
	if d.cfg.RemoteEnabled() && d.cfg.Remote.Token != "" {
		opts = gatewayclient.Options{URL: d.cfg.Remote.URL, Token: d.cfg.Remote.Token, CA: d.cfg.Remote.CA}
	}
	if opts.URL == "" || opts.Token == "" {
		return nil
	}
	client, err := gatewayclient.Open(opts)
	if err != nil {
		return nil
	}
	return client
}

func (d *daemon) cachedReviewTasks(ctx context.Context) []handoff.Task {
	d.taskFeed.mu.Lock()
	if !d.taskFeed.fetched.IsZero() && time.Since(d.taskFeed.fetched) < taskContextCacheTTL {
		out := slices.Clone(d.taskFeed.tasks)
		d.taskFeed.mu.Unlock()
		return out
	}
	d.taskFeed.mu.Unlock()

	client := d.reviewReader()
	if client == nil {
		return nil
	}
	qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	feed, err := client.ReviewFeed(qctx, "", "")
	if err != nil {
		if d.log != nil {
			fmt.Fprintln(d.log, "task context review feed:", err)
		}
		d.taskFeed.mu.Lock()
		out := slices.Clone(d.taskFeed.tasks)
		d.taskFeed.mu.Unlock()
		return out
	}
	d.taskFeed.mu.Lock()
	d.taskFeed.tasks = feed.Tasks
	d.taskFeed.fetched = time.Now()
	d.taskFeed.mu.Unlock()
	return feed.Tasks
}

// buildTaskContext keeps unit tests and callers on a single shared formatter.
func buildTaskContext(tasks []handoff.Task, sessions []store.Session, machine, engineName, nativeID, managedID, cwd string) string {
	return handoff.BuildTaskContext(handoff.TaskContextInput{
		Tasks:     tasks,
		Sessions:  sessions,
		Self:      store.Ref{Machine: machine, Engine: engineName, NativeID: nativeID},
		ManagedID: managedID,
		CWD:       cwd,
		ReadCommand: func(source store.Ref) string {
			return handoff.SourceReadCommand(source, machine)
		},
	})
}

// initialLinkedTaskContext is the fallback when talking to an older gateway
// that did not push TaskContext inside handoff.Delivery.
func (d *daemon) initialLinkedTaskContext(ctx context.Context, r handoff.Record, cwd string) string {
	tasks := append(slices.Clone(d.cachedReviewTasks(ctx)), handoff.Task{
		Record: r,
		Child:  &handoff.Child{ID: "__pending_child__"},
	})
	return d.buildLocalTaskContext(ctx, tasks, r.Machine, r.Engine, "", "__pending_child__", cwd)
}
