//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/pkg/turnreview"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

// reconcileEvery bounds how often an active conversation's merged view is
// republished. Deltas keep typing responsive in between.
const reconcileEvery = time.Second

func hasManagedRun(runs []session.Session, id string) bool {
	for _, run := range runs {
		if run.ID == id {
			return true
		}
	}
	return false
}

func isDeletedManagedRun(ctx context.Context, mgr *session.Manager, id string) bool {
	if mgr == nil || id == "" || store.IsLocalRef(id) {
		return false
	}
	_, err := mgr.Get(ctx, id)
	return errors.Is(err, session.ErrNotFound)
}

func trimForeignResumedTail(ctx context.Context, mgr *session.Manager, db *local.Store, c session.Conversation, startIdx int) session.Conversation {
	if db == nil || c.Ref.NativeID == "" || store.IsLocalRef(c.ID) || len(c.Managed) <= startIdx {
		return c
	}
	explicitChain := map[string]bool{c.ID: true}
	for i := 0; i < startIdx && i < len(c.Managed); i++ {
		explicitChain[c.Managed[i].ID] = true
	}
	trimmed := false
	for i := startIdx; i < len(c.Managed); i++ {
		run := c.Managed[i]
		if run.ResumedFrom == "" {
			break
		}
		if run.ResumedFrom != c.Ref.NativeID && explicitChain[run.ResumedFrom] {
			explicitChain[run.ID] = true
			continue
		}
		owners, err := db.ConversationOwnersForWorkerRun(ctx, c.Ref, run.ID)
		if err != nil || len(owners) == 0 || slices.Contains(owners, c.ID) {
			continue
		}
		foreign := false
		for _, owner := range owners {
			if owner != "" && owner != c.ID && !hasManagedRun(c.Managed[:i], owner) {
				foreign = true
				break
			}
		}
		if foreign {
			c.Managed = c.Managed[:i]
			trimmed = true
			break
		}
	}
	if trimmed && len(c.Managed) > 0 {
		last := len(c.Managed) - 1
		if c.Managed[last].Status == session.StatusInProgress || c.Managed[last].Status == session.StatusHeld {
			if checked, err := mgr.Get(ctx, c.Managed[last].ID); err == nil {
				c.Managed[last] = checked
			}
		}
	}
	return c
}

func deletedGhostRoots(ctx context.Context, mgr *session.Manager, roots []local.ConversationRootRecord, skipIDs map[string]bool) ([]session.GhostRoot, map[string]bool) {
	if len(roots) == 0 {
		return nil, nil
	}
	var ghosts []session.GhostRoot
	timed := map[string]bool{}
	for _, r := range roots {
		if r.Conversation == "" || store.IsLocalRef(r.Conversation) || skipIDs[r.Conversation] {
			continue
		}
		if !isDeletedManagedRun(ctx, mgr, r.Conversation) {
			continue
		}
		if !r.RootCreated.IsZero() {
			ghosts = append(ghosts, session.GhostRoot{ID: r.Conversation, Created: r.RootCreated})
			timed[r.Conversation] = true
		}
	}
	return ghosts, timed
}

func recordedOwnersForRef(ctx context.Context, db *local.Store, ref store.Ref, roots []local.ConversationRootRecord) map[string][]string {
	owners := map[string][]string{}
	addConv := func(conv string) {
		if conv == "" {
			return
		}
		runIDs, err := db.ConversationWorkerRunIDs(ctx, conv)
		if err != nil {
			return
		}
		for _, rid := range runIDs {
			if rid == "" || rid == conv {
				continue
			}
			if !slices.Contains(owners[rid], conv) {
				owners[rid] = append(owners[rid], conv)
			}
		}
	}
	addConv(ref.Engine + ":" + ref.NativeID)
	for _, r := range roots {
		addConv(r.Conversation)
	}
	return owners
}

func resolveConversation(ctx context.Context, mgr *session.Manager, db *local.Store, id string) (session.Conversation, error) {
	c, err := mgr.Conversation(ctx, id)
	if err != nil {
		if !errors.Is(err, session.ErrNotFound) || db == nil || store.IsLocalRef(id) {
			return c, err
		}
		ref, ok, rerr := db.ConversationNativeRef(ctx, id)
		if rerr != nil || !ok {
			return c, err
		}
		roots, _ := db.ConversationRootsForRef(ctx, ref)
		ghosts, timed := deletedGhostRoots(ctx, mgr, roots, nil)
		owners := recordedOwnersForRef(ctx, db, ref, roots)
		chains, cerr := mgr.ResolveChains(ctx, ref, ghosts, owners)
		if cerr != nil {
			return session.Conversation{}, cerr
		}
		for _, ch := range chains {
			if ch.ID == id {
				return mgr.RefreshConversation(ctx, ch)
			}
		}
		// If id was recorded as a timed ghost root and produced zero surviving
		// runs in ResolveChains, do not steal runs from sibling or earlier chains.
		if timed[id] {
			return c, err
		}
		// Untimed legacy deleted root (for example recorded only in
		// turn_completions before any snapshot): allow explicit ResumedFrom or
		// conversation_sources matches, or an unclaimed leading adopted prefix.
		known, _ := db.ConversationWorkerRunIDs(ctx, id)
		minCreated, _ := db.ConversationFirstEventTime(ctx, id)
		if chain, found, serr := mgr.SurvivingChain(ctx, ref, id, known, minCreated); serr != nil {
			return session.Conversation{}, serr
		} else if found {
			chain = trimForeignResumedTail(ctx, mgr, db, chain, 0)
			if len(chain.Managed) > 0 {
				// Never claim runs already placed onto a distinct root chain by ResolveChains.
				nativeKey := ref.Engine + ":" + ref.NativeID
				var filtered []session.Session
				for _, run := range chain.Managed {
					placedOther := false
					for _, ch := range chains {
						if ch.ID != nativeKey && ch.ID != id && hasManagedRun(ch.Managed, run.ID) {
							placedOther = true
							break
						}
					}
					if !placedOther {
						filtered = append(filtered, run)
					}
				}
				if len(filtered) > 0 {
					chain.Managed = filtered
					return mgr.RefreshConversation(ctx, chain)
				}
			}
		}
		return c, err
	}
	if db == nil || c.Ref.NativeID == "" {
		return c, nil
	}
	roots, _ := db.ConversationRootsForRef(ctx, c.Ref)
	if len(roots) == 0 {
		return c, nil
	}
	skip := make(map[string]bool, len(c.Managed))
	for _, run := range c.Managed {
		skip[run.ID] = true
	}
	ghosts, _ := deletedGhostRoots(ctx, mgr, roots, skip)
	if len(ghosts) == 0 {
		return c, nil
	}
	owners := recordedOwnersForRef(ctx, db, c.Ref, roots)
	chains, cerr := mgr.ResolveChains(ctx, c.Ref, ghosts, owners)
	if cerr != nil {
		return session.Conversation{}, cerr
	}
	if len(chains) == 0 {
		return c, nil
	}
	if store.IsLocalRef(id) {
		last := chains[len(chains)-1]
		if !last.NextChainAt.IsZero() {
			if _, gerr := db.GetSession(ctx, c.Ref); gerr == nil {
				return session.Conversation{ID: id, Ref: c.Ref}, nil
			}
		}
		return mgr.RefreshConversation(ctx, last)
	}
	for _, ch := range chains {
		if ch.ID == id || hasManagedRun(ch.Managed, id) {
			return mgr.RefreshConversation(ctx, ch)
		}
	}
	return c, nil
}

func (s *Conversations) chainBoundaryReconciled(c session.Conversation) bool {
	if c.NextChainAt.IsZero() {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, known := s.seen[c.ID]
	return known && s.seenNextChain[c.ID] == c.NextChainAt.UnixNano()
}

// cachedWindow only reads the published journal. Follow then reconciles any
// newer worker and collector events. If an earlier chain has a NextChainAt
// boundary that has not yet been reconciled into the journal in this process
// (for example pre-upgrade leaked rows or a later root discovered after an
// earlier read), reconcile once for that boundary before paging so ReadEarlier
// never serves cross-chain messages.
func (s *Conversations) cachedWindow(ctx context.Context, p ConversationRead) (store.Transcript, error) {
	c, err := resolveConversation(ctx, s.manager, s.db, p.ID)
	if err != nil {
		return store.Transcript{}, err
	}
	if !s.chainBoundaryReconciled(c) {
		cSnap, _, serr := s.snapshot(ctx, p.ID, true)
		if serr != nil {
			return store.Transcript{}, serr
		}
		c = cSnap
	}
	page, err := s.readPage(ctx, c, store.Transcript{Session: c.ID}, p, "", false)
	if err == nil && len(page.Events) > 0 && page.Events[0].Position == 0 {
		// Existing caches were published before durable transcript order.
		return s.Read(ctx, p)
	}
	return page, err
}

// Conversations is the local transcript service shared by the daemon socket and
// embedded callers. It can project worker events while the collector is behind.
type Conversations struct {
	manager *session.Manager
	db      *local.Store
	// bus wakes followers after a successful write. It is nil for embedded
	// hosts, which still poll because no writer publishes for them.
	bus           *Bus
	cache         *conversationCache
	mu            sync.Mutex
	seen          map[string]string
	seenNextChain map[string]int64
	reconciled    map[string]time.Time
	missingProbes map[string][]missingFileProbe
	media         map[local.Key]mediaSnapshot
	forkPoints    map[local.Key]forkPointSnapshot
	refresh       func(context.Context)
	workers       map[string]workerSnapshot
	proofs        map[string]reclaimProof
	reclaimChecks map[string]reclaimCheck
}

// OpenConversations is the in-process entry point for hosts such as Senate.
func OpenConversations(ctx context.Context, opts Options) (*Conversations, error) {
	m, err := session.NewManager(session.Options{StateDir: opts.StateDir, Config: opts.Config})
	if err != nil {
		return nil, err
	}
	db, err := Local(ctx, opts)
	if err != nil {
		if db != nil {
			db.Close()
		}
		return nil, err
	}
	s := newConversations(m, db)
	s.refresh = func(ctx context.Context) {
		lock, err := lockState(m.Root())
		if err != nil {
			return
		}
		defer lock.Close()
		d := newDaemon(opts, m, db)
		if err := d.collect(ctx); err != nil && ctx.Err() == nil {
			fmt.Fprintln(d.log, "collect:", err)
		}
	}
	return s, nil
}

func newConversations(m *session.Manager, db *local.Store) *Conversations {
	return &Conversations{manager: m, db: db, seen: map[string]string{}, seenNextChain: map[string]int64{}, reconciled: map[string]time.Time{}, missingProbes: map[string][]missingFileProbe{}, media: map[local.Key]mediaSnapshot{}, forkPoints: map[local.Key]forkPointSnapshot{}, workers: map[string]workerSnapshot{}, proofs: map[string]reclaimProof{}, reclaimChecks: map[string]reclaimCheck{}}
}

func (s *Conversations) Close() { s.db.Close() }

type observedEvent struct {
	offset int64
	index  int
	source string
	event  engine.Event
}

type workerSnapshot struct {
	size, base, after int64
	modified          time.Time
	dev, ino          uint64
	ctime             int64
	tailHash          [32]byte
	events            []observedEvent
}

func (s *Conversations) workerEvents(id string, info os.FileInfo) ([]observedEvent, error) {
	origCached, hadCached := s.workers[id]
	cached := origCached
	if info == nil {
		delete(s.workers, id)
		return nil, nil
	}
	fid := nativeFileIdentity(info)
	if hadCached && cached.size == info.Size() && cached.modified.Equal(info.ModTime()) &&
		cached.dev == fid.Device && cached.ino == fid.Inode && cached.ctime == fid.Change {
		return cached.events, nil
	}
	origValid := hadCached && info.Size() > origCached.size && origCached.dev == fid.Device && origCached.ino == fid.Inode
	if !origValid {
		cached = workerSnapshot{}
	}
	events, ends, newBase, newAfter, reset, sum, err := s.manager.WorkerEventsChecked(id, cached.base, cached.after, cached.tailHash)
	eventsPath := filepath.Join(s.manager.Root(), id, "events.jsonl")
	afterInfo, serr := os.Stat(eventsPath)
	fileChanged := serr != nil
	var afid nativeIdentity
	if serr == nil {
		afid = nativeFileIdentity(afterInfo)
		fileChanged = afterInfo.Size() != info.Size() || !afterInfo.ModTime().Equal(info.ModTime()) ||
			afid.Device != fid.Device || afid.Inode != fid.Inode || afid.Change != fid.Change
	}
	if fileChanged {
		// The worker log mutated concurrently during the read; refuse to
		// publish a potentially mixed prefix+suffix snapshot and let snapshot()
		// retry cleanly. Keep origCached on normal same-inode appends so the
		// retry verifies tailHash and reads only the live delta without
		// decompressing worker_archive.
		if !origValid || reset || serr != nil || afterInfo.Size() <= origCached.size ||
			afid.Device != origCached.dev || afid.Inode != origCached.ino {
			delete(s.workers, id)
		}
		return nil, local.ErrConversationChanged
	}
	if err != nil {
		if cached.after > 0 {
			// A concurrent in-place rewrite during the fast path on a
			// coarse-timestamp filesystem can yield a mid-line parse error even
			// when stat metadata appears unchanged; drop the cached cursor once
			// and retry cleanly from logical offset 0.
			delete(s.workers, id)
			return nil, local.ErrConversationChanged
		}
		return nil, err
	}
	if reset {
		cached.events = nil
	}
	for i, e := range events {
		e.Type = engine.NormalizeType(e.Type)
		cached.events = append(cached.events, observedEvent{source: fmt.Sprintf("w/%s/%d", id, ends[i]), event: e})
	}
	cached.base = newBase
	cached.after = newAfter
	cached.tailHash = sum
	cached.size, cached.modified = info.Size(), info.ModTime()
	cached.dev, cached.ino, cached.ctime = fid.Device, fid.Inode, fid.Change
	s.workers[id] = cached
	return cached.events, nil
}

// notifyConversation publishes an invalidation for a conversation. Both the
// conversation ID and the native reference are named: a first managed run is
// addressed by its run ID, while a resumed run and a native client are
// addressed by engine:native_id.
//
// The merge writes the transcript, not the list row: every window following
// this conversation reads it, but the list feed keeps its cached build. A row
// changes on the events recordManaged and the control paths publish.
func (s *Conversations) notifyConversation(c session.Conversation) {
	if s.bus == nil {
		return
	}
	keys := []string{c.ID}
	if key := conversationRefKey(c.Ref); key != "" {
		keys = append(keys, key)
	}
	s.bus.PublishConversation(keys...)
}

// conversationRefKey names a native conversation the way clients and the
// collector address it. A managed session has no native reference until its
// CLI reports one.
func conversationRefKey(ref store.Ref) string {
	if ref.NativeID == "" {
		return ""
	}
	return ref.Engine + ":" + ref.NativeID
}

// busNames reports whether any of keys names one of wanted.
func busNames(keys []string, wanted ...string) bool {
	for _, key := range keys {
		for _, want := range wanted {
			if want != "" && key == want {
				return true
			}
		}
	}
	return false
}

// reconcileWaiting is how long the merge throttle has left for a conversation.
// Follow schedules a wake for it when a bus notice arrived while the throttle
// was still closed; otherwise the change would wait for the fallback.
func (s *Conversations) reconcileWaiting(id string) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	at := s.reconciled[id]
	if at.IsZero() {
		return 0
	}
	if wait := reconcileEvery - time.Since(at); wait > 0 {
		return wait
	}
	return 0
}

// reclaimEvery spaces the snapshots an in-progress multi-turn session asks
// for. The collected tip moves with every appended line, and reconciling the
// whole conversation for each of them costs more than the earlier turns'
// positions are worth; a turn that runs for hours would pay it every second.
// A finished turn is reclaimed without this wait.
const reclaimEvery = 10 * time.Second

var messageImages = regexp.MustCompile(`!\[[^]\n]*\]\((?:<[^>\n]+>|[^)\n]+)\)`)

// summaryWindow bounds how much of a transcript one summary or turn read
// folds. The answer names its cursors, so a reader pages back for older turns.
const summaryWindow = 4000

func (s *Conversations) Read(ctx context.Context, p ConversationRead) (store.Transcript, error) {
	if p.Tail < 0 || p.After < 0 || p.Tail > 0 && p.After > 0 {
		return store.Transcript{}, errors.New("invalid transcript cursor or tail")
	}
	view := p.View
	if view == session.ViewSummary || view == session.ViewTurn {
		if view == session.ViewTurn && p.TurnKey == "" {
			return store.Transcript{}, errors.New("a turn view needs a turn key")
		}
		// Both fold raw events; the view is applied after the page is read.
		// The rows carry no append-only cursor, so a resumed read starts from
		// a fresh window rather than a partial list of new turns.
		p.After = 0
		if p.Tail == 0 {
			p.Tail = summaryWindow
		}
		p.Raw, p.View = true, ""
	}
	// The common desktop summary wraps the same published page as the
	// live stream. Other query shapes keep the normal history path.
	if s.cache != nil && view == session.ViewSummary && p.Published && p.Before == 0 && p.Tail == summaryWindow {
		c, err := s.manager.Conversation(ctx, p.ID)
		if err != nil {
			return store.Transcript{}, err
		}
		t, loaded, err := s.readPublishedSummary(ctx, c, p)
		if loaded || err != nil {
			return t, err
		}
		p.Published = false
	}
	c, t, err := s.readConversationPage(ctx, p)
	if err != nil {
		return t, err
	}
	if view != session.ViewSummary && view != session.ViewTurn {
		return t, nil
	}
	model, effort := s.modelEffort(ctx, c)
	return s.foldPage(ctx, c, t, view, p, model, effort)
}

func (s *Conversations) readPublishedSummary(ctx context.Context, c session.Conversation, p ConversationRead) (store.Transcript, bool, error) {
	t := publishedTranscript(c)
	journal, err := s.db.ConversationVersion(ctx, c.ID)
	if err != nil || journal.Head == 0 {
		return t, false, err
	}
	model, effort := s.modelEffort(ctx, c)
	key := conversationPageKey{id: c.ID, tail: p.Tail, summary: true, includeReplies: p.IncludeReplies}
	version := conversationPageVersion{journal: journal, status: t.Status, turnID: t.TurnID, model: model, effort: effort}
	if page, ok := s.cache.get(key, version); ok {
		return page, true, nil
	}
	t, err = s.readPage(ctx, c, t, p, "", false)
	if err != nil || len(t.Events) == 0 || t.Events[0].Position == 0 {
		return t, false, err
	}
	t, err = s.foldPage(ctx, c, t, session.ViewSummary, p, model, effort)
	if err == nil {
		s.cache.put(key, version, t)
	}
	return t, true, err
}

func publishedTranscript(c session.Conversation) store.Transcript {
	t := store.Transcript{Session: c.ID, Events: []engine.Event{}}
	if n := len(c.Managed); n > 0 {
		t.Status, t.TurnID = c.Managed[n-1].Status, c.Managed[n-1].TurnID
	}
	return t
}

func (s *Conversations) foldPage(ctx context.Context, c session.Conversation, t store.Transcript, view session.View, p ConversationRead, model, effort string) (store.Transcript, error) {
	// The journal has already assigned each turn's identity and order.
	turns := turnview.Build(t.Events, model, effort)
	if view == session.ViewSummary {
		if err := s.completeSummaryEdges(ctx, c.ID, p.Before, t, turns, model, effort); err != nil {
			return t, err
		}
	}
	engineName := c.Ref.Engine
	if engineName == "" && len(c.Managed) > 0 {
		engineName = c.Managed[len(c.Managed)-1].Engine
	}
	turnview.AttachForkActions(engineName, turns, t.Status == store.StatusInProgress)
	switch view {
	case session.ViewSummary:
		if p.IncludeReplies {
			t.Turns = turnview.ConversationPage(turns, engineName, true)
			if len(t.Turns) < len(turns) {
				items, _, err := s.db.ConversationTurn(ctx, c.ID, t.Turns[0].Key)
				if err != nil {
					return t, err
				}
				if len(items) == 0 {
					return t, store.ErrHistoryCursor
				}
				t.Previous, t.HasEarlier = items[0].Cursor+ConversationCursorBase, true
			}
		} else {
			t.Turns = turnview.SummarizePage(turns, p.Before == 0, 0)
		}
	case session.ViewTurn:
		turn := turnview.Find(turns, p.TurnKey)
		if turn == nil || t.HasEarlier {
			// The window is bounded. A turn from an older summary page or a
			// notification can be outside it; read that turn alone instead of
			// loading the whole transcript.
			var err error
			turn, err = s.storedTurn(ctx, c.ID, p.TurnKey, model, effort)
			if err != nil {
				return t, err
			}
		}
		t.Turn = turn
	}
	// The summary carries the folded turns; the events were only their source.
	t.Events, t.Pending = nil, nil
	return t, nil
}

func (s *Conversations) readConversationPage(ctx context.Context, p ConversationRead) (session.Conversation, store.Transcript, error) {
	if p.Published {
		c, err := s.manager.Conversation(ctx, p.ID)
		if err != nil {
			return c, store.Transcript{}, err
		}
		t := publishedTranscript(c)
		page, err := s.readPage(ctx, c, t, p, "", false)
		if err != nil || (len(page.Events) > 0 && page.Events[0].Position > 0) || p.Before > 0 {
			return c, page, err
		}
	}
	c, t, err := s.snapshot(ctx, p.ID, true)
	if err != nil {
		return c, t, err
	}
	t, err = s.readPage(ctx, c, t, p, "", false)
	return c, t, err
}

// completeSummaryEdges makes a turn that straddles an event page contribute
// the same prompt, reply and cost on either side of the cursor.
func (s *Conversations) completeSummaryEdges(ctx context.Context, id string, before int64, page store.Transcript, turns []*turnview.Turn, model, effort string) error {
	if len(turns) == 0 {
		return nil
	}
	clipped := map[string]bool{}
	if page.HasEarlier && page.Previous > ConversationCursorBase {
		prior, err := s.db.ConversationWindowBefore(ctx, id, page.Previous-ConversationCursorBase, 1)
		if err != nil {
			return err
		}
		if len(prior) > 0 && prior[0].Event.TurnID == page.Events[0].TurnID {
			clipped[prior[0].Event.TurnID] = true
		}
	}
	if before > ConversationCursorBase {
		next, err := s.db.ConversationTurnIDAt(ctx, id, before-ConversationCursorBase)
		if err != nil {
			return err
		}
		if next == page.Events[len(page.Events)-1].TurnID {
			clipped[next] = true
		}
	}
	for i, turn := range turns {
		if clipped[turn.ID] {
			full, err := s.storedTurn(ctx, id, turn.Key, model, effort)
			if err != nil {
				return err
			}
			turns[i] = full
		}
	}
	return nil
}

// modelEffort returns the fallbacks a fold uses for usage rows that do not
// name a model. The store row is the source the gateway reads too; a managed
// session that has not been collected yet falls back to its own setting.
func (s *Conversations) modelEffort(ctx context.Context, c session.Conversation) (string, string) {
	model, effort := "", ""
	if c.Ref.NativeID != "" {
		if row, err := s.db.GetSession(ctx, c.Ref); err == nil {
			model, effort = row.Model, row.Effort
		}
	}
	if len(c.Managed) > 0 {
		latest := c.Managed[len(c.Managed)-1]
		if model == "" {
			model = latest.Model
		}
		if effort == "" {
			effort = latest.Effort
		}
	}
	return model, effort
}

// storedTurn reads one turn from the canonical conversation history. It is
// the fallback when a turn has aged out of the read window; the stored rows
// are already canonical, so they fold without renumbering.
func (s *Conversations) storedTurn(ctx context.Context, conversation, key, model, effort string) (*turnview.Turn, error) {
	items, index, err := s.db.ConversationTurn(ctx, conversation, key)
	if errors.Is(err, store.ErrTurnNotFound) {
		return nil, fmt.Errorf("turn %q is not in the transcript", key)
	}
	if err != nil {
		return nil, err
	}
	events := make([]engine.Event, len(items))
	for i, item := range items {
		events[i] = item.Event
	}
	turns := turnview.Build(events, model, effort)
	if len(turns) != 1 {
		return nil, fmt.Errorf("turn %q spans %d turns", key, len(turns))
	}
	turns[0].Index = index
	return turns[0], nil
}

func (s *Conversations) readPage(ctx context.Context, c session.Conversation, t store.Transcript, p ConversationRead, turn string, latest bool) (store.Transcript, error) {
	after := p.After
	if after > 0 && after < ConversationCursorBase {
		return t, errors.New("legacy cursor: restart the unified transcript without --after")
	}
	tail := 0
	if p.Raw && !latest && turn == "" {
		tail = p.Tail
		if tail > 0 {
			tail++
		}
	}
	var key conversationPageKey
	var version conversationPageVersion
	cacheable := s.cache != nil && p.Before == 0 && after == 0 && tail > 0 && p.Tail <= conversationCacheRawTail
	if cacheable {
		journal, err := s.db.ConversationVersion(ctx, c.ID)
		if err != nil {
			return t, err
		}
		key = conversationPageKey{id: c.ID, tail: p.Tail}
		version = conversationPageVersion{journal: journal, status: t.Status, turnID: t.TurnID}
		if page, ok := s.cache.get(key, version); ok {
			return page, nil
		}
	}
	var items []local.CursorEvent
	var err error
	var head int64
	if cacheable {
		head = version.journal.Head
	} else if p.Before == 0 && after == 0 && tail > 0 {
		head, err = s.db.ConversationHead(ctx, c.ID)
		if err != nil {
			return t, err
		}
	}
	if p.Before > 0 {
		if p.Before <= ConversationCursorBase || p.Tail <= 0 || !p.Raw || after != 0 {
			return t, store.ErrHistoryCursor
		}
		items, err = s.db.ConversationWindowBefore(ctx, c.ID, p.Before-ConversationCursorBase, tail)
	} else {
		items, err = s.db.ConversationWindow(ctx, c.ID, max(0, after-ConversationCursorBase), tail)
	}
	if err != nil {
		return t, err
	}
	if tail > 0 && len(items) == tail {
		t.HasEarlier = true
		items = items[1:]
		t.Previous = items[0].Cursor + ConversationCursorBase
	}
	t.Next = max(after, ConversationCursorBase)
	for _, item := range items {
		t.Next = max(t.Next, item.Cursor+ConversationCursorBase)
		if turn == "" || item.Event.TurnID == turn {
			t.Events = append(t.Events, item.Event)
		}
	}
	if p.After == 0 && p.Before == 0 && tail > 0 {
		t.Next = max(t.Next, head+ConversationCursorBase)
	}
	if latest {
		for i := len(t.Events) - 1; i >= 0; i-- {
			if t.Events[i].Type == engine.TypeUser {
				t.Events = t.Events[i:]
				break
			}
		}
	}
	if !p.Raw {
		t.Events, t.Pending = session.ProjectWith(t.Events, p.View, p.Pending)
	}
	if p.Tail > 0 && len(t.Events) > p.Tail {
		t.HasEarlier = true
		t.Events = t.Events[len(t.Events)-p.Tail:]
	}
	if cacheable && len(t.Events) > 0 && t.Events[0].Position > 0 {
		s.cache.put(key, version, t)
	}
	return t, nil
}

// Follow serves a single resumable stream. Complete events are published to the
// journal before delivery, and transient deltas keep the last durable cursor.
func (s *Conversations) Follow(ctx context.Context, p ConversationFollow, send func(ConversationUpdate) error) error {
	return s.follow(ctx, p, nil, send)
}

func (s *Conversations) follow(ctx context.Context, p ConversationFollow, firstCollect <-chan struct{}, send func(ConversationUpdate) error) error {
	if p.After < 0 || p.Tail < 0 || p.After > 0 && p.Tail > 0 {
		return errors.New("invalid follow cursor or tail")
	}
	// With a bus, the loop waits for a writer's invalidation. The ticker is
	// only the one-minute full-alignment fallback; an embedded host has no
	// writer publishing for it and keeps polling.
	fallback := time.NewTicker(time.Minute)
	defer fallback.Stop()
	poll := time.Minute
	if s.bus == nil {
		poll = 75 * time.Millisecond
		fallback.Reset(poll)
	}
	var busCursor uint64
	var busWake <-chan struct{}
	if s.bus != nil {
		var stop func()
		busCursor, busWake, stop = s.bus.Subscribe()
		defer stop()
	}
	// retry reopens the merge throttle after a notice that arrived while it was
	// closed. Without it a change inside the throttle window would wait for the
	// one-minute fallback.
	var retry *time.Timer
	var retryC <-chan time.Time
	defer func() {
		if retry != nil {
			retry.Stop()
		}
	}()
	wokeRelevant := false
	var deltas <-chan session.FollowItem
	var stopDeltas context.CancelFunc
	var liveRun string
	defer func() {
		if stopDeltas != nil {
			stopDeltas()
		}
	}()
	first := true
	initialTail := p.Tail
	var revision int64
	lastID := ""
	lastStatus := ""
	resultTurns := map[string]turnresult.Reply{}
	var turnsToCheck []string
	var resultCheck time.Time
	complete := map[string]bool{}
	rememberResultTurns := func(events []engine.Event, latest string) {
		if !p.Deltas {
			return
		}
		for _, event := range events {
			if turn := event.TurnID; strings.HasPrefix(turn, "turn_") {
				if _, known := resultTurns[turn]; !known {
					resultTurns[turn] = turnresult.Reply{}
					turnsToCheck = append(turnsToCheck, turn)
				}
			}
		}
		if strings.HasPrefix(latest, "turn_") {
			if _, known := resultTurns[latest]; !known {
				resultTurns[latest] = turnresult.Reply{}
				turnsToCheck = append(turnsToCheck, latest)
			}
		}
	}
	lastRefresh := time.Now()
	initialReconcile := true
	// The published journal is already on disk. Send it before reconciling:
	// catching up a large state directory can take seconds, and a follower
	// should not start with an empty view and wait for it.
	if p.After == 0 {
		if c, err := resolveConversation(ctx, s.manager, s.db, p.ID); err == nil && s.chainBoundaryReconciled(c) {
			// Remember the revision before reading the page. The journal can be
			// replaced while sending it, and the next iteration must reset it.
			rev, revisionErr := s.db.ConversationRevision(ctx, c.ID)
			t := store.Transcript{Session: c.ID, Events: []engine.Event{}}
			if len(c.Managed) > 0 && (c.Ref.Engine != "codex" || c.Ref.NativeID == "") {
				t.Status = c.Managed[len(c.Managed)-1].Status
			}
			// A journal that says nothing yet is not a view: leave the read to the
			// loop, which reconciles first and then applies latest-turn. Taking the
			// empty page would move the cursor past zero and lose that cut.
			if t, err = s.readPage(ctx, c, t, p.ConversationRead, p.TurnID, p.LatestTurn); err == nil && revisionErr == nil && len(t.Events) > 0 && t.Events[0].Position > 0 {
				if err = send(ConversationUpdate{Transcript: t}); err != nil {
					return err
				}
				rememberResultTurns(t.Events, t.TurnID)
				p.After, p.Pending = t.Next, t.Pending
				p.Tail = 0
				first = false
				revision, lastID = rev, c.ID
			}
		}
	}
	// After a restart the first collection pass may still be scanning files.
	// Existing conversations have a journal to display while that happens.
	if firstCollect != nil {
		select {
		case <-firstCollect:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	for {
		if s.refresh != nil && time.Since(lastRefresh) >= syncEvery {
			s.refresh(ctx)
			lastRefresh = time.Now()
		}
		force := initialReconcile || first
		initialReconcile = false
		c, t, err := s.snapshot(ctx, p.ID, force)
		if err != nil {
			return err
		}
		// Flush the throttled tail once on transition to a terminal status.
		// A desktop follower stays subscribed across turns and needs this too.
		if !force && session.Terminal(t.Status) && (lastStatus != t.Status || p.UntilIdle) {
			if c, t, err = s.snapshot(ctx, p.ID, true); err != nil {
				return err
			}
		}
		nextRevision, err := s.db.ConversationRevision(ctx, c.ID)
		if err != nil {
			return err
		}
		reset := !first && (nextRevision != revision || lastID != c.ID)
		revision, lastID = nextRevision, c.ID
		if reset {
			p.After, p.Tail, p.Pending = 0, initialTail, nil
			clear(complete)
			clear(resultTurns)
			turnsToCheck = nil
			liveRun = ""
		}
		t, err = s.readPage(ctx, c, t, p.ConversationRead, p.TurnID, first && p.LatestTurn && p.After == 0)
		if err != nil {
			return err
		}
		p.After, p.Pending = t.Next, t.Pending
		p.Tail = 0
		for _, event := range t.Events {
			if event.StreamID != "" && (event.Type == engine.TypeAssistant || event.Type == engine.TypeThinking) {
				complete[event.StreamID] = true
			}
		}
		var current session.Session
		if len(c.Managed) > 0 {
			current = c.Managed[len(c.Managed)-1]
		}
		done := p.UntilIdle && current.ID != "" && session.Terminal(t.Status)
		if p.TurnID != "" && current.ID != "" {
			result, err := s.manager.Turn(ctx, current.ID, p.TurnID)
			done = err == nil && result.Status != session.TurnQueued && result.Status != session.TurnInProgress
		}
		if first || reset || len(t.Events) > 0 || done || t.Status != lastStatus {
			if err = send(ConversationUpdate{Transcript: t, Done: done, Reset: reset, Settled: session.Terminal(t.Status)}); err != nil || done {
				return err
			}
		}
		lastStatus = t.Status
		if p.Deltas && !done {
			rememberResultTurns(t.Events, t.TurnID)
		}
		if p.Deltas && !done && (len(turnsToCheck) > 0 || resultCheck.IsZero() || time.Since(resultCheck) >= 2*time.Second) {
			resultCheck = time.Now()
			turn := t.TurnID
			if p.TurnID != "" {
				turn = p.TurnID
			}
			turnsToCheck = append(turnsToCheck, turn)
			for id, res := range resultTurns {
				if res.Review.Summary.Status == turnreview.StatusPending {
					turnsToCheck = append(turnsToCheck, id)
				}
			}
			if err = s.sendLocalResultUpdates(ctx, c, turnsToCheck, resultTurns, send); err != nil {
				return err
			}
			turnsToCheck = turnsToCheck[:0]
		}
		first = false
		if p.Deltas && current.ID != "" && liveRun != current.ID && !session.Terminal(current.Status) {
			if stopDeltas != nil {
				stopDeltas()
			}
			liveRun = current.ID
			streamCtx, cancel := context.WithCancel(ctx)
			stopDeltas = cancel
			s.mu.Lock()
			workerAfter := s.workers[liveRun].after
			s.mu.Unlock()
			deltas, err = s.manager.Follow(streamCtx, session.FollowParams{
				ID: liveRun, TurnID: p.TurnID, After: workerAfter, Deltas: true, DraftSnapshot: true,
			})
			if err != nil {
				return err
			}
		}
		if s.bus == nil {
			nextPoll := 75 * time.Millisecond
			if session.Terminal(t.Status) {
				nextPoll = 500 * time.Millisecond
			}
			if nextPoll != poll {
				poll = nextPoll
				fallback.Reset(poll)
			}
		} else if wokeRelevant && retry == nil {
			if wait := s.reconcileWaiting(c.ID); wait > 0 {
				retry = time.NewTimer(wait)
				retryC = retry.C
			}
		}
		for waiting := true; waiting; {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-fallback.C:
				waiting = false
				wokeRelevant = true
			case <-retryC:
				retryC = nil
				retry = nil
				waiting = false
				wokeRelevant = true
			case <-busWake:
				changes := s.bus.ChangesSince(busCursor)
				busCursor = changes.Next
				if changes.Overflow || busNames(changes.Keys, c.ID, conversationRefKey(c.Ref)) {
					waiting = false
					wokeRelevant = true
				}
			case item, ok := <-deltas:
				if !ok {
					deltas = nil
				} else if !complete[item.Event.StreamID] && (item.Event.Type == engine.TypeAssistantDelta || item.Event.Type == engine.TypeThinkingDelta) {
					delta := store.Transcript{Session: c.ID, Status: t.Status, Next: p.After, Events: []engine.Event{item.Event}}
					if err = send(ConversationUpdate{Transcript: delta}); err != nil {
						return err
					}
				}
			}
		}
	}
}
