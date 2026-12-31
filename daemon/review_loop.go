//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/testwait"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

const reviewFixLimit = 3

// Only the daemon schedules turns. The two agents never subscribe to each
// other's generic completion notifications.
type reviewLoop struct {
	ID, Source, Reviewer, Engine string
	SourceTurn, ReviewerTurn     string
	Phase, Reason                string
	Fixes, Budget, Attempt       int
	Timeline                     []daemonapi.ReviewEvent `json:"timeline,omitempty"`
}

type reviewSummary struct{ status, revision string }

func (r *reviewLoop) note(kind string, reply bool, at time.Time) {
	id, turn := r.Source, r.SourceTurn
	if r.Phase == "reviewing" {
		id, turn = r.Reviewer, r.ReviewerTurn
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	r.Timeline = append(r.Timeline, daemonapi.ReviewEvent{At: at, Kind: kind, ManagedID: id, TurnID: turn, Reply: reply, Reason: r.Reason})
}

func (r reviewLoop) running() bool {
	return r.Phase == "waiting" || r.Phase == "reviewing" || r.Phase == "fixing"
}

func (r reviewLoop) status() string {
	state := map[string]string{"waiting": "等待实现完成", "reviewing": "评审中", "fixing": "修复中", "passed": "已通过", "paused": "已暂停", "stopped": "已停止"}[r.Phase]
	text := fmt.Sprintf("自动评审 · %s · 已发起 %d 轮修复", state, r.Fixes)
	if r.Engine != "" {
		text += " · " + r.Engine
	}
	if r.Reason != "" {
		text += " · " + r.Reason
	}
	return text
}

type reviewOp struct {
	ctx    context.Context
	action ReviewAction
	reply  chan reviewReply
}
type reviewReply struct {
	result ReviewResult
	err    error
}

func (f *Fleet) controlReviewLoop(ctx context.Context, p ReviewAction) (ReviewResult, error) {
	if f.reviewOps == nil || f.links == nil {
		return ReviewResult{}, errors.New("本机自动评审服务不可用")
	}
	op := reviewOp{ctx, p, make(chan reviewReply, 1)}
	select {
	case <-ctx.Done():
		return ReviewResult{}, ctx.Err()
	case <-f.reviewDone:
		return ReviewResult{}, context.Canceled
	case f.reviewOps <- op:
	}
	select {
	case <-ctx.Done():
		return ReviewResult{}, ctx.Err()
	case reply := <-op.reply:
		return reply.result, reply.err
	}
}

// One writer serializes stop/resume with delivery. Publish immutable summaries
// for sidebar readers only after the new state is durable.
type reviewCoordinator struct {
	fleet *Fleet
	path  string
	loops map[string]reviewLoop
}

func (c *reviewCoordinator) publish() {
	statuses := make(map[string]reviewSummary)
	for _, r := range c.loops {
		summary := reviewSummary{status: r.status()}
		if len(r.Timeline) > 0 {
			summary.revision = fmt.Sprintf("%s/%d", r.ID, len(r.Timeline))
		}
		statuses[r.Source] = summary
		if r.Reviewer != "" {
			statuses[r.Reviewer] = reviewSummary{status: summary.status}
		}
	}
	c.fleet.reviewStatuses.Store(&statuses)
	c.fleet.bus.PublishList()
}

func (c *reviewCoordinator) save(r reviewLoop) error {
	next := maps.Clone(c.loops)
	next[r.Source] = r
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err = os.WriteFile(c.path+".tmp", data, 0600); err != nil {
		return err
	}
	if err = os.Rename(c.path+".tmp", c.path); err != nil {
		return err
	}
	c.loops = next
	c.publish()
	return nil
}

func (c *reviewCoordinator) load() error {
	data, err := os.ReadFile(c.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var loops map[string]reviewLoop
	if err := json.Unmarshal(data, &loops); err != nil {
		return err
	}
	if loops == nil {
		return errors.New("自动评审记录为空")
	}
	c.loops = loops
	return nil
}

func (f *Fleet) runReviewLoops(ctx context.Context) {
	defer close(f.reviewDone)
	if f.links == nil {
		return
	}
	c := reviewCoordinator{fleet: f, path: filepath.Join(f.manager.Root(), "review-loops.json"), loops: map[string]reviewLoop{}}
	var pending *reviewLoop
	retry := time.Second
	loadErr := c.load()
	_, wake, stop := f.bus.Subscribe()
	defer stop()
	if loadErr == nil {
		c.publish()
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	// Coalesce journal bursts. The fallback also reconciles a missed notice.
	scheduled := true
	for {
		select {
		case <-ctx.Done():
			return
		case op := <-f.reviewOps:
			if loadErr != nil {
				op.reply <- reviewReply{err: loadErr}
				continue
			}
			result, err := c.command(op.ctx, op.action)
			op.reply <- reviewReply{result, err}
		case <-wake:
			if !scheduled {
				timer.Reset(300 * time.Millisecond)
				scheduled = true
			}
		case <-timer.C:
			scheduled = false
			timer.Reset(time.Minute)
			if loadErr != nil {
				if pending != nil {
					// The turn has already been sent. Retry only the durable
					// checkpoint, never advance the previous state again.
					loadErr = c.save(*pending)
					if loadErr != nil {
						loadErr = fmt.Errorf("保存自动评审进度失败：%w", loadErr)
					}
				} else {
					loadErr = c.load()
					if loadErr == nil {
						c.publish()
					}
				}
				if loadErr != nil {
					timer.Reset(testwait.Period(retry))
					scheduled = true
					retry = min(2*retry, 15*time.Second)
					continue
				}
				pending = nil
				retry = time.Second
			}
			for _, r := range c.loops {
				if !r.running() || ctx.Err() != nil {
					continue
				}
				before := r.Phase
				if err := c.advance(ctx, &r); err != nil {
					if ctx.Err() != nil {
						return
					}
					r.Reason = err.Error()
					r.note("paused", r.Phase != "waiting", time.Time{})
					r.Phase = "paused"
				}
				if r.Phase != before {
					switch r.Phase {
					case "fixing":
						r.note("fix", false, time.Time{})
					case "reviewing":
						kind := "review"
						if before == "fixing" {
							kind = "recheck"
						} else if r.Attempt > 0 {
							kind = "resume"
						}
						r.note(kind, false, time.Time{})
					}
					if err := c.save(r); err != nil {
						pending = &r
						loadErr = fmt.Errorf("保存自动评审进度失败：%w", err)
						scheduled = true
						timer.Reset(testwait.Period(retry))
						break
					}
				}
			}
		}
	}
}

func (c *reviewCoordinator) command(ctx context.Context, p ReviewAction) (ReviewResult, error) {
	if err := ctx.Err(); err != nil {
		return ReviewResult{}, err
	}
	f := c.fleet
	route, ok := f.controlRoute(ctx, p.Key)
	if !ok || route.kind != fleetManaged {
		return ReviewResult{}, errors.New("自动评审需要本机托管会话，请先在 OneAgent 中续聊该会话")
	}
	r, found := c.loops[route.managed]
	if !found {
		for _, candidate := range c.loops {
			if candidate.Reviewer == route.managed {
				r, found = candidate, true
				break
			}
		}
	}
	if !found && p.Action != "loop-start" {
		return ReviewResult{}, errors.New("当前会话没有自动评审记录")
	}
	switch p.Action {
	case "loop-status":
		return ReviewResult{LoopStatus: r.status(), Timeline: r.Timeline}, nil
	case "loop-stop":
		if !r.running() && r.Phase != "paused" {
			return ReviewResult{LoopStatus: r.status()}, nil
		}
		id, turn := r.Source, r.SourceTurn
		if r.Phase == "reviewing" {
			id, turn = r.Reviewer, r.ReviewerTurn
		}
		cancel := r.Phase == "reviewing" || r.Phase == "fixing"
		r.Reason = ""
		if r.Phase == "paused" && len(r.Timeline) > 0 {
			last := r.Timeline[len(r.Timeline)-1]
			last.Kind, last.At, last.Reason = "stopped", time.Now().UTC(), ""
			r.Timeline = append(r.Timeline, last)
		} else {
			r.note("stopped", false, time.Time{})
		}
		r.Phase = "stopped"
		if err := c.save(r); err != nil {
			return ReviewResult{}, err
		}
		if cancel {
			if _, err := f.manager.Cancel(ctx, id, turn); err != nil {
				return ReviewResult{}, fmt.Errorf("自动评审已停止，取消当前轮失败：%w", err)
			}
		}
		return ReviewResult{LoopStatus: r.status()}, nil
	case "loop-resume":
		if r.running() || r.Phase == "passed" {
			return ReviewResult{LoopStatus: r.status()}, nil
		}
		source, err := f.manager.Get(ctx, r.Source)
		if err != nil {
			return ReviewResult{}, err
		}
		if !reviewIdle(source) {
			return ReviewResult{}, errors.New("请等实现会话空闲后再恢复")
		}
		if r.Reviewer != "" {
			reviewer, err := f.manager.Get(ctx, r.Reviewer)
			if err != nil {
				return ReviewResult{}, err
			}
			if !reviewIdle(reviewer) {
				return ReviewResult{}, errors.New("请等评审会话空闲后再恢复")
			}
			r.ReviewerTurn = reviewer.TurnID
		}
		r.SourceTurn = source.TurnID
		r.Budget = r.Fixes + reviewFixLimit
		r.Attempt++
		r.Phase, r.Reason = "waiting", ""
	case "loop-start":
		if found && (r.running() || r.Phase == "paused") {
			return ReviewResult{LoopStatus: r.status()}, nil
		}
		if found && r.Reviewer == route.managed {
			return ReviewResult{}, errors.New("请从实现会话启动新的评审")
		}
		source, err := f.reviewSession(ctx, p.Key, route, p.SourceTarget)
		if err != nil {
			return ReviewResult{}, err
		}
		if source.NativeID == "" || source.TurnID == "" || source.Archived || source.Status == session.StatusCancelled || len(source.Queue) > 0 {
			return ReviewResult{}, errors.New("需要已有原生 ID 且没有排队消息的可用会话")
		}
		route.cwd, route.native = source.CWD, source.NativeID
		scope := strings.TrimSpace(p.Request.Instruction)
		if found && source.TurnID == r.SourceTurn && strings.HasPrefix(scope, fixRules) {
			previous, err := handoff.Load(ctx, f.links.docs, r.ID)
			if err != nil {
				return ReviewResult{}, err
			}
			scope = previous.Requirement
		}
		if scope == "" {
			return ReviewResult{}, errors.New("请用 /review start <范围> 指定本次需求")
		}
		if err := session.CheckText(scope); err != nil {
			return ReviewResult{}, err
		}
		agent, model, effort := p.Request.Engine, p.Request.Model, p.Request.Effort
		if agent == "" {
			agent, model, effort = source.Engine, source.Model, source.Effort
		}
		r = reviewLoop{Source: source.ID, SourceTurn: source.TurnID, Phase: "waiting", Budget: reviewFixLimit, Engine: agent}
		if p.ReviewerKey != "" {
			target, ok := f.controlRoute(ctx, p.ReviewerKey)
			if !ok || target.kind != fleetManaged || target.managed == source.ID || target.machine != route.machine {
				return ReviewResult{}, errors.New("请选择另一个本机托管的评审会话")
			}
			peer, err := f.reviewSession(ctx, p.ReviewerKey, target, p.ReviewerTarget)
			if err != nil {
				return ReviewResult{}, err
			}
			if !reviewIdle(peer) || peer.Status != session.StatusCompleted || peer.TurnID == "" || peer.NativeID == "" || peer.CWD != source.CWD || peer.Engine != agent {
				return ReviewResult{}, errors.New("评审会话须已完成、空闲且与实现会话位于同一目录")
			}
			for _, other := range c.loops {
				if other.Source != source.ID && (other.Source == peer.ID || other.Reviewer == peer.ID) {
					return ReviewResult{}, errors.New("评审会话已关联其他自动评审，请新建评审会话")
				}
			}
			model, effort = peer.Model, peer.Effort
			r.Reviewer, r.ReviewerTurn = peer.ID, peer.TurnID
		} else {
			driver, err := engine.Lookup(agent)
			if err != nil {
				return ReviewResult{}, err
			}
			if _, err = engine.Binary(driver, ""); err != nil {
				return ReviewResult{}, err
			}
		}
		ref := store.Ref{Machine: route.machine, Engine: source.Engine, NativeID: source.NativeID}
		record, err := f.links.publish(ctx, ref, route, handoff.Request{
			UseWorkspace: true, Machine: route.machine, Engine: agent, Model: model, Effort: effort,
			SourceTurnID: source.TurnID, Instruction: reviewPrompt(source.ID, source.ReviewBase),
		}, scope)
		if err != nil {
			return ReviewResult{}, err
		}
		r.ID = record.ID
	}
	if err := c.save(r); err != nil {
		return ReviewResult{}, err
	}
	return ReviewResult{LoopStatus: r.status(), LoopStarted: p.Action == "loop-start"}, nil
}
