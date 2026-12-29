package view

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

type messageCursor struct {
	key    string
	before int64
}

type messageHit struct {
	key, turn            string
	user                 bool
	at                   time.Time
	before, match, after string
}

type messageSearch struct {
	query   string
	rev     uint64
	scope   map[string]model.Session
	pages   []messageCursor
	cancel  context.CancelFunc
	hits    []messageHit
	skipped int
	remote  bool
}

func (a *App) stopMessageSearch() {
	if s := a.messageSearch; s != nil && s.cancel != nil {
		s.cancel()
	}
	a.messageSearch = nil
}

// Search the frozen switcher scope. Revalidate it when the list changes
// so a removed session cannot leave a readable excerpt in the dialog.
func (a *App) syncMessageSearch() {
	query := strings.TrimSpace(a.pickQuery)
	if !a.includeMessages || query == "" {
		a.stopMessageSearch()
		return
	}
	s := a.messageSearch
	same := s != nil && s.query == query
	if same && s.rev == a.sessionsRev {
		return
	}
	scope := make(map[string]model.Session)
	var pages []messageCursor
	// Selecting all machines must not fan out history reads to remote hosts.
	remote := a.homeMachine != "" && a.homeMachine != homeLocal
	for _, row := range a.switchRows {
		if row.Remote != remote || remote && row.Machine != a.homeMachine || completionOnly(row) || a.shellAt(row.Key) != nil {
			continue
		}
		now, ok := a.listedSession(row.Key)
		if !ok || !sameSearchSession(row, now) {
			continue
		}
		scope[row.Key] = now
		pages = append(pages, messageCursor{key: row.Key})
		if same {
			_, same = s.scope[row.Key]
		}
	}
	if same && len(scope) == len(s.scope) {
		s.scope, s.rev = scope, a.sessionsRev
		return
	}
	a.stopMessageSearch()
	s = &messageSearch{query: query, rev: a.sessionsRev, scope: scope, pages: pages, remote: remote}
	a.messageSearch = s
	a.searchMessageBatch(s, true)
}

type messageReader interface {
	windowReader
	earlierReader
}

func (a *App) searchMessageBatch(s *messageSearch, debounce bool) {
	if s.cancel != nil || len(s.pages) == 0 {
		return
	}
	reader, ok := a.src.(messageReader)
	if !ok {
		s.skipped = len(s.pages)
		s.pages = nil
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	pages := s.pages
	s.pages = nil
	limit := 48
	if s.remote {
		limit = 8
	}
	delay := debounce && a.win != nil
	a.background(func() {
		defer cancel()
		if delay {
			select {
			case <-ctx.Done():
				return
			case <-time.After(350 * time.Millisecond):
			}
		}
		pattern, err := regexp.Compile("(?i)" + regexp.QuoteMeta(s.query))
		var hits []messageHit
		var revoked []string
		skipped, total := 0, 0
		last := time.Now()
		post := func(done bool) {
			batch, failed, removed := hits, skipped, revoked
			hits, skipped, revoked = nil, 0, nil
			a.onMain(func() {
				if a.messageSearch != s {
					return
				}
				s.hits = append(s.hits, batch...)
				for _, key := range removed {
					s.hits = slices.DeleteFunc(s.hits, func(h messageHit) bool { return h.key == key })
				}
				s.skipped += failed
				if done {
					s.cancel = nil
					s.pages = pages
				}
				a.invalidate()
			})
		}
		if err != nil {
			skipped, pages = len(pages), nil
			post(true)
			return
		}
		// Visit recent messages across the scope before returning to older
		// pages of long sessions. Only retain small excerpts between batches.
		for i := 0; i < limit && len(pages) > 0 && total < 100; i++ {
			p := pages[0]
			pages = pages[1:]
			if ctx.Err() != nil {
				return
			}
			readCtx, stop := context.WithTimeout(ctx, 8*time.Second)
			var page source.ConversationWindow
			var readErr error
			if p.before == 0 {
				page, readErr = reader.ReadWindow(readCtx, p.key, 96)
			} else {
				page, readErr = reader.ReadEarlier(readCtx, p.key, p.before, 96)
			}
			stop()
			if ctx.Err() != nil {
				return
			}
			if readErr != nil || page.Revoked {
				skipped++
				if page.Revoked {
					// Earlier pages may already have published excerpts.
					revoked = append(revoked, p.key)
					post(false)
				}
				continue
			}
			for j := len(page.Events) - 1; j >= 0; j-- {
				if hit, ok := matchMessage(pattern, p.key, page.Events[j]); ok {
					hits = append(hits, hit)
					total++
				}
			}
			if page.HasEarlier {
				if page.Previous > 0 && page.Previous != p.before {
					pages = append(pages, messageCursor{key: p.key, before: page.Previous})
				} else {
					skipped++
				}
			}
			if len(hits) > 0 && time.Since(last) > 100*time.Millisecond {
				post(false)
				last = time.Now()
			}
		}
		post(true)
	})
}

var snippetWhitespace = strings.NewReplacer("\n", " ", "\r", " ", "\t", " ")

func matchMessage(pattern *regexp.Regexp, key string, e engine.Event) (messageHit, bool) {
	kind := engine.NormalizeType(e.Type)
	user := kind == engine.TypeUser
	if !user && kind != engine.TypeAssistant {
		return messageHit{}, false
	}
	if user {
		e.Text = engine.StripTaskContext(e.Text)
	}
	loc := pattern.FindStringIndex(e.Text)
	if loc == nil {
		return messageHit{}, false
	}
	start, end := loc[0], loc[1]
	for n := 0; n < 14 && start > 0; n++ {
		_, size := utf8.DecodeLastRuneInString(e.Text[:start])
		start -= size
	}
	for n := 0; n < 48 && end < len(e.Text); n++ {
		_, size := utf8.DecodeRuneInString(e.Text[end:])
		end += size
	}
	// Clone so a small match does not keep a whole transcript in memory.
	clean := func(text string) string {
		return strings.Clone(snippetWhitespace.Replace(text))
	}
	h := messageHit{key: key, turn: e.TurnID, user: user, at: e.Time, before: clean(e.Text[start:loc[0]]), match: clean(e.Text[loc[0]:loc[1]]), after: clean(e.Text[loc[1]:end])}
	if start > 0 {
		h.before = "…" + h.before
	}
	if end < len(e.Text) {
		h.after += "…"
	}
	return h, true
}

func (a *App) openMessageHit(h messageHit) {
	if _, ok := a.session(h.key); !ok {
		return
	}
	if h.turn == "" {
		a.openSession(h.key)
		return
	}
	a.openCompletion(source.TurnCompletion{Session: h.key, TurnID: h.turn})
	a.completions.searchTarget = true
	a.completions.searchQuestion = h.user
}

func (a *App) messageHitRow(c *ui.Context, s *messageSearch, h messageHit, selected bool) bool {
	t := c.Theme()
	ink := a.colors(c).action
	row := s.scope[h.key]
	label := boardTitle(row)
	item := ui.ButtonBase(c).FillWidth().Padding(8, 9).Radius(8).Role(ui.RoleButton).Label("打开消息 · " + label + " · " + h.match)
	if selected {
		item.Background(tint(ink, .09))
	} else if item.Hovered() {
		item.Background(t.SurfaceHover)
	}
	item.Children(func() {
		ui.Column(c).FillWidth().Gap(5).Children(func() {
			ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
				engineAvatar(c, row.Engine, 14)
				ui.Text(c, label).FontSize(12.5).FontWeight(600).SingleLine().MinWidth(0).Grow(1).Tooltip(label)
				a.sessionStateMark(c, &row)
				searchResultTime(c, h.at, row)
			})
			messageExcerpt(c, h, ink)
			author := engineLabel(row.Engine) + " 回复"
			if h.user {
				author = "我的提问"
			}
			if row.Workspace != "" {
				author += "  ·  " + row.Workspace
			}
			ui.Text(c, author).SingleLine().FontSize(10.5).TextColor(t.TextMuted)
		})
	})
	return item.Clicked()
}

func messageExcerpt(c *ui.Context, h messageHit, ink ui.Color) {
	ui.RichText(c, ui.Span{Text: h.before}, ui.Span{Text: h.match, Weight: 600, Color: ink, Background: tint(ink, .13), Radius: 3}, ui.Span{Text: h.after}).FontSize(12).FillWidth().MaxLines(2)
}

func (a *App) messageSearchStatus(c *ui.Context, s *messageSearch) {
	t := c.Theme()
	ui.Divider(c)
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Padding(0, 4).Children(func() {
		machine := "本机"
		if s.remote {
			machine = a.homeMachine
		}
		ui.Text(c, machine+" ·").FontSize(11).TextColor(t.TextMuted).SingleLine().MaxWidth(140).Tooltip("在侧栏指定机器可搜索该机消息")
		switch {
		case s.cancel != nil:
			ui.Spinner(c).Size(12, 12)
			ui.Text(c, "正在搜索消息…").FontSize(11.5).TextColor(t.TextMuted)
		case len(s.pages) > 0:
			if ui.Button(c, "继续搜索").FontSize(11.5).Tooltip("搜索更多会话和更早的消息").Clicked() {
				a.searchMessageBatch(s, false)
			}
		default:
			ui.Text(c, fmt.Sprintf("%d 条消息  ·  已搜索 %d 个会话", len(s.hits), len(s.scope))).FontSize(11).TextColor(t.TextMuted)
		}
		if s.skipped > 0 {
			ui.Text(c, fmt.Sprintf("%d 页未读取", s.skipped)).FontSize(11).TextColor(t.Warning)
		}
		ui.Spacer(c)
		if s.cancel == nil && iconAction(c, refreshMark, "重新搜索", "刷新消息搜索结果").Clicked() {
			a.stopMessageSearch()
			a.invalidate()
		}
	})
}
