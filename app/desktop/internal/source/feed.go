package source

import (
	"context"
	"sync"

	"github.com/AllenXu93/oneAgent/app/desktop/internal/model"
	"github.com/AllenXu93/oneAgent/pkg/daemonapi"
)

// SessionsUpdate is one push from the daemon's feeds: every row the window
// should show, which keys changed, and the footer's source line.
type SessionsUpdate struct {
	Rows []model.Session
	// Changed names the rows that changed in this push, so the window knows
	// when to reread the open transcript.
	Changed []string
	// Full marks a source that sent its whole row set, such as a feed that
	// just reconnected.
	Full bool
	// LocalSnapshot is a successful full local read, even with zero rows.
	LocalSnapshot bool
	Status        string
	Err           string
	// ErrRemote marks Err as a gateway failure: only other machines' rows are
	// missing, while this machine's store still reads normally.
	ErrRemote        bool
	InventoryChanged bool
}

// FollowSessions keeps the window's rows current until ctx ends. The daemon
// watches this machine and the gateway and pushes each as its own feed; the
// window composes them, because whether a row is shown, how it is grouped and
// what was read are the window's decisions.
func (s *Sessions) FollowSessions(ctx context.Context, update func(SessionsUpdate) error) error {
	feedCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, name := range []string{daemonapi.FleetSourceLocal, daemonapi.FleetSourceRemote} {
		wg.Add(1)
		go func(source string) {
			defer wg.Done()
			errs <- s.conversations.FollowList(feedCtx, source, func(msg daemonapi.FleetFeedMessage) error {
				return s.applyFeed(feedCtx, source, msg, update)
			})
		}(name)
	}
	// One feed failing means the daemon is going away or restarting. The other
	// feed is stopped with it, and the caller subscribes both again.
	err := <-errs
	cancel()
	wg.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

// applyFeed folds one message into the source's rows and sends the composed
// result. composeMu keeps the two feeds from delivering an older composed list
// after a newer one.
func (s *Sessions) applyFeed(ctx context.Context, source string, msg daemonapi.FleetFeedMessage, update func(SessionsUpdate) error) error {
	s.composeMu.Lock()
	defer s.composeMu.Unlock()

	s.feedMu.Lock()
	if s.feedRows == nil {
		s.feedRows = map[string]map[string]daemonapi.FleetRow{}
	}
	if s.feedStatus == nil {
		s.feedStatus = map[string]string{}
	}
	if s.feedErr == nil {
		s.feedErr = map[string]string{}
	}
	rows := s.feedRows[source]
	if rows == nil || msg.Full {
		rows = make(map[string]daemonapi.FleetRow, len(msg.Rows))
		for _, row := range msg.Rows {
			rows[row.Key] = row
		}
	} else {
		for _, row := range msg.Upsert {
			rows[row.Key] = row
		}
		for _, key := range msg.Removed {
			delete(rows, key)
		}
	}
	if source == daemonapi.FleetSourceRemote || msg.Full && msg.Error == "" {
		s.feedRows[source] = rows
	}
	if msg.Status != "" || msg.Full {
		s.feedStatus[source] = msg.Status
	}
	s.feedErr[source] = msg.Error

	local, remote := s.feedRows[daemonapi.FleetSourceLocal], s.feedRows[daemonapi.FleetSourceRemote]
	status := s.feedStatus[daemonapi.FleetSourceLocal]
	if part := s.feedStatus[daemonapi.FleetSourceRemote]; part != "" {
		if status != "" {
			status += " · " + part
		} else {
			status = part
		}
	}
	errText := s.feedErr[daemonapi.FleetSourceLocal]
	errRemote := false
	if errText == "" {
		errText = s.feedErr[daemonapi.FleetSourceRemote]
		errRemote = errText != ""
	}
	// Cache early gateway pushes, but never publish a remote-only startup
	// snapshot or initialize read marks from it. A valid empty local
	// snapshot is a non-nil map, unlike a failed first read.
	s.pendingInventory = s.pendingInventory || msg.InventoryChanged
	if local == nil {
		s.feedMu.Unlock()
		if source == daemonapi.FleetSourceLocal && msg.Error != "" {
			return update(SessionsUpdate{Err: msg.Error})
		}
		return nil
	}
	inventory := s.pendingInventory
	s.pendingInventory = false
	s.feedMu.Unlock()

	changed := make([]string, 0, len(msg.Upsert)+len(msg.Removed))
	for _, row := range msg.Upsert {
		changed = append(changed, row.Key)
	}
	changed = append(changed, msg.Removed...)

	composed := s.compose(ctx, local, remote, status, errText, changed, msg.Full)
	composed.ErrRemote = errRemote
	composed.LocalSnapshot = source == daemonapi.FleetSourceLocal && msg.Full && msg.Error == ""
	composed.InventoryChanged = inventory
	return update(composed)
}

// compose turns both feeds into the rows the window shows, with its own
// preferences and unread marks applied. Remote rows go first: a key this
// machine also holds is shown from its local row, which is fresher.
func (s *Sessions) compose(ctx context.Context, local, remote map[string]daemonapi.FleetRow, status, errText string, changed []string, full bool) SessionsUpdate {
	out := make([]model.Session, 0, len(local)+len(remote))
	routes := make(map[string]route, len(local)+len(remote))
	merged := make([]daemonapi.FleetRow, 0, len(local)+len(remote))
	for _, rows := range []map[string]daemonapi.FleetRow{remote, local} {
		for _, item := range rows {
			merged = append(merged, item)
		}
	}
	s.mergeSharedState(merged)
	for _, rows := range []map[string]daemonapi.FleetRow{remote, local} {
		for _, item := range rows {
			view, r := mapRow(item.Session, s.cfg.Machine)
			view.Key = item.Key
			view.ReviewStatus = item.ReviewStatus
			view.ReviewRevision = item.ReviewRevision
			view.WorkspaceGroup, view.WorkspaceGroupID = item.WorkspaceGroup, item.WorkspaceGroupID
			if !view.Remote {
				s.migratePrefs(view.Key, "c:"+item.Engine+":"+item.NativeID, "m:"+item.ManagedID, "m:"+view.Key)
			} else if item.ManagedID != "" {
				s.migratePrefs(view.Key, PendingRemoteSpeedKey(view.Machine, item.ManagedID))
			}
			s.applyPrefs(&view)
			if _, seen := routes[view.Key]; seen {
				continue
			}
			routes[view.Key] = r
			out = append(out, view)
		}
	}

	s.mu.Lock()
	s.routes, s.status = routes, status
	s.mu.Unlock()

	// The first rows start everything read, the same as the first list.
	s.initializeRead(out)

	// Like the list, the daemon corrects event-based activity; only rows that
	// would be unread need the extra lookup.
	s.correctUnread(ctx, out, routes)
	return SessionsUpdate{Rows: out, Changed: changed, Full: full, Status: status, Err: errText}
}
