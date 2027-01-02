package view

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/present"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/egoist/mygo/ui"
)

// MyGo keeps the keyed top row and its pixel offset in ListState. Keep
// only recent positions away from the tail, without retaining transcripts
// through the per-frame Key closure.
type chatPlace struct {
	session string
	row     any
	list    *ui.ListState
}

func (a *App) parkChat() {
	if a.chatOwner != "" && a.chatOwner == a.selected && a.theme != paperPalette && !a.chat.AtEnd() && a.chat.Key != nil {
		if first, last := a.chat.Visible(); first <= last {
			row := a.chat.Key(first)
			a.chat.Key = nil
			if len(a.chatPlaces) >= recentLimit {
				a.chatPlaces = slices.Delete(a.chatPlaces, 0, 1)
			}
			a.chatPlaces = append(a.chatPlaces, chatPlace{a.selected, row, a.chat})
		}
	}
	a.chatOwner = ""
	a.chat = &ui.ListState{}
}

// Wait for the row before giving MyGo the saved state. Laying it out on
// an incomplete tail would replace the anchor with an unrelated row.
func (a *App) resumingChat(c *ui.Context, turns []*model.Turn) bool {
	i := slices.IndexFunc(a.chatPlaces, func(p chatPlace) bool { return p.session == a.selected })
	if i < 0 {
		return false
	}
	p := a.chatPlaces[i]
	if a.scrollToLast && a.completions.target.Session == "" && a.paper.jump == "" && a.theme != paperPalette {
		for j, turn := range turns {
			if turnKey(turn, j) == p.row {
				a.chat, a.scrollToLast = p.list, false
				break
			}
		}
		feed := a.conversationFeed
		if a.scrollToLast && feed != nil && feed.key == p.session && feed.loadError == "" {
			wait := feed.loading || feed.summaryPending || feed.paging
			if src, ok := a.src.(windowFollower); ok && !wait && feed.earlierAvailable() {
				a.loadEarlier(src, feed)
				wait = true
			}
			if wait {
				skip := false
				ui.Row(c).Grow(1).FillWidth().Center().Gap(8).Children(func() {
					ui.Spinner(c).Label("正在恢复阅读位置")
					skip = ui.Button(c, "直接看最新消息").Clicked()
				})
				if !skip {
					return true
				}
			}
		}
	}
	a.chatPlaces = slices.Delete(a.chatPlaces, i, i+1)
	return false
}

// openSession loads a session's structured detail, prices it once, and keeps
// the result for the sidebar row and for returning to it.
func (a *App) openSession(key string) {
	// Switching the searched peer to the main pane can load older history.
	if hit := a.tabs.searchHit; hit != nil && key == a.tabs.right && key == hit.key && hit.turn != "" {
		a.openMessageHit(*hit)
		return
	}
	a.completions.target = source.TurnCompletion{}
	a.openSessionRoute(key)
}

func (a *App) openSessionRoute(key string) {
	a.openSessionWithDraft(key, false)
}

func (a *App) composerDraftKey() string {
	if a.reviews.draftOwner != "" {
		return a.reviews.draftOwner
	}
	return a.selected
}

// A task recipient can change while the draft still belongs to the session
// where it was written. Opening a conversation from the sidebar restores its own draft.
func (a *App) openSessionWithDraft(key string, keepDraft bool) {
	a.completions.searchTarget = false
	a.closeBoard()
	if key == "" {
		return
	}
	// Opening a session leaves the new-conversation window, even when the
	// clicked row is the one that was open before it.
	a.leaveNewChat()
	a.settings = nil
	a.assistant = nil
	a.recap = nil
	a.pruneRecent(time.Now())
	s, ok := a.session(key)
	if !ok {
		return
	}
	// A session this window is still starting has no transcript to read; its
	// pane is the first message waiting for the source.
	if sh := a.shellAt(key); sh != nil {
		a.selectShell(sh)
		return
	}
	if a.btw != nil && a.btw.key != key {
		a.closeBTW()
	}
	a.reviews.overview = store.Ref{}
	a.reviews.histories = nil
	a.reviews.create = nil
	a.reviews.picker = nil
	a.reviews.jump = nil
	a.slash = slashState{}
	a.quota = nil
	if a.pickOpen == "watch" || a.pickOpen == "approval" || a.pickOpen == "new-approval" {
		a.pickOpen = ""
	}
	if a.filePane != nil && a.filePane.origin.Key != "" {
		a.filePane = nil
	}
	// Text typed but not sent belongs to the session it was typed in; it comes
	// back when that session is opened again. Clicking the open session is not
	// a switch, so it leaves the draft alone.
	if a.selected != "" && a.selected != key {
		a.clearTurnResults()
	}
	owner := a.composerDraftKey()
	if keepDraft {
		a.reviews.draftOwner = owner
	} else if owner != "" && owner != key {
		a.drafts[owner] = a.draft
		a.attachmentDrafts[owner] = a.attachments
		a.quoteDrafts[owner] = a.quotes
		a.draft = a.drafts[key]
		a.attachments = append([]string(nil), a.attachmentDrafts[key]...)
		a.quotes = slices.Clone(a.quoteDrafts[key])
		a.annotations = annotationPanel{}
	}
	if !keepDraft || owner == key {
		a.reviews.draftOwner = ""
	}
	// A saved draft is already edited text: Up moves inside it instead of
	// replacing it. An empty composer is fresh, so Up may walk the history.
	if strings.TrimSpace(a.draft) != "" || len(a.attachments) > 0 {
		a.markEditing(key)
	} else {
		a.resetComposer(key)
	}
	a.completions.rendered = nil
	if a.selected != key {
		a.rememberPaperPlace()
		a.paper.candidate = source.PaperPlace{}
		a.paper.jump = ""
		a.paper.panel = paperBookmarkPanel{}
		if place := a.paper.marks.Places[key]; a.completions.target.Session == "" && place.Message != "" && (a.theme == paperPalette || place.Pinned) {
			a.paper.jump = key
		}
	}
	if a.selected != key && !keepDraft {
		a.parkChat()
	}
	a.tabSelected(key)
	if a.selected != key {
		a.approvalEdit = nil
	}
	a.selected = key
	a.setSelected(key)
	a.refreshQueued(key)
	a.detailErr = ""
	a.detailLoading = false
	a.sendErr = ""
	a.receipt = ""
	a.chat.FollowEnd = false
	a.scrollToLast = true

	d, cached := a.details[key]
	if cached {
		d.Session = s
		a.observeLiveTurn(d)
	}
	a.detail = d
	_, windowStream := a.src.(windowFollower)
	if windowStream {
		a.stopConversationFeed()
		a.detailLoading = !cached
		a.syncConversationFeed()
	} else if a.completions.target.Session == key || !cached || s.Unread || s.Updated.After(d.LoadedThrough) {
		if a.win == nil {
			a.readSessionNow(s)
		} else {
			a.detailLoading = true
			go a.readSession(s)
		}
	}

	a.modelChoice = s.Model
	a.sessionModel = s.Model
	if a.modelChoice == "" {
		a.modelChoice = "默认"
	}
	a.effortChoice = s.Effort
	a.sessionEffort = s.Effort
	if a.effortChoice == "" {
		a.effortChoice = "默认"
	}
}

// readSessionNow reads a transcript on the calling thread. Startup and tests
// use it, before a frame could be blocked.
func (a *App) readSessionNow(s model.Session) {
	events, err := a.src.Events(context.Background(), s.Key)
	if err != nil {
		a.detail = nil
		a.detailErr = err.Error()
	} else {
		a.applyEvents(s, events)
		a.markRead(s.Key, readThrough(s, events))
	}
}

// readSession reads one in the background and shows it only if it is still
// the session on screen when the read returns.
func (a *App) readSession(s model.Session) {
	events, err := a.src.Events(context.Background(), s.Key)
	a.onMain(func() {
		if a.selected != s.Key {
			return
		}
		a.detailLoading = false
		if err != nil {
			a.detail = nil
			a.detailErr = err.Error()
		} else if row, ok := a.session(s.Key); ok {
			a.applyEvents(row, events)
			a.detail.LoadedThrough = readThrough(s, events)
			a.markRead(s.Key, a.detail.LoadedThrough)
		}
		if a.win != nil {
			a.win.Invalidate()
		}
	})
}

// readThrough is how far opening a session read it: the row's update time,
// or the last event when it is newer.
func readThrough(s model.Session, events []engine.Event) time.Time {
	at := s.Updated
	if len(events) > 0 && events[len(events)-1].Time.After(at) {
		at = events[len(events)-1].Time
	}
	return at
}

// applyEvents rebuilds one session's detail. It preserves the open tool cards
// and thinking blocks across a live refresh, so a running turn does not close
// what the user opened.
func (a *App) applyEvents(s model.Session, events []engine.Event) {
	// The message the composer echoed has reached the transcript; the real
	// event takes over from here. The echo is kept only while the collected
	// events cannot show the message itself.
	if echo, ok := a.echo[s.Key]; ok && echoLanded(echo, events) {
		delete(a.echo, s.Key)
	}
	d := present.Detail(s, events)
	feed := a.conversationFeed
	summary := feed != nil && feed.key == s.Key && (feed.summaryMode || feed.summaryPending)
	if summary && feed.summaryMode {
		present.Summaries(d, feed.summaries, feed.loadedTurns)
	}
	a.dropStartedPending(d, events)
	d.LoadedThrough = readThrough(s, events)
	preserveOpen(a.details[s.Key], d)
	a.details[s.Key] = d
	a.retractUnsent(d)
	if summary {
		a.applySummaryCost(feed, d)
	} else {
		a.costs[s.Key] = d.Cost
	}
	a.observeLiveTurn(d)
	if a.selected == s.Key {
		if c := a.fileStatCache; c != nil && !s.Remote && len(events) > 0 && (events[len(events)-1].Type == engine.TypeToolResult || events[len(events)-1].Type == engine.TypeAssistant) {
			c.missingBefore = time.Now()
		}
		a.detail = d
		a.detailErr = ""
	}
}

// preserveOpen copies the expanded state of matching turns and blocks. A turn
// is matched by its transcript key, so prepending older rows does not hand one
// turn's open state to another; a block is matched by tool identity or by its
// position among thinking blocks.
func preserveOpen(old, next *model.Detail) {
	if old == nil || next == nil || old.Session.Key != next.Session.Key {
		return
	}
	type toolState struct{ step, group bool }
	type turnState struct {
		open, checkOpen, promptOpen bool
		tools                       map[string]toolState
		thinking                    []bool
	}
	states := make(map[string]*turnState, len(old.Turns))
	for i, turn := range old.Turns {
		key := turnStableKey(turn)
		if key == "" {
			key = "#" + strconv.Itoa(i)
		}
		st := &turnState{open: turn.Open, checkOpen: turn.CheckOpen, promptOpen: turn.PromptOpen, tools: map[string]toolState{}}
		for _, block := range turn.Blocks {
			switch {
			case block.Kind == model.BlockTool && block.Tool != nil:
				if block.Open || block.Tool.Open {
					key := block.Tool.CallID + "|" + block.Tool.Name + "|" + block.Tool.Summary
					st.tools[key] = toolState{block.Open, block.Tool.Open}
				}
			case block.Kind == model.BlockThinking || block.Steps != nil:
				st.thinking = append(st.thinking, block.Open)
			}
		}
		states[key] = st
	}
	for i, turn := range next.Turns {
		key := turnStableKey(turn)
		if key == "" {
			key = "#" + strconv.Itoa(i)
		}
		st := states[key]
		if st == nil {
			continue
		}
		turn.Open, turn.CheckOpen, turn.PromptOpen = st.open, st.checkOpen, st.promptOpen
		n := 0
		for _, block := range turn.Blocks {
			switch {
			case block.Kind == model.BlockTool && block.Tool != nil:
				state := st.tools[block.Tool.CallID+"|"+block.Tool.Name+"|"+block.Tool.Summary]
				block.Open, block.Tool.Open = state.step, state.group
			case block.Kind == model.BlockThinking || block.Steps != nil:
				if n < len(st.thinking) {
					block.Open = st.thinking[n]
				}
				n++
			}
		}
	}
}
