package view

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/source"
	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

const firstConversationPage = 200

// loadEarlierRows is how near the top of the transcript the reader is when
// the pane asks for the rest of the history: the rows at the top are the
// oldest it shows.
const loadEarlierRows = 2

type windowFollower interface {
	FollowWindow(context.Context, string, int, func(source.ConversationWindow)) error
}

type earlierReader interface {
	ReadEarlier(context.Context, string, int64, int) (source.ConversationWindow, error)
}

type conversationFeed struct {
	key        string
	cancel     context.CancelFunc
	tail       int
	loading    bool
	loadError  string
	hasEarlier bool
	loaded     int
	previous   int64
	base       int64
	earlier    []engine.Event
	recent     []engine.Event
	paging     bool
	drafts     bool
	// armed lets a page loaded at the top bring the next one: the list keeps
	// the reader's row in place, so right after a page they are still near
	// the top. They arm it again by scrolling away or further up.
	armed bool
	// top is the first row the list showed in the last frame.
	top int
}

// autoloadEarlier runs on the window thread after the transcript is built.
// Reading back to the top of the pane asks for the rest of the history, as
// the mobile client does: the list reports the rows it shows, and a reader
// who scrolls to the oldest of them gets the page before it. Rows loaded
// that way go above the reader's row, which the list keeps in place, so the
// pane does not jump away from what they are reading.
func (a *App) autoloadEarlier(rows int) {
	feed := a.conversationFeed
	if feed == nil || feed.key != a.selected || !feed.hasEarlier ||
		feed.loading || feed.paging || feed.loadError != "" {
		return
	}
	src, ok := a.src.(windowFollower)
	if !ok {
		return
	}
	first, last := a.chat.Visible()
	if last < first {
		return
	}
	// A transcript shorter than the pane has room for the page before it and
	// nothing above it to scroll into, so it reads on until it fills.
	short := first == 0 && last >= rows-1
	// A page read at the top leaves the reader's row at the top: the same
	// rows are still shown, now with older ones above. Arm the next page
	// once they scroll away or further up, so one page does not chain into
	// the next on its own.
	if short || first > loadEarlierRows || feed.top > first {
		feed.armed = true
	}
	feed.top = first
	if feed.armed && (short || first <= loadEarlierRows) {
		feed.armed = false
		a.loadEarlier(src, feed)
	}
}

func (a *App) loadEarlier(src windowFollower, feed *conversationFeed) {
	reader, ok := src.(earlierReader)
	if !ok || feed.previous == 0 {
		a.startConversationFeed(src, feed.key, feed.tail*2)
		return
	}
	before := feed.previous
	feed.paging, feed.loadError = true, ""
	win := a.win
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		page, err := reader.ReadEarlier(ctx, feed.key, before, firstConversationPage)
		win.Update(func() {
			if a.conversationFeed != feed || feed.previous != before || !feed.paging {
				return
			}
			feed.paging = false
			if errors.Is(err, store.ErrHistoryCursor) {
				a.startConversationFeed(src, feed.key, firstConversationPage)
				return
			}
			if err != nil {
				feed.loadError = err.Error()
			} else if row, ok := a.session(feed.key); ok {
				feed.earlier = slices.Concat(page.Events, feed.earlier)
				feed.previous, feed.hasEarlier = page.Previous, page.HasEarlier
				a.applyEvents(row, engine.CanonicalizeWindow(slices.Concat(feed.earlier, feed.recent)))
				a.applyTurnResults(feed.key, page.Results)
			}
			win.Invalidate()
		})
	}()
}

func (a *App) stopConversationFeed() {
	if feed := a.conversationFeed; feed != nil {
		feed.cancel()
		a.conversationFeed = nil
		if feed.drafts {
			delete(a.details, feed.key)
			if a.selected == feed.key {
				a.detail = nil
			}
		}
	}
}

// syncConversationFeed runs on the window thread when the visible pane changes.
func (a *App) syncConversationFeed() {
	src, ok := a.src.(windowFollower)
	if !ok || a.win == nil {
		return
	}
	key := a.selected
	if key == "" || a.settings != nil || a.newChat != nil {
		a.stopConversationFeed()
		return
	}
	if a.conversationFeed != nil && a.conversationFeed.key == key {
		return
	}
	a.startConversationFeed(src, key, firstConversationPage)
}

func (a *App) startConversationFeed(src windowFollower, key string, tail int) {
	ctx, cancel := context.WithCancel(context.Background())
	feed := &conversationFeed{key: key, cancel: cancel, tail: tail, loading: true}
	if previous := a.conversationFeed; previous != nil && previous.key == key {
		previous.cancel()
		feed.loaded, feed.drafts, feed.hasEarlier = previous.loaded, previous.drafts, previous.hasEarlier
	} else {
		a.stopConversationFeed()
	}
	a.conversationFeed = feed
	a.detailLoading = a.detail == nil
	win := a.win
	go func() {
		for ctx.Err() == nil {
			err := src.FollowWindow(ctx, key, tail, func(page source.ConversationWindow) {
				win.Update(func() {
					if a.conversationFeed != feed || a.selected != key {
						return
					}
					if page.Revoked {
						feed.earlier, feed.recent, feed.paging = nil, nil, false
						feed.previous, feed.hasEarlier = 0, false
						a.clearTurnResults()
						delete(a.details, key)
						delete(a.costs, key)
						a.detail = nil
						a.detailLoading = false
						a.detailErr = "会话已删除或无权读取"
						win.Invalidate()
						return
					}
					if len(page.Results) > 0 && page.Events == nil && page.Status == "" {
						a.applyTurnResults(key, page.Results)
						win.Invalidate()
						return
					}
					row, ok := a.session(key)
					if !ok || page.Cached && a.detail != nil && len(page.Events) <= feed.loaded {
						return
					}
					if page.Status != "" && !page.Cached {
						row.Status = page.Status
					}
					// A tail longer than the first page is the window growing
					// to older messages.
					widened := tail > firstConversationPage
					feed.loaded = len(page.Events)
					if page.Reset || (feed.base != 0 && page.Previous != feed.base) || len(feed.earlier) == 0 && !feed.paging {
						feed.earlier, feed.paging = nil, false
						feed.previous, feed.hasEarlier = page.Previous, page.HasEarlier
					}
					feed.base, feed.recent = page.Previous, page.Events
					// A page is a window of its own, so a widened one has
					// all it asked for: the live stream only adds to it.
					if feed.loading && (!page.Cached || widened) {
						feed.loading, feed.loadError = false, ""
					}
					feed.drafts = slices.ContainsFunc(page.Events, func(event engine.Event) bool {
						return event.Type == engine.TypeAssistantDelta || event.Type == engine.TypeThinkingDelta
					})
					a.applyEvents(row, engine.CanonicalizeWindow(slices.Concat(feed.earlier, feed.recent)))
					if len(page.Results) > 0 {
						a.applyTurnResults(key, page.Results)
					}
					a.detailLoading = false
					if !page.Cached {
						at := row.Updated
						for _, event := range page.Events {
							if event.Type != engine.TypeAssistantDelta && event.Type != engine.TypeThinkingDelta && event.Time.After(at) {
								at = event.Time
							}
						}
						a.markRead(key, at)
					}
					win.Invalidate()
				})
			})
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				win.Update(func() {
					if a.conversationFeed != feed {
						return
					}
					if feed.loading {
						feed.loading, feed.loadError = false, err.Error()
					}
					if a.detail == nil && a.detailErr == "" {
						a.detailLoading = false
						a.detailErr = err.Error()
					}
					win.Invalidate()
				})
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}()
}
