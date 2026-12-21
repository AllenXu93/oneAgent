//go:build darwin || linux

package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

// Conversation identifies one native conversation and all its managed runs.
type Conversation struct {
	ID          string
	Ref         store.Ref
	Managed     []Session
	RootCreated time.Time
	NextChainAt time.Time
}

// Conversation resolves a conversation ID or a legacy managed ID to the same
// conversation. A conversation started by oneAgent keeps its first managed ID,
// even before the engine reports a native ID. Adopting a native conversation
// keeps the original engine-qualified ID.
func (m *Manager) Conversation(ctx context.Context, id string) (Conversation, error) {
	if err := ctx.Err(); err != nil {
		return Conversation{}, err
	}
	var ref store.Ref
	var requested string
	if store.IsLocalRef(id) {
		parsed, err := store.ParseLocalRef(id)
		if err != nil {
			return Conversation{}, err
		}
		ref = parsed
	} else {
		run, err := m.inspect(id)
		if err != nil {
			return Conversation{}, err
		}
		if run.NativeID == "" {
			return Conversation{ID: id, Managed: []Session{run}}, nil
		}
		ref = store.Ref{Engine: run.Engine, NativeID: run.NativeID}
		requested = run.ID
	}
	managed, err := m.conversationRuns(ref)
	if err != nil {
		return Conversation{}, err
	}
	c := Conversation{ID: ref.Engine + ":" + ref.NativeID, Ref: ref}
	for _, s := range managed {
		if s.ResumedFrom == "" {
			if requested != "" && hasRun(c.Managed, requested) {
				c.NextChainAt = s.Created
				break
			}
			c.ID, c.Managed, c.RootCreated = s.ID, nil, s.Created
		}
		c.Managed = append(c.Managed, s)
	}
	if len(c.Managed) > 0 {
		last := len(c.Managed) - 1
		run := c.Managed[last]
		if run.Status == StatusInProgress || run.Status == StatusHeld {
			checked, err := m.inspect(run.ID)
			if err != nil {
				return c, err
			}
			c.Managed[last] = checked
		}
	}
	return c, nil
}

// GhostRoot describes a deleted managed root run still known from durable
// local state (conversation_native), preserving chain boundaries on the
// (Created, ID) timeline after its run directory is removed.
type GhostRoot struct {
	ID      string
	Created time.Time
}

// ResolveChains partitions all surviving managed runs for ref together with
// any deleted ghost roots into chronologically ordered non-empty conversation
// chains using the same (Created, ID) timeline as Conversation().
// recordedOwners maps surviving run IDs to conversation IDs previously
// recorded for them in conversation_sources.
func (m *Manager) ResolveChains(ctx context.Context, ref store.Ref, ghosts []GhostRoot, recordedOwners map[string][]string) ([]Conversation, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ref.Engine == "" || ref.NativeID == "" {
		return nil, nil
	}
	managed, err := m.conversationRuns(ref)
	if err != nil || len(managed) == 0 {
		return nil, err
	}
	liveIDs := make(map[string]bool, len(managed))
	for _, s := range managed {
		liveIDs[s.ID] = true
	}
	type timelineItem struct {
		id      string
		created time.Time
		isGhost bool
		run     Session
	}
	items := make([]timelineItem, 0, len(managed)+len(ghosts))
	for _, s := range managed {
		items = append(items, timelineItem{id: s.ID, created: s.Created, run: s})
	}
	seenGhost := map[string]bool{}
	for _, g := range ghosts {
		if g.ID == "" || store.IsLocalRef(g.ID) || liveIDs[g.ID] || g.Created.IsZero() || seenGhost[g.ID] {
			continue
		}
		seenGhost[g.ID] = true
		items = append(items, timelineItem{id: g.ID, created: g.Created, isGhost: true})
	}
	slices.SortFunc(items, func(a, b timelineItem) int {
		if order := a.created.Compare(b.created); order != 0 {
			return order
		}
		return strings.Compare(a.id, b.id)
	})

	nativeKey := ref.Engine + ":" + ref.NativeID
	var leadingNative *Conversation
	var ordered []*Conversation
	chainByID := map[string]*Conversation{}
	chainByRun := map[string]*Conversation{}

	// Pass 1: register all live and ghost roots in timeline order so recorded
	// owners can resolve even across identical timestamps.
	for _, it := range items {
		if it.isGhost || it.run.ResumedFrom == "" {
			ch := &Conversation{ID: it.id, Ref: ref, RootCreated: it.created}
			ordered = append(ordered, ch)
			chainByID[it.id] = ch
			if it.isGhost {
				chainByRun[it.id] = ch
			}
		}
	}
	ensureLeading := func() *Conversation {
		if leadingNative == nil {
			leadingNative = &Conversation{ID: nativeKey, Ref: ref}
			chainByID[nativeKey] = leadingNative
		}
		return leadingNative
	}

	// Pass 2: assign every surviving run to its chain.
	var current *Conversation
	for _, it := range items {
		if it.isGhost {
			current = chainByID[it.id]
			continue
		}
		s := it.run
		if s.ResumedFrom == "" {
			ch := chainByID[s.ID]
			ch.Managed = append(ch.Managed, s)
			chainByRun[s.ID] = ch
			current = ch
			continue
		}
		var target *Conversation
		if s.ResumedFrom != ref.NativeID && !store.IsLocalRef(s.ResumedFrom) {
			if ch := chainByRun[s.ResumedFrom]; ch != nil {
				target = ch
			} else if ch := chainByID[s.ResumedFrom]; ch != nil {
				target = ch
			}
		}
		if target == nil {
			if owners := recordedOwners[s.ID]; len(owners) > 0 {
				for _, owner := range owners {
					if owner != "" && !store.IsLocalRef(owner) {
						if ch := chainByID[owner]; ch != nil {
							// Never let a stale pre-upgrade owner record pull a
							// resumed run backward across a later root on the
							// (Created, ID) timeline that already started before
							// this run.
							if current != nil && !current.RootCreated.IsZero() && !ch.RootCreated.IsZero() {
								if cmp := ch.RootCreated.Compare(current.RootCreated); cmp < 0 || (cmp == 0 && ch.ID < current.ID) {
									continue
								}
							}
							target = ch
							break
						}
					}
				}
				if target == nil && (current == nil || current == leadingNative) && slices.Contains(owners, nativeKey) {
					target = ensureLeading()
				}
			}
		}
		if target == nil {
			if current != nil {
				target = current
			} else {
				target = ensureLeading()
				current = target
			}
		}
		target.Managed = append(target.Managed, s)
		chainByRun[s.ID] = target
	}

	// Compute NextChainAt across the full ordered root timeline (including
	// deleted ghost roots whose resumed runs were also removed) before
	// dropping empty ghost chains, so earlier chains never re-absorb native
	// events belonging to a later deleted chain.
	for i := 0; i < len(ordered)-1; i++ {
		nextAt := ordered[i+1].RootCreated
		if nextAt.IsZero() && len(ordered[i+1].Managed) > 0 {
			nextAt = ordered[i+1].Managed[0].Created
		}
		ordered[i].NextChainAt = nextAt
	}
	out := make([]Conversation, 0, len(ordered)+1)
	if leadingNative != nil && len(leadingNative.Managed) > 0 {
		leadingNative.RootCreated = leadingNative.Managed[0].Created
		if len(ordered) > 0 {
			nextAt := ordered[0].RootCreated
			if nextAt.IsZero() && len(ordered[0].Managed) > 0 {
				nextAt = ordered[0].Managed[0].Created
			}
			leadingNative.NextChainAt = nextAt
		}
		out = append(out, *leadingNative)
	}
	for _, ch := range ordered {
		if len(ch.Managed) > 0 {
			out = append(out, *ch)
		}
	}
	return out, nil
}

// RefreshConversation updates the latest managed run in c when it is still
// active or held so callers observe current worker status.
func (m *Manager) RefreshConversation(ctx context.Context, c Conversation) (Conversation, error) {
	if err := ctx.Err(); err != nil {
		return Conversation{}, err
	}
	if len(c.Managed) == 0 {
		return c, nil
	}
	last := len(c.Managed) - 1
	if c.Managed[last].Status == StatusInProgress || c.Managed[last].Status == StatusHeld {
		checked, err := m.inspect(c.Managed[last].ID)
		if err != nil {
			return c, err
		}
		c.Managed[last] = checked
	}
	return c, nil
}

// SurvivingChain resolves the surviving resumed managed runs in ref that
// belonged to the chain rooted at deletedRootID (whose own directory was
// removed), preserving deletedRootID as Conversation.ID and never selecting an
// unrelated run chain (ResumedFrom == "") under the same native ref.
// knownRunIDs lists worker run IDs previously recorded under deletedRootID in
// conversation_sources so a deleted later root still finds its resumed runs
// when an earlier independent root exists. minCreated bounds the leading
// prefix fallback so runs created before deletedRootID are never adopted.
func (m *Manager) SurvivingChain(ctx context.Context, ref store.Ref, deletedRootID string, knownRunIDs []string, minCreated time.Time) (Conversation, bool, error) {
	if err := ctx.Err(); err != nil {
		return Conversation{}, false, err
	}
	if ref.Engine == "" || ref.NativeID == "" || deletedRootID == "" {
		return Conversation{}, false, nil
	}
	managed, err := m.conversationRuns(ref)
	if err != nil || len(managed) == 0 {
		return Conversation{}, false, err
	}
	// First check for runs explicitly chaining via ResumedFrom == deletedRootID
	// (or transitively from them).
	chainIDs := map[string]bool{deletedRootID: true}
	var chain []Session
	for _, s := range managed {
		if s.ResumedFrom != "" && chainIDs[s.ResumedFrom] {
			chain = append(chain, s)
			chainIDs[s.ID] = true
		}
	}
	// Next match surviving resumed runs recorded under deletedRootID in
	// conversation_sources, collecting any subsequent resumed runs in the same
	// contiguous segment before the next independent root (ResumedFrom == "").
	known := make(map[string]bool, len(knownRunIDs))
	for _, rid := range knownRunIDs {
		if rid != "" && rid != deletedRootID {
			known[rid] = true
		}
	}
	if len(chain) == 0 && len(known) > 0 {
		start := -1
		for i, s := range managed {
			if s.ResumedFrom != "" && known[s.ID] {
				start = i
				break
			}
		}
		if start >= 0 {
			for i := start; i < len(managed); i++ {
				if managed[i].ResumedFrom == "" {
					break
				}
				chain = append(chain, managed[i])
			}
		}
	}
	// In production, resumed runs record ResumedFrom == NativeID rather than
	// the previous managed run ID. When no other worker runs were recorded yet
	// and the leading root run (ResumedFrom == "") is deleted, its surviving
	// resumed runs are the leading ResumedFrom != "" prefix before any
	// independent newer chain starting with ResumedFrom == "". Skip any run
	// created strictly before deletedRootID's recorded start time.
	if len(chain) == 0 && len(known) == 0 {
		for _, s := range managed {
			if s.ResumedFrom == "" {
				break
			}
			if !minCreated.IsZero() && !s.Created.IsZero() && s.Created.Before(minCreated) {
				continue
			}
			chain = append(chain, s)
		}
	}
	if len(chain) == 0 {
		return Conversation{}, false, nil
	}
	last := len(chain) - 1
	if chain[last].Status == StatusInProgress || chain[last].Status == StatusHeld {
		checked, err := m.inspect(chain[last].ID)
		if err != nil {
			return Conversation{}, false, err
		}
		chain[last] = checked
	}
	return Conversation{ID: deletedRootID, Ref: ref, Managed: chain}, true, nil
}

func (m *Manager) conversationRuns(ref store.Ref) ([]Session, error) {
	entries, err := os.ReadDir(m.root)
	if err != nil {
		return nil, err
	}
	var runs []Session
	for _, entry := range entries {
		if !validID.MatchString(entry.Name()) {
			continue
		}
		// Skip unrelated finished runs. Read matches afresh so callers
		// never share mutable session fields with the list cache.
		cached, info, ok := m.cachedSession(entry.Name())
		if ok && (cached.Engine != ref.Engine || cached.NativeID != ref.NativeID) {
			continue
		}
		run, err := readSession(m.root, entry.Name())
		if errors.Is(err, ErrNotFound) {
			// The manager may be publishing a new session directory.
			continue
		}
		if err != nil {
			return nil, err
		}
		if run.Engine == ref.Engine && run.NativeID == ref.NativeID {
			runs = append(runs, run)
		} else {
			m.rememberSession(run, info)
		}
	}
	slices.SortFunc(runs, func(a, b Session) int {
		if order := a.Created.Compare(b.Created); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
	return runs, nil
}

// ManagedConversationID resolves a public ID to its current managed run. Explicit
// legacy run IDs can still address their original run.
func (m *Manager) ManagedConversationID(ctx context.Context, id string) (string, error) {
	c, err := m.Conversation(ctx, id)
	if err != nil {
		return "", err
	}
	if len(c.Managed) == 0 {
		return "", fail(ErrNotFound, "session %s has no managed run", id)
	}
	if !store.IsLocalRef(id) && id != c.ID {
		return id, nil
	}
	return c.Managed[len(c.Managed)-1].ID, nil
}

func hasRun(runs []Session, id string) bool {
	for _, run := range runs {
		if run.ID == id {
			return true
		}
	}
	return false
}

func conversationIDs(managed []Session) map[string]string {
	ids := make(map[string]string, len(managed))
	byNative := map[store.Ref]string{}
	for _, s := range managed {
		ref := store.Ref{Engine: s.Engine, NativeID: s.NativeID}
		id := byNative[ref]
		switch {
		case s.NativeID == "" || s.ResumedFrom == "":
			id = s.ID
		case id == "":
			id = ref.Engine + ":" + ref.NativeID
		}
		if s.NativeID != "" {
			byNative[ref] = id
		}
		ids[s.ID] = id
	}
	return ids
}

// WorkerEvents reads the worker's complete events with their end positions.
func (m *Manager) WorkerEvents(id string, after int64) ([]engine.Event, []int64, error) {
	dir, err := sessionDir(m.root, id)
	if err != nil {
		return nil, nil, err
	}
	return readTail(filepath.Join(dir, "events.jsonl"), after)
}

// WorkerEventsChecked verifies the live on-disk prefix hash [baseHint, after)
// and reads new complete events in one pass without re-reading immutable
// archived chunks, resetting from logical offset 0 if the live prefix or
// archive base changed.
func (m *Manager) WorkerEventsChecked(id string, baseHint, after int64, wantTailHash [32]byte) ([]engine.Event, []int64, int64, int64, bool, [32]byte, error) {
	dir, err := sessionDir(m.root, id)
	if err != nil {
		return nil, nil, 0, 0, false, [32]byte{}, err
	}
	return readTailChecked(filepath.Join(dir, "events.jsonl"), baseHint, after, wantTailHash)
}

// DaemonSocket locates the local API in the same private runtime directory as workers.
func (m *Manager) DaemonSocket() (string, error) {
	return DaemonSocket(m.root)
}

// DaemonSocket locates the local daemon's API socket for root in the same private
// runtime directory as workers.
func DaemonSocket(root string) (string, error) {
	dir, err := socketRuntimeDir(root)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "daemon.sock"), nil
}

// ExistingDaemonSocket resolves the daemon socket without preparing the state directory.
func ExistingDaemonSocket(root string) (string, error) {
	if err := checkPrivateDir(root, "state"); err != nil {
		return "", err
	}
	dir, err := readSocketRoot(filepath.Join(root, "socket-root"))
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "daemon.sock"), nil
}
