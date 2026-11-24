//go:build darwin || linux

package daemon

import (
	"context"
	"errors"

	"github.com/AllenXu93/oneAgent/handoff"
	"github.com/AllenXu93/oneAgent/store"
)

type ReviewAction struct {
	Action  string          `json:"action"`
	Key     string          `json:"key,omitempty"`
	ID      string          `json:"id,omitempty"`
	After   string          `json:"after,omitempty"`
	Request handoff.Request `json:"request,omitempty"`
}
type ReviewResult struct {
	Scope  *handoff.ReviewScope `json:"scope,omitempty"`
	Record *handoff.Record      `json:"record,omitempty"`
	Feed   *handoff.Feed        `json:"feed,omitempty"`
}
type reviewBackend interface {
	ReviewScope(context.Context, store.Ref) (handoff.ReviewScope, error)
	WorkspaceScope(context.Context, store.Ref) (handoff.ReviewScope, error)
	PublishReview(context.Context, store.Ref, handoff.Request) (handoff.Record, error)
	StartReview(context.Context, string) (handoff.Child, error)
	ReviewFeed(context.Context, string, string) (handoff.Feed, error)
}

func (f *Fleet) Review(ctx context.Context, p ReviewAction) (ReviewResult, error) {
	var out ReviewResult
	b, ok := f.remoteClient().(reviewBackend)
	if !ok {
		return out, f.remoteUnavailable("工作区交接")
	}
	switch p.Action {
	case "watch":
		page, e := b.ReviewFeed(ctx, "", p.After)
		out.Feed = &page
		return out, e
	case "start":
		_, e := b.StartReview(ctx, p.ID)
		return out, e
	case "scan", "publish":
		route, ok := f.route(p.Key)
		if !ok || route.native == "" {
			return out, errors.New("会话尚未同步到共享网关")
		}
		ref := store.Ref{Machine: route.machine, Engine: route.engine, NativeID: route.native}
		if p.Action == "scan" {
			if p.Request.UseWorkspace {
				s, e := b.WorkspaceScope(ctx, ref)
				out.Scope = &s
				return out, e
			}
			s, e := b.ReviewScope(ctx, ref)
			out.Scope = &s
			return out, e
		}
		r, e := b.PublishReview(ctx, ref, p.Request)
		out.Record = &r
		return out, e
	default:
		return out, errors.New("unknown review action")
	}
}
func (c *ConversationClient) Review(ctx context.Context, p ReviewAction) (ReviewResult, error) {
	var out ReviewResult
	e := c.post(ctx, "/fleet/review", p, &out)
	return out, e
}
