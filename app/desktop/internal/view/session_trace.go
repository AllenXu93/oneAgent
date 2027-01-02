package view

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/egoist/mygo/ui"
)

// A trace is a snapshot. It owns its cursor and never replaces the summary
// feed, the transcript list, or a partially hydrated turn in the chat.
type sessionTrace struct {
	session model.Session
	cancel  context.CancelFunc
	before  int64
	changed bool
	err     string
	traceData
	query           string
	matches         []int
	excerpts        map[int]string
	list            ui.ListState
	expanded, limit int
}

type traceData struct {
	events       []engine.Event
	rows         []traceRow
	turns, calls int
	first, last  time.Time
	cost         turnview.CostSummary
}

type traceRow struct {
	turn                                int
	lane                                int
	role, body, tool, duration, preview string
	failed                              bool
}

const (
	traceInput = iota
	traceModel
	traceTools
)

func (a *App) closeTrace() {
	if tr := a.tracePane; tr != nil && tr.cancel != nil {
		tr.cancel()
	}
	a.tracePane = nil
}

func (a *App) traceCurrent(tr *sessionTrace) bool {
	if a.tracePane != tr || a.detail == nil || a.selected != tr.session.Key || !a.tabsAvailable() {
		return false
	}
	s, ok := a.listedSession(a.selected)
	return ok && sameSearchSession(tr.session, s)
}

func (a *App) loadTrace(tr *sessionTrace, before int64) {
	if tr.cancel != nil {
		return
	}
	tr.err = ""
	if before == 0 {
		tr.changed = false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	tr.cancel = cancel
	key := tr.session.Key
	var tail []engine.Event
	if before != 0 {
		tail = tr.events
	}
	a.background(func() {
		defer cancel()
		const pageSize = 512
		var page source.ConversationWindow
		var err error
		if src, ok := a.src.(messageReader); ok {
			if before == 0 {
				page, err = src.ReadWindow(ctx, key, pageSize)
			} else {
				page, err = src.ReadEarlier(ctx, key, before, pageSize)
			}
		} else {
			page.Events, err = a.src.Events(ctx, key)
		}
		var data traceData
		if err == nil && !page.Revoked && ctx.Err() == nil {
			events := page.Events
			if len(tail) > 0 {
				events = slices.Concat(events, tail)
			}
			data = buildTrace(tr.session.Engine, events)
		}
		if err == nil {
			err = ctx.Err()
		}
		a.onMain(func() {
			if !a.traceCurrent(tr) {
				return
			}
			tr.cancel = nil
			switch {
			case page.Revoked:
				tr.traceData = traceData{}
				tr.matches = nil
				tr.excerpts = nil
				tr.before = 0
				tr.err = "会话已删除或无权读取"
			case err != nil:
				if tr.session.Remote {
					tr.traceData = traceData{}
					tr.matches = nil
					tr.excerpts = nil
					tr.before = 0
				}
				tr.err = "读取轨迹失败，请重试"
			default:
				tr.traceData = data
				tr.before = 0
				if page.HasEarlier {
					if page.Previous > 0 && page.Previous != before {
						tr.before = page.Previous
					} else {
						tr.err = "早期记录暂不可用"
					}
				}
				tr.filter()
			}
			a.invalidate()
		})
	})
}

func buildTrace(driver string, events []engine.Event) traceData {
	data := traceData{events: events, cost: turnview.Sum(events, ""), rows: make([]traceRow, len(events))}
	numbers := map[string]int{}
	type callKey struct{ turn, call string }
	calls := map[callKey]int{}
	for i, e := range events {
		key := turnview.Key(e)
		if _, ok := numbers[key]; !ok {
			data.turns++
			numbers[key] = cmp.Or(e.TurnOrder, data.turns)
		}
		r := traceEvent(driver, e)
		r.turn = numbers[key]
		if !e.Time.IsZero() {
			if data.first.IsZero() || e.Time.Before(data.first) {
				data.first = e.Time
			}
			if e.Time.After(data.last) {
				data.last = e.Time
			}
		}
		id := callKey{key, e.CallID}
		if e.Type == engine.TypeToolUse {
			data.calls++
			if e.CallID != "" {
				calls[id] = i
			}
		} else if e.Type == engine.TypeToolResult {
			if j, ok := calls[id]; ok {
				delete(calls, id)
				r.tool = cmp.Or(r.tool, data.rows[j].tool)
				start := events[j].Time
				if !start.IsZero() && e.Time.After(start) {
					r.duration = e.Time.Sub(start).Round(time.Millisecond).String()
					data.rows[j].duration = r.duration
				}
			}
		}
		r.preview = tracePreview(r.body)
		if e.Type == engine.TypeToolUse {
			summary := cmp.Or(e.Command, e.Path, e.Pattern, e.Summary)
			if summary == "" && len(e.Input) > 0 {
				summary = engine.Summary(e.Tool, e.Input)
			}
			if summary != "" && summary != e.Tool {
				r.preview = tracePreview(summary)
			}
		}
		data.rows[i] = r
	}
	return data
}

func traceEvent(driver string, e engine.Event) traceRow {
	r := traceRow{body: cmp.Or(e.Text, e.Summary), failed: e.IsError}
	switch engine.NormalizeType(e.Type) {
	case engine.TypeUser:
		r.role = "用户"
		text, parts := e.Text, e.Parts
		var files []string
		if d := e.UserDisplay; d != nil {
			text, parts, files = d.Text, d.Parts, d.Files
		}
		body, images, files, parts := engine.DecodePrompt(driver, engine.StripTaskContext(text), parts, files)
		r.body = body
		if len(files) > 0 {
			r.body += "\n" + strings.Join(files, "\n")
		}
		if len(parts) == 0 {
			r.body += strings.Repeat("\n[图片]", len(images))
		}
		for _, p := range parts {
			if p.Type == "image" {
				r.body += "\n[图片]"
			}
		}
		if e.Kind == engine.UserSteer {
			r.role = "插话"
		}
	case engine.TypeToolUse:
		r.lane, r.role, r.tool = traceTools, "调用", e.Tool
		r.body = cmp.Or(string(e.Input), e.Command, e.Path, e.Pattern, e.Summary, e.Text)
	case engine.TypeToolResult:
		r.lane, r.role, r.tool = traceTools, "结果", e.Tool
		r.body = cmp.Or(e.Output, e.Text, e.Summary)
		if e.OutputBytes > len(e.Output) {
			r.body += fmt.Sprintf("\n输出共 %d 字节，当前仅有摘要", e.OutputBytes)
		}
	case engine.TypeThinking:
		r.lane, r.role = traceModel, "思考"
	case engine.TypeAssistant:
		r.lane, r.role = traceModel, "回复"
	case engine.TypeUsage:
		r.lane, r.role = traceModel, "用量"
	case engine.TypeError:
		r.lane, r.role, r.failed = traceModel, "错误", true
	default:
		r.role = "系统"
		if e.Kind == engine.NoticeCompact || e.Kind == engine.NoticeAttachedFile || e.Type == "context" {
			r.role = "上下文"
		}
	}
	if e.Imported {
		r.lane, r.role = traceInput, "上下文"
	}
	if u := e.Usage; u != nil {
		r.body += fmt.Sprintf("\n%s  输入 %d · 输出 %d · 缓存读取 %d · 缓存写入 %d", u.Model, u.Input, u.Output, u.CacheRead, u.CacheWrite)
	}
	r.body = cmp.Or(strings.TrimSpace(r.body), e.Kind, "无正文")
	return r
}

func (tr *sessionTrace) filter() {
	tr.expanded = -1
	tr.list = ui.ListState{}
	tr.matches = tr.matches[:0]
	tr.excerpts = nil
	var re *regexp.Regexp
	if q := strings.TrimSpace(tr.query); q != "" {
		var err error
		re, err = regexp.Compile("(?i)" + regexp.QuoteMeta(q))
		if err != nil {
			return
		}
		tr.excerpts = make(map[int]string)
	}
	for i, r := range tr.rows {
		if re != nil && !re.MatchString(r.role) && !re.MatchString(r.tool) && !re.MatchString(r.preview) {
			if loc := re.FindStringIndex(r.body); loc != nil {
				tr.excerpts[i] = tracePreview(r.body[loc[0]:])
			} else if id := tr.events[i].CallID; re.MatchString(id) {
				tr.excerpts[i] = id
			} else {
				continue
			}
		}
		tr.matches = append(tr.matches, i)
	}
}
