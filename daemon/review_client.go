//go:build darwin || linux

package daemon

import (
	"context"
	"errors"

	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/AllenXu93/oneAgent/store"
)

type reviewBackend interface {
	ReviewScope(context.Context, store.Ref) (handoff.ReviewScope, error)
	WorkspaceScope(context.Context, store.Ref) (handoff.ReviewScope, error)
	PublishReview(context.Context, store.Ref, handoff.Request) (handoff.Record, error)
	StartReview(context.Context, string) (handoff.Child, error)
	ReviewFeed(context.Context, string, string) (handoff.Feed, error)
}

func (f *Fleet) Review(ctx context.Context, p ReviewAction) (ReviewResult, error) {
	var out ReviewResult
	switch p.Action {
	case "loop-start", "loop-status", "loop-stop", "loop-resume":
		return f.controlReviewLoop(ctx, p)
	}
	b, ok := f.remoteClient().(reviewBackend)
	if !ok && p.Action == "watch" && f.links != nil {
		page, err := f.links.localFeed(ctx, p.After)
		out.Feed = &page
		return out, err
	}
	if !ok {
		return out, f.remoteUnavailable("工作区交接")
	}
	switch p.Action {
	case "watch":
		page, e := f.reviewFeed(ctx, b, p.After)
		if e == nil && len(page.Tasks) > 0 && f.onReviewChange != nil {
			f.onReviewChange()
		}
		out.Feed = &page
		return out, e
	case "start":
		e := f.launchReview(ctx, b, p.ID)
		if e == nil && f.onReviewChange != nil {
			f.onReviewChange()
		}
		return out, e
	case "scan", "publish":
		route, ok := f.controlRoute(ctx, p.Key)
		if !ok || route.native == "" {
			return out, errors.New("会话尚未同步到共享网关")
		}
		ref := store.Ref{Machine: route.machine, Engine: route.engine, NativeID: route.native}
		if p.Action == "scan" {
			if p.Request.UseWorkspace {
				s, e := b.WorkspaceScope(ctx, ref)
				if f.legacyDirectory(route, e) {
					s, e = directoryScope(ctx, route)
				}
				out.Scope = &s
				return out, e
			}
			s, e := b.ReviewScope(ctx, ref)
			out.Scope = &s
			return out, e
		}
		r, e := b.PublishReview(ctx, ref, p.Request)
		if p.Request.UseWorkspace && p.Request.Machine == route.machine && f.legacyDirectory(route, e) {
			r, e = f.links.publish(ctx, ref, route, p.Request, "")
		}
		if e == nil && f.onReviewChange != nil {
			f.onReviewChange()
		}
		out.Record = &r
		return out, e
	default:
		return out, errors.New("unknown review action")
	}
}
