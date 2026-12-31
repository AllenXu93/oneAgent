//go:build darwin || linux

package daemon

import (
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

const (
	conversationCacheEntries   = 32
	conversationCachePageBytes = 1 << 20
	conversationCacheRawTail   = 256
)

type conversationPageKey struct {
	id             string
	tail           int
	summary        bool
	includeReplies bool
}

type conversationPageVersion struct {
	journal                       local.ConversationVersion
	status, turnID, model, effort string
}

type cachedConversationPage struct {
	version conversationPageVersion
	saved   time.Time
	page    store.Transcript
}

// conversationCache only holds first pages of the committed journal. The
// journal token also covers writes made by another process using this store.
// Stored pages are immutable. The daemon socket only encodes them.
type conversationCache struct {
	mu    sync.Mutex
	pages map[conversationPageKey]cachedConversationPage
}

func (c *conversationCache) get(key conversationPageKey, version conversationPageVersion) (store.Transcript, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.pages[key]
	if !ok || entry.version != version || time.Since(entry.saved) >= activeSessionTTL {
		return store.Transcript{}, false
	}
	return entry.page, true
}

func (c *conversationCache) put(key conversationPageKey, version conversationPageVersion, page store.Transcript) {
	size := len(page.Turns) * 1024
	for _, event := range page.Events {
		size += eventBytes(event)
	}
	for _, turn := range page.Turns {
		size += len(turn.User) + len(turn.Reply) + messagePartBytes(turn.ReplyParts) + messagePartBytes(turn.Images)
		for _, notice := range turn.Notices {
			size += len(notice)
		}
	}
	if size == 0 || size > conversationCachePageBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.pages[key]; !exists && len(c.pages) >= conversationCacheEntries {
		var oldest conversationPageKey
		var saved time.Time
		for key, entry := range c.pages {
			if saved.IsZero() || entry.saved.Before(saved) {
				oldest, saved = key, entry.saved
			}
		}
		delete(c.pages, oldest)
	}
	c.pages[key] = cachedConversationPage{version: version, saved: time.Now(), page: page}
}

func messagePartBytes(parts []engine.MessagePart) int {
	size := 0
	for _, part := range parts {
		size += 128 + len(part.Text) + len(part.AttachmentID)
	}
	return size
}

func eventBytes(event engine.Event) int {
	return 512 + len(event.Text) + len(event.Output) + len(event.Input) + len(event.Raw) +
		len(event.Command) + len(event.OldText) + len(event.NewText) + messagePartBytes(event.Parts)
}

func (c *conversationCache) expire(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, entry := range c.pages {
		if now.Sub(entry.saved) >= activeSessionTTL {
			delete(c.pages, key)
		}
	}
}
