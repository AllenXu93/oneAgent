//go:build darwin || linux

package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
	"github.com/AllenXu93/oneAgent/streamproto"
	"github.com/AllenXu93/oneAgent/turnresult"
	"github.com/AllenXu93/oneAgent/turnreview"
	"github.com/AllenXu93/oneAgent/turnview"
)

// ConversationCursorBase distinguishes the unified cursor from older byte and
// collected-row cursors. The resulting numbers also fit in JSON clients' exact
// integer range.
const ConversationCursorBase int64 = 1 << 51

// reconcileEvery bounds how often an active conversation's merged view is
// republished. Deltas keep typing responsive in between.
const reconcileEvery = time.Second

type ConversationRead struct {
	ID     string       `json:"id"`
	Before int64        `json:"before,omitempty"`
	After  int64        `json:"after,omitempty"`
	Tail   int          `json:"tail,omitempty"`
	View   session.View `json:"view,omitempty"`
	Raw    bool         `json:"raw,omitempty"`
	// TurnKey names the turn a ViewTurn read returns. It accepts the summary's
	// Key ("id:<turn id>"), the turn's own ID, or the same ID with the prefix.
	TurnKey string         `json:"turn_key,omitempty"`
	Pending []engine.Event `json:"pending,omitempty"`
}

type ConversationFollow struct {
	ConversationRead
	LatestTurn bool   `json:"latest_turn,omitempty"`
	UntilIdle  bool   `json:"until_idle,omitempty"`
	TurnID     string `json:"turn_id,omitempty"`
	Deltas     bool   `json:"deltas,omitempty"`
}

type ConversationUpdate struct {
	Results []turnresult.Update `json:"results,omitempty"`
	store.Transcript
	// Reset tells the client to replace its transcript with Events instead of
	// appending them. A remote follow uses it when the gateway rebuilds a
	// window, so the client never merges an old history with a new one.
	Reset   bool                       `json:"reset,omitempty"`
	Drafts  *streamproto.DraftSnapshot `json:"drafts,omitempty"`
	Revoked bool                       `json:"revoked,omitempty"`
	Done    bool                       `json:"done,omitempty"`
	Error   string                     `json:"error,omitempty"`
}

// cachedWindow only reads the published journal. Follow then reconciles any
// newer worker and collector events.
func (s *Conversations) cachedWindow(ctx context.Context, p ConversationRead) (store.Transcript, error) {
	c, err := s.manager.Conversation(ctx, p.ID)
	if err != nil {
		return store.Transcript{}, err
	}
	return s.readPage(ctx, c, store.Transcript{Session: c.ID}, p, "", false)
}

// Conversations is the local transcript service shared by the daemon socket and
// embedded callers. It can project worker events while the collector is behind.
type Conversations struct {
	manager *session.Manager
	db      *local.Store
	// bus wakes followers after a successful write. It is nil for embedded
	// hosts, which still poll because no writer publishes for them.
	bus           *Bus
	mu            sync.Mutex
	seen          map[string]string
	reconciled    map[string]time.Time
	media         map[local.Key]mediaSnapshot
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
	return &Conversations{manager: m, db: db, seen: map[string]string{}, reconciled: map[string]time.Time{}, media: map[local.Key]mediaSnapshot{}, workers: map[string]workerSnapshot{}, proofs: map[string]reclaimProof{}, reclaimChecks: map[string]reclaimCheck{}}
}

func (s *Conversations) Close() { s.db.Close() }

type observedEvent struct {
	offset int64
	index  int
	source string
	event  engine.Event
}

type workerSnapshot struct {
	size, after int64
	modified    time.Time
	events      []observedEvent
}

func (s *Conversations) workerEvents(id string, info os.FileInfo) ([]observedEvent, error) {
	cached := s.workers[id]
	if info == nil {
		delete(s.workers, id)
		return nil, nil
	}
	if cached.size == info.Size() && cached.modified.Equal(info.ModTime()) {
		return cached.events, nil
	}
	if info.Size() <= cached.size {
		cached = workerSnapshot{}
	}
	events, ends, err := s.manager.WorkerEvents(id, cached.after)
	if err != nil {
		return nil, err
	}
	for i, e := range events {
		e.Type = engine.NormalizeType(e.Type)
		cached.events = append(cached.events, observedEvent{source: fmt.Sprintf("w/%s/%d", id, ends[i]), event: e})
		cached.after = ends[i]
	}
	cached.size, cached.modified = info.Size(), info.ModTime()
	s.workers[id] = cached
	return cached.events, nil
}

func (s *Conversations) snapshot(ctx context.Context, id string, force bool) (session.Conversation, store.Transcript, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// A daemon and an embedded host may share this state directory. Serialize
	// their snapshots so an older worker view cannot overwrite a newer one.
	lock, err := os.OpenFile(filepath.Join(s.manager.Root(), "conversation.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return session.Conversation{}, store.Transcript{}, err
	}
	defer lock.Close()
	for {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return session.Conversation{}, store.Transcript{}, err
		}
		select {
		case <-ctx.Done():
			return session.Conversation{}, store.Transcript{}, ctx.Err()
		case <-time.After(15 * time.Millisecond):
		}
	}
	for {
		c, t, err := s.reconcile(ctx, id, force)
		if !errors.Is(err, local.ErrConversationChanged) {
			return c, t, err
		}
		if err = ctx.Err(); err != nil {
			return c, t, err
		}
	}
}

func (s *Conversations) reconcile(ctx context.Context, id string, force bool) (session.Conversation, store.Transcript, error) {
	c, err := s.manager.Conversation(ctx, id)
	if err != nil {
		return c, store.Transcript{}, err
	}
	t := store.Transcript{Session: c.ID, Events: []engine.Event{}}
	var latest session.Session
	if len(c.Managed) > 0 {
		latest = c.Managed[len(c.Managed)-1]
		t.Status, t.TurnID = latest.Status, latest.TurnID
	}
	var stamp strings.Builder
	workerFiles := make(map[string]os.FileInfo, len(c.Managed))
	if c.Ref.NativeID != "" {
		row, err := s.db.GetSession(ctx, c.Ref)
		if err != nil && latest.ID == "" {
			return c, t, err
		}
		if latest.ID == "" {
			t.Status = row.Status
		} else if err == nil {
			row.ApplyManagedStatus(latest.Status, latest.IncompleteReason, time.Now())
			t.Status = row.Status
		}
		n, err := s.db.CollectedTip(ctx, c.Ref)
		if err != nil {
			return c, t, err
		}
		fmt.Fprintf(&stamp, "%s/%d;", c.Ref.String(), n)
	}
	for _, run := range c.Managed {
		info, err := os.Stat(filepath.Join(s.manager.Root(), run.ID, "events.jsonl"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return c, t, err
		}
		workerFiles[run.ID] = info
		if info != nil {
			fmt.Fprintf(&stamp, "%s/%d/%d/%s;", run.ID, info.Size(), info.ModTime().UnixNano(), run.Status)
		}
	}
	key := stamp.String()
	previous, known := s.seen[c.ID]
	if known && previous == key {
		return c, t, nil
	}
	// An active worker appends to its log constantly; republishing the whole
	// merged conversation on every 75 ms follow tick would keep SQLite busy and
	// make every other read wait. Stream deltas in between and publish the
	// merged view at most this often.
	if !force && known && time.Since(s.reconciled[c.ID]) < reconcileEvery {
		return c, t, nil
	}
	if !known && len(s.seen) >= 32 {
		clear(s.seen)
		clear(s.media)
		clear(s.workers)
		clear(s.proofs)
		clear(s.reconciled)
	}
	var native, worker []observedEvent
	var nativeTip int64
	if c.Ref.NativeID != "" {
		events, tip, err := s.db.CollectedEvents(ctx, c.Ref)
		if err != nil {
			return c, t, err
		}
		nativeTip = tip
		identities := make([]string, len(events))
		for i, e := range events {
			event := e.Event
			event.MessageID = "" // Preserve the source aliases issued by older journals.
			payload, err := json.Marshal(event)
			if err != nil {
				return c, t, err
			}
			identities[i] = fmt.Sprintf("n/%d/%d/%x", e.Offset, e.Index, sha256.Sum256(payload))
		}
		s.recoverMedia(ctx, c.Ref, tip, events)
		for i, e := range events {
			native = append(native, observedEvent{source: identities[i], event: e.Event, offset: e.Offset, index: e.Index})
		}
	}
	for _, run := range c.Managed {
		events, err := s.workerEvents(run.ID, workerFiles[run.ID])
		if err != nil {
			return c, t, err
		}
		worker = append(worker, events...)
	}
	events := reconcileConversation(native, worker, latest)
	cwd := latest.CWD
	if cwd == "" && c.Ref.NativeID != "" {
		if row, e := s.db.GetSession(ctx, c.Ref); e == nil {
			cwd = row.CWD
		}
	}
	for i := range events {
		entry := &events[i]
		if len(entry.Sources) == 0 || entry.Event.MediaText() == "" {
			continue
		}
		source := entry.Sources[0]
		if strings.HasPrefix(source, "n/") {
			var offset int64
			var index int
			if _, parseErr := fmt.Sscanf(source, "n/%d/%d/", &offset, &index); parseErr == nil {
				source = nativeImageIdentity(offset, index, entry.Event)
			}
		}
		if _, err = materializeImages(ctx, s.db, c.ID, cwd, source, &entry.Event); err != nil {
			return c, t, err
		}
	}
	changed, err := s.db.PublishConversation(ctx, c.ID, c.Ref, nativeTip, events)
	if err != nil {
		return c, t, err
	}
	s.proofs[c.ID] = reclaimProof{tip: nativeTip, matches: matchedWorkerEvents(events)}
	s.seen[c.ID] = key
	s.reconciled[c.ID] = time.Now()
	// The durable accepted this view. Publish after the transaction, so a
	// follower woken here reads at least this state. A reconcile that found
	// nothing new skips the notice: it would only wake the loop that ran it.
	if changed {
		s.notifyConversation(c)
	}
	return c, t, nil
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

type reclaimProof struct {
	tip     int64
	matches map[string]map[int64]bool
}

func matchedWorkerEvents(events []local.ConversationEvent) map[string]map[int64]bool {
	matches := map[string]map[int64]bool{}
	for _, e := range events {
		if len(e.Sources) != 2 {
			continue
		}
		run, end, ok := strings.Cut(strings.TrimPrefix(e.Sources[0], "w/"), "/")
		if !ok {
			continue
		}
		position, err := strconv.ParseInt(end, 10, 64)
		if err != nil {
			continue
		}
		if matches[run] == nil {
			matches[run] = map[int64]bool{}
		}
		matches[run][position] = true
	}
	return matches
}

type reclaimCheck struct {
	tip int64
	log session.WorkerLogRevision
	at  time.Time
}

// reclaimEvery spaces the snapshots an in-progress multi-turn session asks
// for. The collected tip moves with every appended line, and reconciling the
// whole conversation for each of them costs more than the earlier turns'
// positions are worth; a turn that runs for hours would pay it every second.
// A finished turn is reclaimed without this wait.
const reclaimEvery = 10 * time.Second

func (s *Conversations) reclaimSettled(ctx context.Context) error {
	runs, err := s.manager.List(ctx, session.ListOptions{})
	if err != nil {
		return err
	}
	var failures []error
	for _, run := range runs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if run.NativeID == "" {
			continue
		}
		if !session.Terminal(run.Status) {
			// A later queued turn can run for hours. Publish verified native
			// positions for earlier completed turns as collection catches up.
			if run.Turns > 1 && s.db.HasCompletionRef(ctx, run.Engine, run.NativeID) {
				ref := store.Ref{Engine: run.Engine, NativeID: run.NativeID}
				check := s.reclaimChecks[run.ID]
				tip, err := s.db.CollectedTip(ctx, ref)
				if err == nil && tip != check.tip && time.Since(check.at) >= reclaimEvery {
					_, _, err = s.snapshot(ctx, run.ID, true)
					if err == nil {
						s.reclaimChecks[run.ID] = reclaimCheck{tip: tip, at: time.Now()}
					}
				}
				if err != nil {
					failures = append(failures, err)
				}
			}
			continue
		}
		revision, ok := s.manager.ReclaimableWorkerLog(run.ID)
		if !ok {
			delete(s.reclaimChecks, run.ID)
			continue
		}
		tip, err := s.db.CollectedTip(ctx, store.Ref{Engine: run.Engine, NativeID: run.NativeID})
		if err != nil {
			failures = append(failures, err)
			continue
		}
		check := reclaimCheck{tip: tip, log: revision}
		if tip == 0 || s.reclaimChecks[run.ID] == check {
			continue
		}
		c, _, err := s.snapshot(ctx, run.ID, true)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		s.mu.Lock()
		proof := s.proofs[c.ID]
		s.mu.Unlock()
		matches := proof.matches[run.ID]
		if proof.tip == 0 || len(matches) == 0 {
			s.reclaimChecks[run.ID] = check
			continue
		}
		err = s.manager.ReclaimWorkerLog(ctx, run.ID, matches, func(start int64, body []byte, ends []int64) error {
			return s.db.ArchiveWorkerPrefix(ctx, c.ID, run.ID, c.Ref, proof.tip, start, body, ends)
		})
		if err == nil {
			s.reclaimChecks[run.ID] = check
		} else if !errors.Is(err, session.ErrWorkerLogBusy) && !errors.Is(err, local.ErrConversationChanged) {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// reconcileConversation matches only inside a managed turn's time window, with
// ordered, exact content matches. A later native turn with the same prompt is
// its own event. While the latest managed turn is open, its native copy waits
// for the worker to finish reporting it.
func reconcileConversation(native, worker []observedEvent, latest session.Session) []local.ConversationEvent {
	out := make([]local.ConversationEvent, 0, len(native)+len(worker))
	used := make([]bool, len(native))
	// covered marks the native rows of a turn the worker owns, by event kind.
	// The worker saw the same turn with complete text and call ids, so a native
	// row that did not match one-to-one (a truncated reply, a call the CLI did
	// not name) is the same event, not another one.
	covered := make([]bool, len(native))
	var start, end, activeFrom time.Time
	var turn string
	turnEnd := 0
	seek := 0
	nativeTurnEnd := -1
	byIdentity := make(map[string][]int)
	for i, item := range native {
		if id := eventMatch(item.event, latest.Engine); id != "" {
			byIdentity[id] = append(byIdentity[id], i)
		}
	}
	for i, item := range worker {
		e := item.event
		if i == 0 || e.TurnID != turn || (e.TurnID == "" && e.Type == engine.TypeUser) {
			turn, start, end = e.TurnID, e.Time, e.Time
			nativeTurnEnd = -1
			turnEnd = i + 1
			for j := i + 1; j < len(worker); j++ {
				next := worker[j].event
				if next.TurnID != turn || (turn == "" && next.Type == engine.TypeUser) {
					break
				}
				end = next.Time
				turnEnd = j + 1
			}
			if turn != "" && latest.TurnID == turn && (latest.Status == session.StatusInProgress || latest.Status == session.StatusHeld) {
				activeFrom = start
			}
		}
		sources := []string{item.source}
		var link *store.CompletionLink
		id := eventMatch(e, latest.Engine)
		limit := end
		if turn != "" && latest.TurnID == turn && latest.Updated.After(end) {
			limit = latest.Updated
		}
		// A steer inside a managed turn is not a boundary in the native file;
		// only a new turn resets the window, which the block above already does.
		if id != "" && !e.Imported && !start.IsZero() {
			candidates := byIdentity[id]
			if e.Type == engine.TypeUser {
				candidates = nativePromptCandidates(native, candidates, worker[i:turnEnd], start, limit, seek, latest.Engine)
			} else if nativeTurnEnd < 0 {
				// A matching answer cannot attribute an entire CLI turn by itself.
				candidates = nil
			}
			for _, j := range candidates {
				at := native[j].event.Time
				if j < seek {
					continue
				}
				if nativeTurnEnd >= 0 {
					if j >= nativeTurnEnd {
						break
					}
				} else if at.Before(start) || at.After(limit) {
					continue
				}
				sources = append(sources, native[j].source)
				e.MessageID = native[j].event.MessageID
				// A CLI may stream an assistant line with zeroed usage and write
				// the real counts to its own transcript. The native copy is the
				// same API call, so its usage fills the worker's event instead of
				// disappearing with the duplicate.
				if e.Usage == nil && native[j].event.Usage != nil {
					e.Usage = native[j].event.Usage
					if e.UsageID == "" {
						e.UsageID = native[j].event.UsageID
					}
				}
				if e.TurnID != "" {
					link = &store.CompletionLink{Offset: native[j].offset, Index: native[j].index, TurnID: e.TurnID, Turn: e.Turn}
				}
				used[j] = true
				if e.Type == engine.TypeUser {
					// Once the prompt is matched, the original file may
					// timestamp its reply after the worker has finished.
					// The next native prompt is the boundary in that file.
					nativeTurnEnd = len(native)
					for k := j + 1; k < len(native); k++ {
						if native[k].event.Type == engine.TypeUser {
							nativeTurnEnd = k
							break
						}
					}
					if _, images := engine.MessageParts(native[j].event.Text); len(images) > 0 {
						e.Text = native[j].event.Text
					}
					// Every kind of event the worker recorded for this turn is
					// already in the output, so a native row of that kind — a
					// truncated reply, an unnamed call — is its duplicate. A kind
					// the worker turn lacks came only from the CLI and stays.
					owned := make(map[string]bool, turnEnd-i)
					for _, item := range worker[i:turnEnd] {
						owned[item.event.Type] = true
					}
					for k := j; k < nativeTurnEnd; k++ {
						covered[k] = owned[native[k].event.Type]
					}
				}
				seek = j + 1
				break
			}
		}
		out = append(out, local.ConversationEvent{Sources: sources, Event: e, NativeLink: link})
	}
	for i, item := range native {
		if !used[i] && !covered[i] && (activeFrom.IsZero() || item.event.Time.Before(activeFrom)) {
			out = append(out, local.ConversationEvent{Sources: []string{item.source}, Event: item.event})
		}
	}
	slices.SortStableFunc(out, func(a, b local.ConversationEvent) int { return a.Event.Time.Compare(b.Event.Time) })
	return out
}

// A native prompt is linked by a shared native ID, or by one matching prompt
// accompanied by matching output before the next native prompt. Identical
// prompts in the same window remain independent even if one answer matches.
func nativePromptCandidates(native []observedEvent, candidates []int, turn []observedEvent, start, limit time.Time, seek int, engineID string) []int {
	prompt := turn[0].event
	exact := -1
	match := -1
	count := 0
	for _, j := range candidates {
		e := native[j].event
		if j < seek || e.Time.Before(start) || e.Time.After(limit) {
			continue
		}
		if prompt.NativeMessageID != "" && e.NativeMessageID == prompt.NativeMessageID {
			if exact >= 0 {
				return nil
			}
			exact = j
		}
		match = j
		count++
	}
	if exact >= 0 {
		return []int{exact}
	}
	if count != 1 {
		return nil
	}
	nativeText := native[match].event.Text
	if nativeHasImages := hasMessageImages(nativeText); prompt.Text != nativeText && (hasMessageImages(prompt.Text) || nativeHasImages) {
		// AGY's history can omit images from a prompt. Match a text-only copy
		// if the turn output below corroborates it, retaining the worker's images.
		if engineID != "agy" || nativeHasImages || messageMatchText(prompt.Text) != strings.TrimSpace(nativeText) {
			return nil
		}
	}
	evidence := map[string]bool{}
	for _, entry := range turn[1:] {
		// A steer sent while the turn runs is a worker-only user message; the
		// CLI does not write it to its transcript as a new prompt. It must not
		// end the evidence that links the opening prompt to its native copy.
		if entry.event.Type == engine.TypeUser {
			continue
		}
		// Thinking counts: a CLI that truncates a long reply in its own
		// transcript keeps the reasoning whole, so it still links the prompt to
		// the copy the worker recorded.
		if entry.event.Type == engine.TypeAssistant || entry.event.Type == engine.TypeThinking || entry.event.CallID != "" {
			if key := eventMatch(entry.event, engineID); key != "" {
				evidence[key] = true
			}
		}
	}
	for _, entry := range native[match+1:] {
		if entry.event.Type == engine.TypeUser {
			break
		}
		if evidence[eventMatch(entry.event, engineID)] {
			return []int{match}
		}
	}
	return nil
}

var messageImages = regexp.MustCompile(`!\[[^]\n]*\]\((?:<[^>\n]+>|[^)\n]+)\)`)

func hasMessageImages(text string) bool {
	return messageImages.MatchString(text) || strings.Contains(text, "Local image files, to read with the Read tool:")
}

func messageMatchText(text string) string {
	if before, _, ok := strings.Cut(text, "\n\nLocal image files, to read with the Read tool:"); ok {
		text = before
	}
	return strings.TrimSpace(messageImages.ReplaceAllString(text, ""))
}

func eventMatch(e engine.Event, engineID string) string {
	switch e.Type {
	case engine.TypeUser:
		text := messageMatchText(e.Text)
		if text == "" && hasMessageImages(e.Text) {
			text = "[images]"
		}
		if text != "" {
			return e.Type + "/" + text
		}
	case engine.TypeAssistant, engine.TypeThinking, engine.TypeNotice:
		if text := strings.TrimSpace(e.Text); text != "" {
			return e.Type + "/" + text
		}
	case engine.TypeToolResult:
		// agy names a call neither in its live steps nor in its native history,
		// so the tool's own output is what identifies the same call on both sides.
		if engineID == "agy" {
			if text := strings.TrimSpace(e.Output); text != "" {
				return e.Type + "/" + text
			}
		}
		fallthrough
	case engine.TypeToolUse:
		if e.CallID != "" {
			return e.Type + "/" + e.CallID
		}
	case engine.TypeUsage:
		if e.UsageID != "" {
			return e.Type + "/" + e.UsageID
		}
	}
	return ""
}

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
	c, t, err := s.snapshot(ctx, p.ID, true)
	if err != nil {
		return t, err
	}
	t, err = s.readPage(ctx, c, t, p, "", false)
	if err != nil {
		return t, err
	}
	if view != session.ViewSummary && view != session.ViewTurn {
		return t, nil
	}
	// Canonicalize the window before folding it, exactly as a reader holding
	// the pages does, so a summary's key names the same row the details use.
	// Usage rows that do not name a model use the session's, matching what the
	// desktop passes when it folds the same events locally.
	model, effort := s.modelEffort(ctx, c)
	turns := turnview.Build(engine.CanonicalizeWindow(t.Events), model, effort)
	switch view {
	case session.ViewSummary:
		t.Turns = turnview.Summarize(turns)
	case session.ViewTurn:
		turn := turnview.Find(turns, p.TurnKey)
		if turn == nil {
			// The window is bounded. A turn from an older summary page or a
			// notification can be outside it; read that turn alone instead of
			// loading the whole transcript.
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
	var items []local.CursorEvent
	var err error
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
		t.Next = item.Cursor + ConversationCursorBase
		if turn == "" || item.Event.TurnID == turn {
			t.Events = append(t.Events, item.Event)
		}
	}
	if p.After == 0 {
		slices.SortStableFunc(t.Events, func(a, b engine.Event) int { return a.Time.Compare(b.Time) })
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
	return t, nil
}

// Follow serves a single resumable stream. Complete events are published to the
// journal before delivery, and transient deltas keep the last durable cursor.
func (s *Conversations) Follow(ctx context.Context, p ConversationFollow, send func(ConversationUpdate) error) error {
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
	// The published journal is already on disk. Send it before reconciling:
	// catching up a large state directory can take seconds, and a follower
	// should not start with an empty view and wait for it.
	if p.After == 0 {
		if c, err := s.manager.Conversation(ctx, p.ID); err == nil {
			// Remember the revision before reading the page. The journal can be
			// replaced while sending it, and the next iteration must reset it.
			rev, revisionErr := s.db.ConversationRevision(ctx, c.ID)
			t := store.Transcript{Session: c.ID, Events: []engine.Event{}}
			if len(c.Managed) > 0 {
				t.Status = c.Managed[len(c.Managed)-1].Status
			}
			// A journal that says nothing yet is not a view: leave the read to the
			// loop, which reconciles first and then applies latest-turn. Taking the
			// empty page would move the cursor past zero and lose that cut.
			if t, err = s.readPage(ctx, c, t, p.ConversationRead, p.TurnID, p.LatestTurn); err == nil && revisionErr == nil && len(t.Events) > 0 {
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
	for {
		if s.refresh != nil && time.Since(lastRefresh) >= syncEvery {
			s.refresh(ctx)
			lastRefresh = time.Now()
		}
		c, t, err := s.snapshot(ctx, p.ID, first)
		if err != nil {
			return err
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
			if err = send(ConversationUpdate{Transcript: t, Done: done, Reset: reset}); err != nil || done {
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
