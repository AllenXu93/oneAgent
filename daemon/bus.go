//go:build darwin || linux

package daemon

import "sync"

// busDirtyLimit bounds the conversations the bus remembers between wakes. A
// burst larger than this cannot be named reliably, so subscribers do one full
// alignment instead. The limit is shared by every open subscription.
const busDirtyLimit = 8192

// Bus carries invalidation notices between writers and subscribers. A notice is
// only a key and a revision: the subscriber reads SQLite itself after waking,
// so there is one state, not a copy that can disagree with the store.
//
// One key keeps its latest revision. Subscribers wake once and see everything
// that changed since their cursor; dropping an intermediate wake loses no
// state. The bus is in memory and does not survive a daemon restart; startup
// alignment is what makes a new subscriber current.
type Bus struct {
	mu       sync.Mutex
	rev      uint64
	dirty    map[string]uint64
	listRev  uint64
	overflow uint64
	subs     map[uint64]chan struct{}
	next     uint64
}

// BusChanges is everything a subscriber missed since its cursor. Overflow means
// the named set is incomplete; the subscriber must align fully.
type BusChanges struct {
	Keys     []string
	List     bool
	Next     uint64
	Overflow bool
}

func newBus() *Bus {
	return &Bus{dirty: map[string]uint64{}, subs: map[uint64]chan struct{}{}}
}

// PublishConversation reports that a conversation's transcript may have
// changed without changing the row the session list shows. A window following
// that conversation wakes and reads it; the list feed does not rebuild.
func (b *Bus) PublishConversation(keys ...string) { b.publish(keys, false) }

// PublishList reports that this machine's session list may have changed.
func (b *Bus) PublishList() { b.publish(nil, true) }

// PublishConversations reports conversation changes that also change the list
// row a window shows, such as a collected commit or a status change.
func (b *Bus) PublishConversations(keys ...string) { b.publish(keys, true) }

func (b *Bus) publish(keys []string, list bool) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.rev++
	rev := b.rev
	for _, key := range keys {
		if key != "" {
			b.dirty[key] = rev
		}
	}
	if list {
		b.listRev = rev
	}
	if len(b.dirty) > busDirtyLimit {
		// The named set is no longer trustworthy. Keep the revision so every
		// subscriber notices, and let a full alignment repair the state.
		b.overflow = rev
		clear(b.dirty)
	}
	subs := make([]chan struct{}, 0, len(b.subs))
	for _, ch := range b.subs {
		subs = append(subs, ch)
	}
	b.mu.Unlock()

	// A channel holds one pending wake. A slow subscriber is woken once and
	// reads the latest state; it cannot make the publisher block.
	for _, ch := range subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// Subscribe returns a cursor and a channel that is woken when anything is
// published. The caller must call the returned function to stop subscribing.
func (b *Bus) Subscribe() (uint64, <-chan struct{}, func()) {
	b.mu.Lock()
	cursor := b.rev
	id := b.next
	b.next++
	ch := make(chan struct{}, 1)
	b.subs[id] = ch
	b.mu.Unlock()
	return cursor, ch, func() {
		b.mu.Lock()
		delete(b.subs, id)
		b.mu.Unlock()
	}
}

// ChangesSince returns the keys that changed after cursor, and whether a full
// alignment is needed instead.
func (b *Bus) ChangesSince(cursor uint64) BusChanges {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := BusChanges{Next: b.rev, List: b.listRev > cursor, Overflow: b.overflow > cursor}
	if out.Overflow {
		// The named keys were dropped when the bus overflowed.
		return out
	}
	for key, rev := range b.dirty {
		if rev > cursor {
			out.Keys = append(out.Keys, key)
		}
	}
	return out
}
