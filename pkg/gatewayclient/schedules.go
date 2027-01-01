package gatewayclient

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/AllenXu93/oneAgent/store"
)

func (c *Client) Schedules(ctx context.Context, p store.ScheduleRequest) (out store.ScheduleReply, err error) {
	const path = "/v1/schedules"
	switch p.Action {
	case "list":
		err = c.do(ctx, http.MethodGet, path, nil, &out.Rules)
	case "create":
		if p.Rule == nil {
			return out, errors.New("缺少任务内容")
		}
		err = c.do(ctx, http.MethodPost, path, p.Rule, &out.Rule)
	case "runs", "pause", "resume", "delete":
		if p.ID == "" || p.ID == "." || p.ID == ".." || strings.ContainsAny(p.ID, "/\\") {
			return out, errors.New("定时任务 ID 无效")
		}
		target := path + "/" + url.PathEscape(p.ID)
		switch p.Action {
		case "runs":
			err = c.do(ctx, http.MethodGet, target+"/runs", nil, &out.Runs)
		case "delete":
			err = c.do(ctx, http.MethodDelete, target, nil, nil)
		default:
			err = c.do(ctx, http.MethodPatch, target, map[string]string{"action": p.Action}, &out.Rule)
		}
	default:
		err = errors.New("未知的定时任务操作")
	}
	return out, err
}
