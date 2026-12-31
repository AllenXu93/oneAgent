package gatewayclient

import (
	"context"
	"net/url"

	"github.com/AllenXu93/oneAgent/pkg/handoff"
	"github.com/AllenXu93/oneAgent/store"
)

func (c *Client) ReviewScope(ctx context.Context, ref store.Ref) (handoff.ReviewScope, error) {
	return c.reviewScope(ctx, ref, "")
}

func (c *Client) WorkspaceScope(ctx context.Context, ref store.Ref) (handoff.ReviewScope, error) {
	return c.reviewScope(ctx, ref, "?use_workspace=1")
}

func (c *Client) reviewScope(ctx context.Context, ref store.Ref, query string) (handoff.ReviewScope, error) {
	var out handoff.ReviewScope
	e := c.do(ctx, "GET", "/v1/sessions/"+url.PathEscape(ref.String())+"/handoff"+query, nil, &out)
	return out, e
}
func (c *Client) PublishReview(ctx context.Context, ref store.Ref, req handoff.Request) (handoff.Record, error) {
	var out handoff.Record
	e := c.do(ctx, "POST", "/v1/sessions/"+url.PathEscape(ref.String())+"/handoff", req, &out)
	return out, e
}
func (c *Client) StartReview(ctx context.Context, id string) (handoff.Child, error) {
	var child handoff.Child
	e := c.do(ctx, "POST", "/v1/handoffs/"+url.PathEscape(id)+"/start", struct{}{}, &child)
	return child, e
}
func (c *Client) ReviewFeed(ctx context.Context, workspace, after string) (handoff.Feed, error) {
	var out handoff.Feed
	v := url.Values{"workspace": {workspace}, "after": {after}}
	e := c.do(ctx, "GET", "/v1/handoffs?"+v.Encode(), nil, &out)
	return out, e
}
