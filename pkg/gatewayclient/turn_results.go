package gatewayclient

import (
	"context"
	"net/http"
	"net/url"

	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/store"
)

func (c *Client) TurnResult(ctx context.Context, ref store.Ref, q turnresult.Request) (turnresult.Reply, error) {
	var reply turnresult.Reply
	turn := q.TurnID
	q.Key, q.TurnID = "", ""
	err := c.do(ctx, http.MethodPost, "/v1/sessions/"+url.PathEscape(ref.String())+"/turns/"+url.PathEscape(turn)+"/result", q, &reply)
	return reply, err
}

func (c *Client) TurnAttachment(ctx context.Context, ref store.Ref, id string, thumbnail bool) (turnresult.Content, error) {
	var content turnresult.Content
	path := "/v1/sessions/" + url.PathEscape(ref.String()) + "/attachments/" + url.PathEscape(id)
	if thumbnail {
		path += "?thumbnail=true"
	}
	err := c.do(ctx, http.MethodGet, path, nil, &content)
	return content, err
}

func (c *Client) UploadImage(ctx context.Context, req turnresult.Upload) (string, error) {
	var out struct {
		ID string `json:"id"`
	}
	err := c.do(ctx, http.MethodPost, "/v1/attachments", req, &out)
	return out.ID, err
}
