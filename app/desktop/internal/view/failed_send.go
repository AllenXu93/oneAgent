package view

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

// Keep the original wire request for idempotent retries. The user may have
// changed the active model, queued another turn or started a different draft.
type outgoingMessage struct {
	target      string
	req         source.SendRequest
	text        string
	attachments []string
	quotes      []draftQuote
	steer       bool
	unknown     bool
	problem     string
}

func (a *App) rememberFailure(f outgoingMessage) {
	if a.failedSends == nil {
		a.failedSends = make(map[string][]outgoingMessage)
	}
	key := f.req.Key
	a.failedSends[key] = append(a.failedSends[key], f)
}

func (a *App) forgetFailure(key, id string) {
	if len(a.failedSends[key]) == 0 {
		return
	}
	a.failedSends[key] = slices.DeleteFunc(a.failedSends[key], func(f outgoingMessage) bool { return f.req.RequestID == id })
	if len(a.failedSends[key]) == 0 {
		delete(a.failedSends, key)
	}
}

func (a *App) takeFailedSend(f outgoingMessage) bool {
	if a.selected != f.req.Key || a.inflight[a.selected] || f.unknown || a.draft != "" || len(a.attachments)+len(a.quotes) > 0 {
		return false
	}
	a.draft, a.attachments, a.quotes = f.text, f.attachments, f.quotes
	a.forgetFailure(a.selected, f.req.RequestID)
	a.markEditing(a.selected)
	a.toolbox.focusDraft = true
	return true
}

func (a *App) failedSendRow(c *ui.Context, key string) {
	items := a.failedSends[key]
	if len(items) == 0 {
		return
	}
	f := items[0]
	t := c.Theme()
	status := "发送失败"
	if f.unknown {
		status = "回执待确认"
	}
	if len(items) > 1 {
		status += fmt.Sprintf(" · %d ›", len(items))
	}
	label := oneLine(f.text, 60)
	if len(f.quotes) > 0 {
		label += fmt.Sprintf(" · %d 条引用", len(f.quotes))
	}
	if len(f.attachments) > 0 {
		label += fmt.Sprintf(" · %d 个附件", len(f.attachments))
	}
	hint := strings.Join(append([]string{f.problem, f.target, f.req.Text}, f.attachments...), "\n")
	ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
		if len(items) > 1 {
			if ui.Button(c, status).FontSize(11.5).Padding(3, 5).Tooltip("查看下一条未完成的消息").Clicked() {
				copy(items, items[1:])
				items[len(items)-1] = f
			}
		} else {
			ui.Text(c, status).FontSize(11.5).TextColor(t.Danger).Tooltip(hint).Shrink(0)
		}
		ui.Text(c, label).SingleLine().Grow(1).MinWidth(0).FontSize(12).Tooltip(hint)
		if !f.unknown {
			busy := a.draft != "" || len(a.attachments)+len(a.quotes) > 0
			edit := ui.Button(c, "取回编辑").FontSize(11.5).Disabled(busy || a.inflight[key])
			if busy {
				edit.Tooltip("先处理输入框里的草稿，取回不会覆盖现有内容")
			}
			if edit.Clicked() {
				a.takeFailedSend(f)
			}
			if ui.Button(c, "重试").FontSize(11.5).Disabled(a.inflight[key]).Tooltip("使用原消息和原请求编号重试").Clicked() {
				a.retryFailedSend(f)
			}
			return
		}
		label := "核对回执"
		_, supported := a.src.(receiptVerifier)
		if !supported {
			ui.Text(c, "请查看会话记录").FontSize(11.5).TextColor(t.TextMuted)
			return
		}
		if a.inflight[key] {
			label = "等待回执"
		}
		if ui.Button(c, label).FontSize(11.5).Disabled(a.inflight[key]).Tooltip("只查询原请求，不会再次发送").Clicked() {
			a.verifySend(f)
		}
	})
}

func (a *App) retryFailedSend(f outgoingMessage) bool {
	key := f.req.Key
	if f.unknown || key != a.selected || a.inflight[key] || a.detail == nil || !slices.ContainsFunc(a.failedSends[key], func(saved outgoingMessage) bool { return saved.req.RequestID == f.req.RequestID }) {
		return false
	}
	s, ok := a.session(key)
	if !ok {
		return false
	}
	a.forgetFailure(key, f.req.RequestID)
	a.dispatchMessage(s, f, nil, true)
	return true
}

type receiptVerifier interface {
	VerifySend(context.Context, string, string) (source.SendResult, error)
}

func (a *App) verifySend(f outgoingMessage) {
	key, id := f.req.Key, f.req.RequestID
	src, ok := a.src.(receiptVerifier)
	if !ok || key != a.selected || a.inflight[key] || !f.unknown {
		return
	}
	a.inflight[key] = true
	a.watching.Add(1)
	a.background(func() {
		defer a.watching.Done()
		result, err := src.VerifySend(context.Background(), key, id)
		a.onMain(func() {
			delete(a.inflight, key)
			a.invalidate()
			items := a.failedSends[key]
			i := slices.IndexFunc(items, func(m outgoingMessage) bool { return m.req.RequestID == id })
			if i < 0 {
				// Confirmed by the live transcript during lookup.
				return
			}
			if errors.Is(err, store.ErrSendUnknown) {
				items[i].problem = "暂时无法确认，请稍后再查。未重复发送。"
				return
			}
			if a.imageSendIDs[key].id == id {
				delete(a.imageSendIDs, key)
			}
			if echo := a.echo[key]; echo.RequestID == id {
				if err != nil || result.Mode == "queued" {
					delete(a.echo, key)
				} else {
					echo.Unknown, echo.Accepted, echo.TurnID = false, true, result.TurnID
					a.echo[key] = echo
				}
			}
			if err != nil {
				items[i].unknown = false
				items[i].problem = err.Error()
				return
			}
			a.forgetFailure(key, id)
			if key == a.selected {
				a.receipt = receiptLabel(result.Mode)
			}
			a.refreshQueued(key)
		})
	})
}
