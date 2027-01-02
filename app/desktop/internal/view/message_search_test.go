package view

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/egoist/mygo/ui"
)

type messageSearchSource struct {
	*fakeSource
	reads []string
	older map[string][]engine.Event
}

func (s *messageSearchSource) ReadWindow(_ context.Context, key string, tail int) (source.ConversationWindow, error) {
	s.reads = append(s.reads, key)
	return source.ConversationWindow{Events: s.events[key], HasEarlier: len(s.older[key]) > 0, Previous: 42}, nil
}

func (s *messageSearchSource) ReadEarlier(_ context.Context, key string, before int64, tail int) (source.ConversationWindow, error) {
	if before != 42 {
		panic("invalid search cursor")
	}
	s.reads = append(s.reads, "older:"+key)
	return source.ConversationWindow{Events: s.older[key]}, nil
}

// Search reads one page at a time. The synchronous conversation reader
// used by the tester returns the complete transcript.
func (s *messageSearchSource) Events(ctx context.Context, key string) ([]engine.Event, error) {
	latest, err := s.fakeSource.Events(ctx, key)
	return slices.Concat(s.older[key], latest), err
}

func TestMessageSearchOlderHitInNewTab(t *testing.T) {
	f := newFakeSource(t)
	key := f.rows[1].Key
	f.events[key] = []engine.Event{{Type: engine.TypeUser, TurnID: "new", Text: "latest question"}}
	a := New(&messageSearchSource{fakeSource: f, older: map[string][]engine.Event{key: {{Type: engine.TypeAssistant, TurnID: "old", Text: "older excerpt"}}}})
	w := ui.NewTester(a.View, 1120, 720)
	w.Frame()
	w.Key(ui.Cmd|ui.Shift, ui.KeyF)
	w.Frame()
	w.Type("excerpt")
	w.Frame()
	w.Frame()
	w.Key(0, ui.KeyEnter)
	w.Frame()
	w.Frame()
	if a.selected != key || a.tabs.right != "" || len(a.tabs.keys) != 2 || !a.completions.searchTarget || a.completions.searchQuestion || a.completions.target.TurnID != "" || !w.HasText("older excerpt") {
		t.Fatal("older reply did not open in a tab")
	}
	rows := slices.Clone(a.sessions)
	rows[1].Updated = time.Now().Add(time.Minute)
	a.setSessions(rows)
	w.Frame()
	if a.selected != key || len(a.tabs.keys) != 2 {
		t.Fatal("reorder changed the active tab")
	}
}

func TestMessageSearchOptInAndScope(t *testing.T) {
	f := newFakeSource(t)
	key, remote := f.rows[1].Key, f.rows[3].Key
	f.events[key] = []engine.Event{
		{Type: engine.TypeUser, TurnID: "ask", Text: "很久以前的会话 🙌 找到 C++ 了"},
		{Type: engine.TypeUser, Text: engine.WrapTaskContext("visible", "hidden C++")},
		{Type: engine.TypeThinking, Text: "C++"},
		{Type: engine.TypeToolResult, Text: "C++", Output: "C++"},
	}
	f.events[remote] = []engine.Event{{Type: engine.TypeAssistant, Text: "remote c++"}}
	src := &messageSearchSource{fakeSource: f, older: map[string][]engine.Event{key: {{Type: "text", TurnID: "reply", Text: "earlier c++ details"}}}}
	a := New(src)
	w := ui.NewTester(a.View, 760, 520)
	w.Frame()
	initial := a.selected
	a.draft = "keep draft"
	clickAccess(t, w, "搜索")
	w.Type("C++")
	w.Frame()
	if len(src.reads) > 0 {
		t.Fatal("metadata search read a transcript")
	}
	clickAccess(t, w, "同时搜索消息内容")
	w.Frame()
	s := a.messageSearch
	if s == nil || len(s.hits) != 2 || !s.hits[0].user || s.hits[0].match != "C++" || s.hits[1].match != "c++" || s.hits[1].turn != "reply" || slices.Contains(src.reads, remote) || a.selected != initial || a.draft != "keep draft" {
		t.Fatalf("search=%+v reads=%v", s, src.reads)
	}
	before := len(src.reads)
	a.setSessions(slices.Clone(a.sessions))
	w.Frame()
	if a.messageSearch != s || len(src.reads) != before {
		t.Fatal("unchanged scope rescanned history")
	}
	clickAccess(t, w, "同时搜索消息内容")
	w.Frame()
	if a.messageSearch != nil || a.pickQuery != "C++" || len(src.reads) != before || a.includeMessages {
		t.Fatal("unchecking should retain the query and stop reading messages")
	}
	clickAccess(t, w, "同时搜索消息内容")
	w.Frame()
	clickAccess(t, w, "打开消息 · Wire the desktop · C++")
	w.Frame()
	if a.selected != key || a.tabs.right != "" || !a.completions.searchQuestion || !slices.Equal(a.tabs.keys, []string{initial, key}) || a.draft != "" {
		t.Fatal("message result did not open in its own tab")
	}
	w.Frame()
	if a.pickOpen != "" || a.messageSearch != nil || a.pickQuery != "" {
		t.Fatal("cancel retained search")
	}
	a.homeMachine = "linuxbox"
	w.Key(ui.Cmd|ui.Shift, ui.KeyF)
	w.Frame()
	w.Frame()
	w.Type("C++")
	w.Frame()
	w.Frame()
	if a.messageSearch == nil || len(a.messageSearch.hits) != 1 || a.messageSearch.hits[0].key != remote {
		t.Fatal("remote scope leaked local results")
	}
}

func TestMessageSearchShortcutAndBoundedPaging(t *testing.T) {
	f := benchSource(t, 60, 0)
	src := &messageSearchSource{fakeSource: f}
	a := New(src)
	a.sidebarCollapsed = true
	w := ui.NewTester(a.View, 1240, 800)
	w.Frame()
	w.Key(ui.Cmd|ui.Shift, ui.KeyF)
	w.Frame()
	w.Frame()
	w.Type("不存在的内容")
	w.Frame()
	w.Frame()
	if a.messageSearch == nil || len(src.reads) != 48 {
		t.Fatalf("reads=%d query=%q", len(src.reads), a.pickQuery)
	}
	clickAccess(t, w, "继续搜索")
	if len(src.reads) != 60 || len(a.messageSearch.pages) > 0 {
		t.Fatalf("incomplete paging: %v", src.reads)
	}
}

func TestMessageSearchKeyboard(t *testing.T) {
	f := newFakeSource(t)
	at := time.Now().Add(-53 * time.Hour)
	for i := 0; i < 2; i++ {
		f.events[f.rows[i].Key] = []engine.Event{{Type: engine.TypeUser, Text: "完整消息检索", TurnID: "turn", Time: at}}
	}
	a := New(&messageSearchSource{fakeSource: f})
	w := ui.NewTester(a.View, 1200, 800)
	w.Frame()
	clickAccess(t, w, "搜索")
	clickAccess(t, w, "同时搜索消息内容")
	w.Frame()
	w.Type("消息")
	w.Frame()
	w.Frame()
	if a.messageSearch == nil || len(a.messageSearch.hits) != 2 {
		t.Fatalf("typing after mode change: %q", a.pickQuery)
	}
	w.Key(0, ui.KeyDown)
	w.Frame()
	if !w.HasText(clock(at)) {
		t.Fatal("missing message time")
	}
	if a.pickIndex != 1 {
		t.Fatalf("down did not change active hit, focus=%v", w.Focused("消息"))
	}
	w.Key(0, ui.KeyEnter)
	w.Frame()
	w.Frame()
	if a.tabs.preview != nil || a.tabs.right != "" || len(a.tabs.keys) != 2 || a.pickOpen != "" {
		t.Fatal("did not open the selected message in a tab")
	}
	if a.selected != f.rows[1].Key || a.completions.target.TurnID != "" || !a.completions.searchQuestion {
		t.Fatal("did not jump to the matching question")
	}
	w.Key(ui.Cmd|ui.Shift, ui.KeyF)
	w.Frame()
	w.Key(0, ui.KeyEscape)
	w.Frame()
	if a.pickOpen != "" || a.messageSearch != nil {
		t.Fatal("escape did not dismiss search")
	}
}

func TestMessageSearchDropsRemovedRowsAndClearsQuery(t *testing.T) {
	f := newFakeSource(t)
	key := f.rows[1].Key
	f.events[key] = []engine.Event{{Type: engine.TypeAssistant, Text: "historical excerpt"}}
	a := New(&messageSearchSource{fakeSource: f})
	w := ui.NewTester(a.View, 960, 640)
	w.Frame()
	w.Key(ui.Cmd, ui.KeyK)
	w.Frame()
	w.Type("excerpt")
	w.Frame()
	clickAccess(t, w, "同时搜索消息内容")
	w.Frame()
	if a.messageSearch == nil || len(a.messageSearch.hits) != 1 {
		t.Fatal("did not carry the query into content search")
	}
	w.Key(0, ui.KeyEnter)
	w.Frame()
	w.Frame()
	if a.selected != key || a.tabs.right != "" || !w.HasText("historical excerpt") {
		t.Fatal("missing legacy message excerpt")
	}
	w.Key(ui.Cmd|ui.Shift, ui.KeyF)
	w.Frame()
	w.Type("excerpt")
	w.Frame()
	w.Frame()
	a.setSessions(slices.DeleteFunc(slices.Clone(a.sessions), func(s model.Session) bool { return s.Key == key }))
	w.Frame()
	if a.messageSearch == nil || len(a.messageSearch.hits) != 0 || a.tabs.preview != nil {
		t.Fatal("removed session remained visible")
	}
	clickAccess(t, w, "清空搜索")
	w.Frame()
	if a.messageSearch != nil || a.pickQuery != "" || a.pickOpen != "switch-session" {
		t.Fatal("clear should leave an empty search dialog")
	}
	w.Key(0, ui.KeyEscape)
	w.Frame()
	if a.pickOpen != "" || a.query != "" || a.searching {
		t.Fatal("dialog leaked into sidebar filter")
	}
}

func TestMessageSearchCheckboxCombinesAndCancels(t *testing.T) {
	f := newFakeSource(t)
	key := f.rows[1].Key
	f.events[key] = []engine.Event{{Type: engine.TypeAssistant, Text: "check pricing again", TurnID: "pricing-reply"}}
	src := &messageSearchSource{fakeSource: f}
	a := New(src)
	w := ui.NewTester(a.View, 760, 520)
	w.Frame()
	w.Key(ui.Cmd, ui.KeyK)
	w.Frame()
	w.Type("pricing")
	w.Frame()
	const checkbox = "同时搜索消息内容"
	if _, ok := w.AccessByRole(ui.RoleCheckBox, checkbox); !ok || a.includeMessages || len(src.reads) > 0 {
		t.Fatal("expected an unchecked content checkbox")
	}
	clickAccess(t, w, checkbox)
	w.Frame()
	if !w.HasText(f.rows[0].Title) || !w.HasText(f.rows[1].Title) || a.messageSearch == nil || len(a.messageSearch.hits) != 1 {
		t.Fatal("expected both title and message results")
	}
	w.Key(0, ui.KeyDown)
	w.Frame()
	if a.pickIndex != 1 {
		t.Fatal("keyboard did not cross into messages")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a.messageSearch.cancel = cancel
	clickAccess(t, w, checkbox)
	w.Frame()
	if ctx.Err() == nil || a.messageSearch != nil || a.pickIndex != 0 || a.pickQuery != "pricing" || !w.HasText(f.rows[0].Title) {
		t.Fatal("unchecking should cancel search and keep title matches")
	}
	clickAccess(t, w, checkbox)
	w.Frame()
	w.Key(0, ui.KeyDown)
	w.Frame()
	w.Key(0, ui.KeyEnter)
	w.Frame()
	w.Frame()
	if a.tabs.right != "" || a.pickOpen != "" || a.selected != key || len(a.tabs.keys) != 2 {
		t.Fatal("enter did not open the message result in a tab")
	}
	w.Key(ui.Cmd, ui.KeyK)
	w.Frame()
	if a.includeMessages || a.pickQuery != "" {
		t.Fatal("new search did not start in title mode")
	}
}

type revokedPageSearch struct{ *messageSearchSource }

func (*revokedPageSearch) ReadEarlier(context.Context, string, int64, int) (source.ConversationWindow, error) {
	return source.ConversationWindow{Revoked: true}, nil
}

func TestSearchRevocationDropsPublishedExcerpts(t *testing.T) {
	f := newFakeSource(t)
	key := f.rows[1].Key
	a := New(&revokedPageSearch{&messageSearchSource{fakeSource: f}})
	s := &messageSearch{query: "excerpt", hits: []messageHit{{key: key, match: "secret excerpt"}, {key: "other", match: "safe excerpt"}}, pages: []messageCursor{{key: key, before: 42}}}
	a.messageSearch = s
	a.searchMessageBatch(s, false)
	if len(s.hits) != 1 || s.hits[0].key != "other" || s.skipped != 1 {
		t.Fatal("revoked excerpt remained visible")
	}
}
