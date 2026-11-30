package view

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/present"
	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

// openSession loads a session's structured detail, prices it once, and keeps
// the result for the sidebar row and for returning to it.
func (a *App) openSession(key string) {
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
	if key == "" {
		return
	}
	// Opening a session leaves the new-conversation window, even when the
	// clicked row is the one that was open before it.
	a.newChat = nil
	a.settings = nil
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
	a.reviews.overview = store.Ref{}
	a.reviews.histories = nil
	a.reviews.create = nil
	a.slash = slashState{}
	a.quota = nil
	if a.pickOpen == "watch" {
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
	a.dropStartedPending(events)
	// The message the composer echoed has reached the transcript; the real
	// event takes over from here. The echo is kept only while the collected
	// events cannot show the message itself.
	if echo, ok := a.echo[s.Key]; ok && echoLanded(echo, events) {
		delete(a.echo, s.Key)
	}
	d := present.Detail(s, events)
	d.LoadedThrough = readThrough(s, events)
	preserveOpen(a.details[s.Key], d)
	a.details[s.Key] = d
	a.costs[s.Key] = d.Cost
	a.observeLiveTurn(d)
	if a.selected == s.Key {
		a.detail = d
		a.detailErr = ""
	}
}

// preserveOpen copies the expanded state of matching blocks by position and
// tool identity. Positions are stable in an append-only transcript.
func preserveOpen(old, next *model.Detail) {
	if old == nil || next == nil || old.Session.Key != next.Session.Key {
		return
	}
	tools := map[string]bool{}
	var thinking []bool
	for _, turn := range old.Turns {
		for _, block := range turn.Blocks {
			switch {
			case block.Kind == model.BlockTool && block.Tool != nil:
				if block.Open {
					tools[block.Tool.CallID+"|"+block.Tool.Name+"|"+block.Tool.Summary] = true
				}
			case block.Kind == model.BlockThinking:
				thinking = append(thinking, block.Open)
			}
		}
	}
	// Transcripts are append-only, so a turn keeps its position; that is
	// enough to carry whether the user folded it open.
	for i := range next.Turns {
		if i < len(old.Turns) {
			next.Turns[i].Open = old.Turns[i].Open
		}
	}
	n := 0
	for _, turn := range next.Turns {
		for _, block := range turn.Blocks {
			switch {
			case block.Kind == model.BlockTool && block.Tool != nil:
				block.Open = tools[block.Tool.CallID+"|"+block.Tool.Name+"|"+block.Tool.Summary]
			case block.Kind == model.BlockThinking:
				if n < len(thinking) {
					block.Open = thinking[n]
				}
				n++
			}
		}
	}
}
