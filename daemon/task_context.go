//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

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

func (d *daemon) taskContextFor(ctx context.Context, machine, engineName, nativeID, managedID, cwd string) string {
	tasks := d.cachedReviewTasks(ctx)
	if len(tasks) == 0 {
		return ""
	}
	var sessions []store.Session
	if d.db != nil {
		if list, err := d.db.ListSessions(ctx, "", 0); err == nil {
			sessions = list
		}
	}
	return buildTaskContext(tasks, sessions, machine, engineName, nativeID, managedID, cwd)
}

func (d *daemon) cachedReviewTasks(ctx context.Context) []handoff.Task {
	d.taskFeed.mu.Lock()
	if !d.taskFeed.fetched.IsZero() && time.Since(d.taskFeed.fetched) < taskContextCacheTTL {
		out := slices.Clone(d.taskFeed.tasks)
		d.taskFeed.mu.Unlock()
		return out
	}
	d.taskFeed.mu.Unlock()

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
	qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	feed, err := client.ReviewFeed(qctx, "", "")
	if err != nil {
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

// buildTaskContext formats a compact, deterministic reference block listing all
// peer sessions in the same task group so the model can read their transcripts
// on demand without pasting full conversation histories.
func buildTaskContext(tasks []handoff.Task, sessions []store.Session, machine, engineName, nativeID, managedID, cwd string) string {
	if len(tasks) == 0 {
		return ""
	}
	byNative := map[store.Ref]store.Session{}
	byManaged := map[[3]string]store.Session{}
	for _, s := range sessions {
		if s.NativeID != "" {
			byNative[s.Ref] = s
		}
		if s.ManagedID != "" {
			byManaged[[3]string{s.Machine, s.Engine, s.ManagedID}] = s
		}
	}

	parents := map[store.Ref]store.Ref{}
	childRefOf := func(task handoff.Task) store.Ref {
		if task.Child == nil {
			return store.Ref{}
		}
		if task.Child.NativeID != "" {
			return store.Ref{Machine: task.Machine, Engine: task.Engine, NativeID: task.Child.NativeID}
		}
		if s, ok := byManaged[[3]string{task.Machine, task.Engine, task.Child.ID}]; ok && s.NativeID != "" {
			return s.Ref
		}
		if task.Child.ID != "" {
			return store.Ref{Machine: task.Machine, Engine: task.Engine, NativeID: task.Child.ID}
		}
		return store.Ref{}
	}
	for _, task := range tasks {
		child := childRefOf(task)
		if child.NativeID != "" && child != task.Source {
			parents[child] = task.Source
		}
	}
	rootOf := func(ref store.Ref) store.Ref {
		cur := ref
		for hops := 0; hops < len(parents); hops++ {
			p, ok := parents[cur]
			if !ok {
				break
			}
			cur = p
		}
		return cur
	}

	selfNative := store.Ref{Machine: machine, Engine: engineName, NativeID: nativeID}
	selfManaged := store.Ref{Machine: machine, Engine: engineName, NativeID: managedID}
	var targetRoot store.Ref
	var source store.Ref
	for _, task := range tasks {
		root := rootOf(task.Source)
		child := childRefOf(task)
		if (nativeID != "" && child == selfNative) ||
			(managedID != "" && task.Child != nil && task.Machine == machine && task.Engine == engineName && task.Child.ID == managedID) ||
			(managedID != "" && child == selfManaged) {
			targetRoot = root
			if task.UseWorkspace && !task.OmitRequirement && task.Source != child {
				source = task.Source
			}
			break
		}
		if nativeID != "" && task.Source == selfNative {
			targetRoot = root
		}
	}
	if targetRoot.NativeID == "" {
		return ""
	}

	type peer struct {
		id     string
		cli    string
		model  string
		status string
		title  string
	}
	seen := map[string]bool{}
	var peers []peer
	addRef := func(ref store.Ref, fallbackTitle string) {
		if ref.NativeID == "" {
			return
		}
		if (nativeID != "" && ref == selfNative) || (managedID != "" && ref == selfManaged) {
			return
		}
		id := ref.String()
		if seen[id] {
			return
		}
		seen[id] = true
		p := peer{id: id, cli: ref.Engine, title: fallbackTitle}
		if s, ok := byNative[ref]; ok {
			p.model, p.status = s.Model, s.Status
			if strings.TrimSpace(s.Title) != "" {
				p.title = strings.TrimSpace(s.Title)
			}
		} else if s, ok := byManaged[[3]string{ref.Machine, ref.Engine, ref.NativeID}]; ok {
			if s.NativeID != "" {
				p.id = s.Ref.String()
			}
			p.model, p.status = s.Model, s.Status
			if strings.TrimSpace(s.Title) != "" {
				p.title = strings.TrimSpace(s.Title)
			}
		}
		peers = append(peers, p)
	}

	addRef(targetRoot, "")
	for _, task := range tasks {
		if rootOf(task.Source) != targetRoot {
			continue
		}
		addRef(task.Source, "")
		if child := childRefOf(task); child.NativeID != "" {
			firstLine, _, _ := strings.Cut(strings.TrimSpace(task.Instruction), "\n")
			addRef(child, firstLine)
		}
	}
	if len(peers) == 0 {
		return ""
	}
	readSource := ""
	if source.NativeID != "" {
		readSource = sourceReadCommand(source, machine)
	}
	return formatTaskContext(targetRoot.String(), cwd, readSource, func() []string {
		lines := make([]string, 0, len(peers))
		for _, p := range peers {
			var parts []string
			parts = append(parts, "id="+p.id, "cli="+p.cli)
			if p.model != "" {
				parts = append(parts, "model="+p.model)
			}
			if p.status != "" {
				parts = append(parts, "status="+p.status)
			}
			if p.title != "" {
				title := []rune(p.title)
				if len(title) > 48 {
					p.title = string(title[:48]) + "…"
				}
				parts = append(parts, fmt.Sprintf("title=%q", p.title))
			}
			lines = append(lines, "- "+strings.Join(parts, " "))
		}
		return lines
	}())
}

func sourceReadCommand(source store.Ref, machine string) string {
	const tail = 120
	var body []byte
	route := "/conversation/read"
	if source.Machine == machine {
		body, _ = json.Marshal(ConversationRead{ID: source.Engine + ":" + source.NativeID, View: session.ViewChat, Tail: tail})
	} else {
		route = "/fleet/read"
		body, _ = json.Marshal(map[string]any{"key": remoteKey(source.Machine, source.Engine, source.NativeID), "tail": tail})
	}
	return fmt.Sprintf(`curl -fsS --max-time 20 --unix-socket "$(cat "$%s/socket-root")/daemon.sock" -H 'Content-Type: application/json' --data '%s' http://localhost%s`,
		session.StateDirEnv, strings.ReplaceAll(string(body), "'", `'\''`), route)
}

func formatTaskContext(taskRoot, cwd, readSource string, peerLines []string) string {
	var b strings.Builder
	b.WriteString("[oneAgent Task Group]\n")
	if taskRoot != "" {
		b.WriteString("task_root: " + taskRoot + "\n")
	}
	if cwd != "" {
		b.WriteString("cwd: " + cwd + "\n")
	}
	b.WriteString("peers:\n")
	for _, line := range peerLines {
		b.WriteString(line + "\n")
	}
	if readSource != "" {
		fmt.Fprintf(&b, "请先读取来源会话（运行 `%s`），从最近与当前任务相关的对话中找出最新的文档链接、PR/MR 链接和结论，再处理这条消息。", readSource)
	} else {
		b.WriteString("hint: 当用户提到同任务组其他 Agent 的分析、结论或建议时，可用 `oneagent session read --chat <id>` 按需读取对应会话原文。")
	}
	return b.String()
}

// initialLinkedTaskContext builds the opening task-group context for a newly
// created linked child session, ensuring turn 1 already knows its source peer
// even before the child receipt is stored on the gateway.
func (d *daemon) initialLinkedTaskContext(ctx context.Context, r handoff.Record, cwd string) string {
	tasks := append(slices.Clone(d.cachedReviewTasks(ctx)), handoff.Task{
		Record: r,
		Child:  &handoff.Child{ID: "__pending_child__"},
	})
	var sessions []store.Session
	if d.db != nil {
		if list, err := d.db.ListSessions(ctx, "", 0); err == nil {
			sessions = list
		}
	}
	return buildTaskContext(tasks, sessions, r.Machine, r.Engine, "", "__pending_child__", cwd)
}
