// Package fleet reaches other machines through the shared database: it lists and reads
// their sessions (--remote) and sends their daemons commands (--machine). Nothing here
// prints, reads os.Args or exits.
package fleet

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/internal/testwait"
	"github.com/AllenXu93/oneAgent/pkg/turnview"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
)

// Timeout is how long a caller should allow a query or a command sent to another
// machine. Dispatch gives up when its context ends and names this value in the error.
const Timeout = 30 * time.Second

// chatOverfetch is how many stored events Read first asks for per chat entry wanted.
const chatOverfetch = 8

// ErrOffline means the machine's daemon has not sent a heartbeat recently.
var ErrOffline = errors.New("fleet: machine offline")

type offline struct{ machine string }

func (e offline) Error() string {
	return fmt.Sprintf("machine %s is offline: its daemon has not sent a heartbeat for over %v", e.machine, store.OfflineAfter)
}

func (offline) Is(target error) bool { return target == ErrOffline }

// List returns the sessions the machines' daemons collected, newest first, and how many
// matched before the limit.
func List(ctx context.Context, db store.Store, q store.SessionQuery) ([]store.Session, int, error) {
	return db.QuerySessions(ctx, q)
}

// Get and Read take any store.Reader, so they also serve the sessions collected on this
// machine from its local store.

// Machine returns what a machine's daemon last reported about its CLIs and their models.
func Machine(ctx context.Context, db store.Store, machine string) (store.MachineInfo, error) {
	return db.ReadMachine(ctx, machine)
}

// Get returns one collected session.
func Get(ctx context.Context, db store.Reader, ref store.Ref) (store.Session, error) {
	return db.GetSession(ctx, ref)
}

// ReadParams selects events: those after a cursor, or only the last Tail of them. After
// and Tail cannot be combined: the cursor returned moves past everything, so what Tail cut
// could never be read.
type ReadParams struct {
	Ref   store.Ref
	After int64
	// Before requests the events immediately preceding this exclusive cursor.
	Before int64
	// Window selects a bounded raw window before applying the view.
	Window bool
	Tail   int
	View   session.View
	Raw    bool
	// SkipCanonical returns the stored events as they are. A reader that keeps
	// a transcript and fetches only pages canonicalizes the whole thing itself;
	// a page canonicalized alone would number its turns from one.
	SkipCanonical bool
}

// Read returns a page of a collected session's transcript in a view, or its stored
// events when Raw is set. Tail counts the entries after the view has merged them.
func Read(ctx context.Context, db store.Reader, p ReadParams) (store.Transcript, error) {
	if p.Before < 0 || p.Before > 0 && (p.After != 0 || p.Tail <= 0) {
		return store.Transcript{}, errors.New("invalid previous cursor")
	}
	if p.After > 0 && p.Tail > 0 {
		return store.Transcript{}, errors.New("a tail cannot be combined with a cursor")
	}
	row, err := db.GetSession(ctx, p.Ref)
	if err != nil {
		return store.Transcript{}, err
	}
	got := store.Transcript{Session: row.Address, Status: row.Status}
	if p.Before > 0 || p.Tail > 0 && (p.Window || p.Raw) {
		if reader, ok := db.(store.EventWindowReader); ok {
			page, err := reader.ReadEventWindow(ctx, p.Ref, p.Before, p.Tail)
			if err != nil {
				return store.Transcript{}, err
			}
			page.Session, page.Status = row.Address, row.Status
			for i := range page.Events {
				page.Events[i].Type = engine.NormalizeType(page.Events[i].Type)
			}
			if !p.SkipCanonical {
				page.Events = engine.Canonicalize(page.Events)
			}
			if !p.Raw {
				page = session.Project(page, p.View)
			}
			return page, nil
		}
		if p.Before > 0 {
			return store.Transcript{}, store.ErrHistoryCursor
		}
	}
	// The fewest stored events that can fill the page. The chat view drops most events, so
	// it starts wider and grows. The default view joins a call to its result, and a result
	// needs its call however far back it is, so it reads everything.
	fetch := 0
	switch {
	case p.Tail > 0 && (p.Raw || p.View == session.ViewFull):
		fetch = p.Tail + 1
	case p.Tail > 0 && p.View == session.ViewChat:
		fetch = p.Tail * chatOverfetch
	}
	for {
		events, next, err := db.ReadEvents(ctx, p.Ref, p.After, fetch)
		if err != nil {
			return store.Transcript{}, err
		}
		for i := range events {
			events[i].Type = engine.NormalizeType(events[i].Type)
		}
		got.Events, got.Next = events, next
		if !p.Raw {
			got = session.Project(got, p.View)
		}
		// Fewer events than asked for means there are no more.
		if fetch == 0 || len(got.Events) >= p.Tail || len(events) < fetch {
			break
		}
		fetch *= 2
	}
	if p.Tail > 0 && len(got.Events) > p.Tail {
		got.HasEarlier = true
		got.Events = got.Events[len(got.Events)-p.Tail:]
	}
	// A raw reader displays the transcript itself, so it gets the same canonical
	// turns and tool fields the local unified stream stores.
	if p.Raw && !p.SkipCanonical {
		got.Events = engine.Canonicalize(got.Events)
	}
	return got, nil
}

// turnPageSize is how much history one FindTurn step reads. It matches the
// window a summary folds, so opening an old turn costs the same per page as
// paging the summary does.
const turnPageSize = 4000

// TurnPage reads one raw transcript page. before is the exclusive cursor of
// an older page; zero asks for the newest.
type TurnPage func(ctx context.Context, before int64, tail int) (store.Transcript, error)

// FindTurn pages backwards until it holds every event of the turn key names.
// A summary or a notification can name a turn that has aged out of the bounded
// window; this reads only the pages that contain it instead of the whole
// transcript. Only an id: key, or a bare turn id, can be resolved this way:
// an n: key is an ordinal within one window and has no durable identity.
func FindTurn(ctx context.Context, page TurnPage, key, fallbackModel, fallbackEffort string) (*turnview.Turn, error) {
	if strings.HasPrefix(key, "n:") {
		return nil, store.ErrTurnNotFound
	}
	turnID := strings.TrimPrefix(key, "id:")
	if turnID == "" {
		return nil, store.ErrTurnNotFound
	}
	// Pages arrive newest first. A turn can cross a page boundary, so keep
	// walking back while the next page still has events of it.
	var matched []engine.Event
	found := false
	before := int64(0)
	for {
		p, err := page(ctx, before, turnPageSize)
		if err != nil {
			return nil, err
		}
		var inPage []engine.Event
		for _, e := range engine.TranscriptWindow(p.Events) {
			if e.TurnID == turnID {
				inPage = append(inPage, e)
			} else if e.Position > 0 && e.MessageID != "" && turnID == "history_"+e.MessageID {
				// A pre-index summary could use any message in the turn as
				// its key. Resolve that alias, then open the canonical turn.
				return FindTurn(ctx, page, e.TurnID, fallbackModel, fallbackEffort)
			}
		}
		if len(inPage) > 0 {
			matched = append(inPage, matched...)
			found = true
		} else if found {
			break
		}
		if !p.HasEarlier || p.Previous <= 0 || p.Previous == before {
			break
		}
		before = p.Previous
	}
	if !found {
		return nil, store.ErrTurnNotFound
	}
	turns := turnview.Build(engine.TranscriptWindow(matched), fallbackModel, fallbackEffort)
	turn := turnview.Find(turns, key)
	if turn == nil {
		return nil, store.ErrTurnNotFound
	}
	return turn, nil
}

// Dispatch sends a command to a machine's daemon and returns its output once it has
// run. A failure on that machine comes back as the error.
func Dispatch(ctx context.Context, db store.Store, machine string, command store.Command) (string, error) {
	return DispatchWithNotify(ctx, db, machine, command, nil)
}

// DispatchWithNotify lets a gateway wake the owner after a successful enqueue.
// Only the stored result can acknowledge execution.
func DispatchWithNotify(ctx context.Context, db store.Store, machine string, command store.Command, notify func(string)) (string, error) {
	online, err := db.Online(ctx, machine)
	if err != nil {
		return "", err
	}
	if !online {
		return "", offline{machine}
	}
	command.Version = command.RequiredVersion()
	id, err := db.Enqueue(ctx, machine, command)
	if err != nil {
		return "", err
	}
	if notify != nil {
		notify(machine)
	}
	if cleanup, ok := db.(interface {
		DiscardQueueRead(context.Context, int64) error
	}); ok && command.Kind == "queue" {
		defer func() {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			_ = cleanup.DiscardQueueRead(cleanupCtx, id)
		}()
	}
	if transient, ok := db.(store.TransientResultStore); ok && (command.Kind == "turn_result" || command.Kind == "browse_dirs") {
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_ = transient.ForgetTurnResult(cleanup, id)
		}()
	}
	for {
		output, failure, done, err := db.Result(ctx, id)
		if errors.Is(err, context.DeadlineExceeded) || (err == nil && !done && ctx.Err() != nil) {
			break
		}
		if err != nil {
			return "", err
		}
		if done {
			if failure != "" {
				return "", errors.New(failure)
			}
			return output, nil
		}
		time.Sleep(testwait.Period(200 * time.Millisecond))
	}
	return "", fmt.Errorf("%w: command %d may still run; the other machine needs [remote] accept_commands", store.ErrSendUnknown, id)
}
