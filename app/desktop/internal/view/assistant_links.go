package view

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/pkg/gatewayapi"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
)

// Match all three route components, including for adopted local sessions.
// An unrelated selected coding session must never supply a working directory.
func (a *App) assistantSourceSession(ref string) (model.Session, bool) {
	r, err := store.ParseRef(ref)
	if err != nil {
		return model.Session{}, false
	}
	for _, s := range a.sessions {
		if s.Machine == r.Machine && s.Engine == r.Engine && s.NativeID == r.NativeID {
			return s, true
		}
	}
	return model.Session{}, false
}

// Cache only the visible row. Rebuild when a source is renamed, when
// receipts change, or when the user toggles the original reply.
type assistantLinkCache struct {
	rev           uint64
	sources       []gatewayapi.AssistantSource
	text, display string
	links         assistantLinks
}

func (a *App) assistantMarkdown(c *ui.Context, st *assistantState, msg gatewayapi.AssistantMessage, text string, container ui.Element) {
	var origin model.Session
	if len(msg.Sources) == 1 {
		origin, _ = a.assistantSourceSession(msg.Sources[0].Ref)
	}
	options := &markdown.Options{}
	a.configureMarkdownFor(options, origin, assistantSiblingDir(msg.Reply))
	var links assistantLinks
	if len(msg.Sources) > 0 {
		cache := ui.Local(container, "assistant-source-links", func() assistantLinkCache { return assistantLinkCache{} })
		if cache.rev != a.sessionsRev || cache.text != text || !slices.Equal(cache.sources, msg.Sources) {
			cache.rev, cache.text, cache.sources = a.sessionsRev, text, slices.Clone(msg.Sources)
			cache.links = a.sourceLinks(msg.Sources)
			cache.display = cache.links.render(text)
		}
		links, text = cache.links, cache.display
	}
	codeLink := options.CodeLink
	options.CodeLink = func(code string) (string, bool) {
		if dest := links.title[code]; dest != "" {
			return dest, true
		}
		if codeLink != nil {
			return codeLink(code)
		}
		return "", false
	}
	// Assistant answers may combine untrusted sources. No implicit local or network image loads.
	options.LoadImage = nil
	options.Block = nil
	if strings.HasPrefix(msg.ID, "question/") {
		userMarkdown(options)
	}
	open := options.OnLink
	options.OnLink = func(dest string) {
		if strings.HasPrefix(dest, assistantLinkPrefix) {
			if ref := links.refs[dest]; ref != "" {
				a.previewAssistantSource(c, st, msg, ref, false)
			}
			return
		}
		if _, ok := fileTarget(dest, origin.CWD); !ok {
			open(dest)
			return
		}
		if origin.Key == "" {
			c.Toast("请先打开对应会话，确认文件所在机器")
			return
		}
		if origin.Remote {
			c.Toast("文件位于远端机器 " + origin.Machine)
			return
		}
		open(dest)
	}
	anchor := "assistant\x00" + st.data.ThreadID + "\x00" + msg.ID
	a.markdownMessage(c, options, anchor, anchor, 0, text, false, origin)
}

func (a *App) assistantSources(c *ui.Context, st *assistantState, msg gatewayapi.AssistantMessage) {
	if len(msg.Sources) == 0 {
		return
	}
	t := c.Theme()
	ui.Column(c).FillWidth().Gap(5).Children(func() {
		for _, src := range msg.Sources {
			s, ok := a.assistantSourceSession(src.Ref)
			title := s.Title
			if title == "" {
				title = src.Title
			}
			if title == "" {
				title = "来源会话"
				if r, err := store.ParseRef(src.Ref); err == nil {
					title = r.Machine + " · " + engineDisplayID(r.Engine) + " · " + r.NativeID
				}
			}
			c.Key("assistant-source-" + msg.ID + "-" + src.Ref)
			card := ui.Column(c).Role(ui.RoleButton).Label("预览会话 "+title).FillWidth().Padding(11, 13).Gap(9).Radius(10).Border(1, t.Border).Tooltip(src.Ref)
			active := ok && src.TurnID == st.peerTurn && a.layoutWidth >= minSessionPair && st.peerKey == s.Key && a.filePane == nil
			if active {
				card.Background(t.SurfaceHover).Border(1, t.Accent)
			} else if card.Hovered() {
				card.Background(t.SurfaceHover)
			}
			var heading, machine, actionLabel ui.Element
			card.Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
					engineAvatar(c, s.Engine, 15)
					heading = ui.Text(c, title).FontSize(13).FontWeight(600).Grow(1).MinWidth(0).SingleLine()
					if ok {
						machine = ui.Text(c, s.Machine+" · "+engineDisplayID(s.Engine)).FontSize(11).TextColor(t.TextMuted)
						action := "右侧预览 ›"
						if a.layoutWidth < minSessionPair {
							action = "打开会话 ›"
						} else if active {
							action = "收起预览"
						}
						actionLabel = ui.Text(c, action).FontSize(12).TextColor(t.Accent)
					} else {
						actionLabel = ui.Text(c, "复制会话引用").FontSize(12).TextColor(t.TextMuted)
					}
				})
				if excerpt := assistantWatchExcerpt(msg); len(msg.Sources) == 1 && excerpt != "" {
					ui.Text(c, excerpt).FillWidth().FontSize(14).Selectable()
				}
			})
			if card.Clicked() || heading.Clicked() || actionLabel.Clicked() || (ok && machine.Clicked()) {
				a.previewAssistantSource(c, st, msg, src.Ref, true)
			}
		}
	})
}

// Re-resolve the receipt on click. A refresh or a send in flight need not
// disable the local preview. Only the source card itself toggles it closed.
func (a *App) previewAssistantSource(c *ui.Context, st *assistantState, msg gatewayapi.AssistantMessage, ref string, toggle bool) {
	if a.assistant != st {
		return
	}
	s, ok := a.assistantSourceSession(ref)
	if !ok {
		c.WriteClipboard(ref)
		c.Toast("未找到可打开的会话，已复制引用")
		return
	}
	turn := ""
	for _, src := range msg.Sources {
		if src.Ref == ref {
			turn = src.TurnID
			break
		}
	}
	// Zoom can take the logical width below the native window minimum.
	if a.layoutWidth < minSessionPair {
		if st.busy {
			c.Toast("正在处理请求，请稍后打开会话")
			return
		}
		st.peerKey, st.peerTurn = s.Key, turn
		a.filePane = nil
		a.promoteAssistantSource(s.Key)
		return
	}
	active := toggle && st.peerKey == s.Key && st.peerTurn == turn && a.filePane == nil
	st.peerTurn = turn
	if active {
		st.peerKey = ""
	} else if st.peerKey != s.Key {
		st.peerKey = s.Key
		a.closeTurnResult()
		if a.btw != nil {
			a.btw.collapsed = true
		}
	}
	a.filePane = nil
	a.invalidate()
}

const assistantLinkPrefix = "oneagent-source://"

type assistantLinks struct {
	title map[string]string
	refs  map[string]string
}

// The reply is untrusted. Only source identities verified by the tool can
// route a click, and a shared title must not choose between machines.
func (a *App) sourceLinks(sources []gatewayapi.AssistantSource) assistantLinks {
	links := assistantLinks{}
	if len(sources) == 0 {
		return links
	}
	links.title = make(map[string]string)
	links.refs = make(map[string]string)
	for i, src := range sources {
		session, _ := a.assistantSourceSession(src.Ref)
		dest := assistantLinkPrefix + strconv.Itoa(i)
		links.refs[dest] = src.Ref
		for _, title := range []string{src.Title, session.Title} {
			title = strings.TrimSpace(title)
			if title == "" || strings.ContainsAny(title, "[]\r\n") {
				continue
			}
			if previous, ok := links.title[title]; ok && links.refs[previous] != src.Ref {
				links.title[title] = ""
			} else {
				links.title[title] = dest
			}
		}
	}
	return links
}

// Decorate plain Markdown text only. Leave destinations, code samples,
// existing links, image descriptions and the stored reply untouched.
func (links assistantLinks) render(text string) string {
	if len(links.title) == 0 {
		return text
	}
	doc := parser.Parse(text)
	var out strings.Builder
	last := 0
	for i := 1; i < doc.Len(); i++ {
		spans := doc.Inlines(i)
		for k := 0; k < len(spans); k++ {
			n := spans[k]
			if n.Kind == parser.Link || n.Kind == parser.Image {
				k = max(k, n.Next-1)
				continue
			}
			if n.Kind != parser.Text || n.Start < last || n.Start >= n.End || n.End > len(text) || text[n.Start:n.End] != n.Text {
				continue
			}
			for start := n.Start; start < n.End; {
				pos, match := n.End, ""
				for title := range links.title {
					at := strings.Index(text[start:n.End], title)
					if at >= 0 && (start+at < pos || start+at == pos && len(title) > len(match)) {
						pos, match = start+at, title
					}
				}
				if match == "" {
					break
				}
				start = pos + len(match)
				if dest := links.title[match]; dest != "" {
					out.WriteString(text[last:pos])
					out.WriteString("[" + match + "](" + dest + ")")
					last = start
				}
			}
		}
	}
	if last == 0 {
		return text
	}
	out.WriteString(text[last:])
	return out.String()
}

func (st *assistantState) quote(text string) {
	id := st.data.ThreadID
	if id == "" {
		return
	}
	if st.drafts[id] == nil {
		st.drafts[id] = new(string)
	}
	previous := *st.drafts[id]
	if previous != "" && !strings.HasSuffix(previous, "\n") {
		previous += "\n"
	}
	*st.drafts[id] = previous + "> " + strings.ReplaceAll(text, "\n", "\n> ") + "\n\n"
}

// One absolute artifact and its explicitly mentioned siblings can share a
// directory. Do not guess between multiple output directories.
func assistantSiblingDir(text string) string {
	dir := ""
	parts := strings.Split(text, "`")
	for i := 1; i < len(parts); i += 2 {
		p, _ := splitFileLine(parts[i])
		if !filepath.IsAbs(p) || filepath.Ext(p) == "" || strings.ContainsAny(p, "\r\n") {
			continue
		}
		d := filepath.Dir(p)
		if dir != "" && d != dir {
			return ""
		}
		dir = d
	}
	return dir
}

func (a *App) promoteAssistantSource(key string) {
	st := a.assistant
	if st == nil || st.busy || st.peerKey != key {
		return
	}
	if st.timer != nil {
		st.timer.Stop()
	}
	st.generation++
	st.peerKey = ""
	a.assistantReturn = st
	if st.peerTurn != "" {
		a.openMessageHit(messageHit{key: key, turn: st.peerTurn})
		return
	}
	a.openSession(key)
}
