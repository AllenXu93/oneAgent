// Package memstore is a store.Store in memory, for tests that have no Postgres. It
// follows store/postgres in what a caller can see: events are deduplicated by file
// position, cursors are event IDs, and a claimed command is never claimed again.
package memstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/turnresult"
)

type event struct {
	id     int64
	ref    store.Ref
	offset int64
	index  int
	event  engine.Event
}

// position is where an event sits in its session's file.
type position struct {
	ref    store.Ref
	offset int64
	index  int
}

type command struct {
	machine, output, failure string
	payload                  []byte
	claimed, done            bool
}

// workspaceGroup is one server-side workspace, with the machine workspaces
// that belong to it.
type workspaceGroup struct {
	id, name, repo string
	members        []store.WorkspaceRef
}

// Store is safe for concurrent use.
type Store struct {
	mu              sync.Mutex
	seen            map[string]time.Time
	sessions        map[store.Ref]store.Session
	reads           map[store.Ref]time.Time
	flags           map[string]store.SessionFlags
	machines        map[string]store.MachineInfo
	events          []event
	seenAt          map[position]bool
	commands        []*command
	resultImages    map[resultImageKey]store.TurnImage
	resultSummaries map[resultImageKey]turnresult.Reply
	resultUploads   map[resultUploadKey]resultUpload
	requests        map[string]int64

	groups   map[string]*workspaceGroup // by server ID
	keyGroup map[string]string          // machine workspace key → server ID
}

// New returns an empty store.
func New() *Store {
	return &Store{
		seen: map[string]time.Time{}, sessions: map[store.Ref]store.Session{}, reads: map[store.Ref]time.Time{}, machines: map[string]store.MachineInfo{}, seenAt: map[position]bool{},
		groups: map[string]*workspaceGroup{}, keyGroup: map[string]string{},
		resultImages: map[resultImageKey]store.TurnImage{}, resultSummaries: map[resultImageKey]turnresult.Reply{}, resultUploads: map[resultUploadKey]resultUpload{}, requests: map[string]int64{},
	}
}

func (s *Store) Close() {}

func (s *Store) Heartbeat(_ context.Context, machine string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen[machine] = time.Now()
	return nil
}

func (s *Store) Online(_ context.Context, machine string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.seen[machine]
	return ok && time.Since(at) < store.OfflineAfter, nil
}

func (s *Store) Machines(context.Context) ([]store.MachineStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]store.MachineStatus, 0, len(s.seen))
	for machine, at := range s.seen {
		out = append(out, store.MachineStatus{
			Machine:  machine,
			LastSeen: at.UTC(),
			Online:   time.Since(at) < store.OfflineAfter,
		})
	}
	slices.SortFunc(out, func(a, b store.MachineStatus) int {
		return b.LastSeen.Compare(a.LastSeen)
	})
	return out, nil
}

func (s *Store) WriteBatch(_ context.Context, row store.Session, events []store.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	row.Address = row.Ref.String()
	if old, ok := s.sessions[row.Ref]; ok {
		if row.Title == "" || !row.TitleSynced && old.Title != "" && old.Title != old.CWD {
			row.Title = old.Title
		}
		if !row.TitleSynced && row.CustomTitle == "" {
			row.CustomTitle = old.CustomTitle
		}
		if row.Activity.IsZero() {
			row.Activity = old.Activity
		}
		if old.Started != nil {
			row.Started = old.Started
		}
		if old.Updated.After(row.Updated) {
			row.Updated = old.Updated
		}
	}
	row.TitleSynced = false
	s.sessions[row.Ref] = row
	s.registerWorkspaceLocked(row.Machine, row.WorkspaceID, row.Workspace, row.CWD)
	for _, e := range events {
		key := position{row.Ref, e.Offset, e.Index}
		if !s.seenAt[key] {
			s.seenAt[key] = true
			s.events = append(s.events, event{id: int64(len(s.events) + 1), ref: row.Ref, offset: e.Offset, index: e.Index, event: e.Event})
		} else if len(e.Event.Parts) > 0 {
			for i := range s.events {
				old := &s.events[i]
				if old.ref == row.Ref && old.offset == e.Offset && old.index == e.Index {
					old.event.Parts = e.Event.Parts
					break
				}
			}
		}
	}
	return nil
}

func (s *Store) DeleteSession(_ context.Context, ref store.Ref) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, ref)
	for key := range s.resultImages {
		if key.ref == ref {
			delete(s.resultImages, key)
		}
	}
	for key := range s.resultSummaries {
		if key.ref == ref {
			delete(s.resultSummaries, key)
		}
	}
	for i := range s.events {
		if s.events[i].ref == ref {
			delete(s.seenAt, position{ref, s.events[i].offset, s.events[i].index})
			s.events[i].ref = store.Ref{}
		}
	}
	return nil
}

func (s *Store) WriteMachine(_ context.Context, machine string, info store.MachineInfo) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	info.Updated = time.Now().UTC()
	s.machines[machine] = info
	for _, w := range info.Workspaces {
		s.registerWorkspaceLocked(machine, w.Key, w.Name, w.Path)
	}
	return nil
}

// registerWorkspaceLocked records one machine workspace in a server workspace.
// Two machines naming the same key share one server workspace; a key that was
// merged into another group keeps that group.
func (s *Store) registerWorkspaceLocked(machine, key, name, path string) {
	if machine == "" || key == "" {
		return
	}
	id, ok := s.keyGroup[key]
	if !ok {
		id = store.WorkspaceIDFor(key)
		s.keyGroup[key] = id
	}
	g, ok := s.groups[id]
	if !ok {
		if name == "" {
			name = key
		}
		g = &workspaceGroup{id: id, name: name, repo: store.WorkspaceRepo(key)}
		s.groups[id] = g
	}
	for i := range g.members {
		if g.members[i].Machine == machine && g.members[i].Key == key {
			g.members[i].Name, g.members[i].Path = firstText(name, g.members[i].Name), firstText(path, g.members[i].Path)
			return
		}
	}
	g.members = append(g.members, store.WorkspaceRef{Machine: machine, Key: key, Name: name, Path: path})
}

func firstText(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func (s *Store) ReadMachine(_ context.Context, machine string) (store.MachineInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	info, ok := s.machines[machine]
	if !ok {
		return info, fmt.Errorf("no information for machine %s", machine)
	}
	return info, nil
}

func (s *Store) WorkspaceGroups(context.Context) ([]store.WorkspaceGroup, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]store.WorkspaceGroup, 0, len(s.groups))
	for _, g := range s.groups {
		out = append(out, g.snapshot())
	}
	slices.SortFunc(out, func(a, b store.WorkspaceGroup) int {
		if a.Name != b.Name {
			return strings.Compare(a.Name, b.Name)
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, nil
}

func (s *Store) MergeWorkspaces(_ context.Context, ids []string, name string) (store.WorkspaceGroup, error) {
	ids = distinct(ids)
	// One ID with a name renames that workspace instead of merging: the
	// desktop's "new multi-machine workspace".
	if len(ids) == 0 || (len(ids) == 1 && strings.TrimSpace(name) == "") {
		return store.WorkspaceGroup{}, errors.New("merge needs two workspaces, or a name for one")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	target, ok := s.groups[ids[0]]
	if !ok {
		return store.WorkspaceGroup{}, fmt.Errorf("workspace %s not found", ids[0])
	}
	for _, id := range ids[1:] {
		source, ok := s.groups[id]
		if !ok {
			return store.WorkspaceGroup{}, fmt.Errorf("workspace %s not found", id)
		}
		if source.repo != target.repo {
			return store.WorkspaceGroup{}, fmt.Errorf("workspace %s has git address %q, %s has %q", id, source.repo, target.id, target.repo)
		}
	}
	for _, id := range ids[1:] {
		source := s.groups[id]
		for _, member := range source.members {
			if !hasMember(target.members, member.Machine, member.Key) {
				target.members = append(target.members, member)
			}
			s.keyGroup[member.Key] = target.id
		}
		delete(s.groups, id)
	}
	if name != "" {
		target.name = name
	}
	return target.snapshot(), nil
}

// snapshot copies a group so a caller cannot change the store's own slice.
func (g *workspaceGroup) snapshot() store.WorkspaceGroup {
	members := slices.Clone(g.members)
	slices.SortFunc(members, func(a, b store.WorkspaceRef) int {
		if a.Machine != b.Machine {
			return strings.Compare(a.Machine, b.Machine)
		}
		return strings.Compare(a.Key, b.Key)
	})
	return store.WorkspaceGroup{ID: g.id, Name: g.name, Repo: g.repo, Members: members}
}

func hasMember(members []store.WorkspaceRef, machine, key string) bool {
	for _, member := range members {
		if member.Machine == machine && member.Key == key {
			return true
		}
	}
	return false
}

// distinct keeps the first occurrence of each non-empty ID.
func distinct(ids []string) []string {
	out := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// withStatus fills the status of a session nobody manages, like store/postgres.
func withStatus(row store.Session) store.Session {
	row.Status = store.NormalizeStatus(row.Status)
	if row.Status == "" {
		row.Status = store.CollectedStatus(row.State, row.Updated, time.Now())
	}
	if row.Status == store.StatusIncomplete && row.IncompleteReason == "" {
		row.IncompleteReason = store.CollectedReason(row.State, row.Updated, time.Now())
	}
	if !row.Activity.IsZero() {
		row.Updated, row.Activity = row.Activity, time.Time{}
	}
	if row.CustomTitle != "" {
		row.OriginalTitle, row.Title = row.Title, row.CustomTitle
	}
	return row
}

func (s *Store) ListSessions(_ context.Context, machine string, limit int) ([]store.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []store.Session{}
	for _, row := range s.sessions {
		if machine == "" || row.Machine == machine {
			out = append(out, withStatus(row))
		}
	}
	slices.SortFunc(out, func(a, b store.Session) int { return b.Updated.Compare(a.Updated) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) QuerySessions(ctx context.Context, q store.SessionQuery) ([]store.Session, int, error) {
	rows, err := s.ListSessions(ctx, q.Machine, 0)
	if err != nil {
		return nil, 0, err
	}
	rows = slices.DeleteFunc(rows, func(row store.Session) bool {
		return (q.Active && !row.IsActive()) || (q.ParentThreadID == "" && q.Archived != row.Archived) ||
			(q.ParentThreadID != "" && row.ParentThreadID != q.ParentThreadID) || (q.Managed && row.ManagedID == "") ||
			(q.Engine != "" && row.Engine != q.Engine) || !store.UnderDir(row.CWD, q.CWD) ||
			(q.Workspace != "" && row.Workspace != q.Workspace) ||
			(q.WorkspaceID != "" && row.WorkspaceID != q.WorkspaceID) ||
			(len(q.Machines) != 0 && !slices.Contains(q.Machines, row.Machine)) || !q.MatchesMetadata(row)
	})
	total := len(rows)
	if q.After != nil || q.Query != "" {
		slices.SortFunc(rows, func(a, b store.Session) int {
			if cmp := b.Updated.Compare(a.Updated); cmp != 0 {
				return cmp
			}
			return strings.Compare(a.Ref.String(), b.Ref.String())
		})
		rows = slices.DeleteFunc(rows, func(row store.Session) bool { return !q.After.Includes(row) })
	}
	if q.Limit > 0 && len(rows) > q.Limit {
		rows = rows[:q.Limit]
	}
	return rows, total, nil
}

func (s *Store) GetSession(_ context.Context, ref store.Ref) (store.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.sessions[ref]
	if !ok {
		return row, fmt.Errorf("no session %s", ref)
	}
	return withStatus(row), nil
}

func (s *Store) ReadMarks(_ context.Context, refs []store.Ref) (map[string]time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]time.Time, len(refs))
	for _, ref := range refs {
		if at, ok := s.reads[ref]; ok {
			out[ref.String()] = at
		}
	}
	return out, nil
}

func (s *Store) MarkRead(_ context.Context, ref store.Ref, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if at.After(s.reads[ref]) {
		s.reads[ref] = at
	}
	return nil
}

func (s *Store) EventCursorExists(_ context.Context, ref store.Ref, cursor int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cursor > 0 && cursor <= int64(len(s.events)) && s.events[cursor-1].ref == ref, nil
}

func (s *Store) indexTranscript(ref store.Ref) []store.TranscriptRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	var records []store.TranscriptRecord
	for _, e := range s.events {
		if e.ref == ref {
			records = append(records, store.TranscriptRecord{Cursor: e.id, Offset: e.offset, Index: e.index, Event: e.event})
		}
	}
	store.IndexTranscriptRecords(ref, records)
	return records
}

func (s *Store) ReadEvents(_ context.Context, ref store.Ref, after int64, tail int) ([]engine.Event, int64, error) {
	events, next := store.TranscriptRecordsAfter(s.indexTranscript(ref), after, tail)
	return events, next, nil
}

func (s *Store) ReadEventWindow(_ context.Context, ref store.Ref, before int64, tail int) (store.Transcript, error) {
	return store.TranscriptRecordWindow(s.indexTranscript(ref), before, tail)
}

func (s *Store) Enqueue(_ context.Context, machine string, payload any) (int64, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := payload.(store.Command); ok && c.RequestKey != "" {
		key := machine + "\x00" + c.RequestKey
		if id, exists := s.requests[key]; exists {
			previous := s.commands[id-1].payload
			if !bytes.Equal(data, previous) {
				if c.RequestDigest == "" {
					return 0, store.ErrRequestConflict
				}
				var first store.Command
				if err := json.Unmarshal(previous, &first); err != nil {
					return 0, err
				}
				if first.RequestDigest == "" {
					// Requests already recorded before digests only support an exact replay.
					c.RequestDigest = ""
					legacy, err := json.Marshal(c)
					if err != nil {
						return 0, err
					}
					if !bytes.Equal(previous, legacy) {
						return 0, store.ErrRequestConflict
					}
				} else if first.RequestDigest != c.RequestDigest || !reflect.DeepEqual(sendContent(first), sendContent(c)) {
					return 0, store.ErrRequestConflict
				}
			}
			return id, nil
		}
		s.requests[key] = int64(len(s.commands) + 1)
	}
	s.commands = append(s.commands, &command{machine: machine, payload: data})
	return int64(len(s.commands)), nil
}

func (s *Store) Claim(_ context.Context, machine string) (int64, []byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, c := range s.commands {
		if c.machine == machine && !c.claimed {
			c.claimed = true
			return int64(i + 1), c.payload, nil
		}
	}
	return 0, nil, nil
}

func (s *Store) Finish(_ context.Context, id int64, output, failure string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.commands[id-1]
	c.output, c.failure, c.done = output, failure, true
	return nil
}

func (s *Store) Result(_ context.Context, id int64) (string, string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.commands[id-1]
	return c.output, c.failure, c.done, nil
}

// SearchSessions finds sessions whose title, message text or tool output contains
// the query, newest first.
func (s *Store) SearchSessions(_ context.Context, opts store.SearchOptions) ([]store.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	query := strings.ToLower(opts.Query)
	matched := map[store.Ref]bool{}
	for _, event := range s.events {
		if strings.Contains(strings.ToLower(event.event.Text), query) ||
			strings.Contains(strings.ToLower(event.event.Output), query) {
			matched[event.ref] = true
		}
	}
	out := []store.Session{}
	for ref, row := range s.sessions {
		if opts.Machine != "" && row.Machine != opts.Machine {
			continue
		}
		if opts.Engine != "" && row.Engine != opts.Engine {
			continue
		}
		if opts.CWD != "" && !store.UnderDir(row.CWD, opts.CWD) {
			continue
		}
		if !matched[ref] && !strings.Contains(strings.ToLower(row.Title), query) {
			continue
		}
		out = append(out, withStatus(row))
	}
	slices.SortFunc(out, func(a, b store.Session) int { return b.Updated.Compare(a.Updated) })
	if opts.Limit > 0 && len(out) > opts.Limit {
		out = out[:opts.Limit]
	}
	return out, nil
}

// sendContent keeps caller data while removing routing details that can change
// when the same native conversation is adopted or its daemon is updated.
func sendContent(c store.Command) store.Command {
	if c.Prompt != "" {
		c.Text = c.Prompt
	}
	c.Kind, c.ID, c.CWD, c.Resume, c.Prompt, c.TurnID = "", "", "", "", "", ""
	c.Queue, c.Version = false, 0
	if len(c.Images) == 0 {
		c.Images = nil
	}
	if len(c.AttachmentIDs) == 0 {
		c.AttachmentIDs = nil
	}
	return c
}

func (s *Store) CommandReceipt(_ context.Context, ref store.Ref, key string) (store.SendReceipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.requests[ref.Machine+"\x00"+key]; ok {
		c := s.commands[id-1]
		var command store.Command
		if err := json.Unmarshal(c.payload, &command); err != nil {
			return store.SendReceipt{}, err
		}
		if command.Engine == ref.Engine && command.NativeID == ref.NativeID &&
			(command.Kind == "send_message" || command.Kind == "send_attachment" || command.Kind == "send" || command.Kind == "run") {
			return store.CommandSendReceipt(c.output, c.failure, c.done), nil
		}
	}
	return store.SendReceipt{State: store.SendUnknown}, nil
}

func (s *Store) SessionFlags(_ context.Context, refs []store.Ref) (map[string]store.SessionFlags, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]store.SessionFlags{}
	for _, ref := range refs {
		if flags, ok := s.flags[ref.String()]; ok {
			out[ref.String()] = flags
		}
	}
	return out, nil
}

func (s *Store) SetSessionFlags(_ context.Context, changes map[string]store.SessionFlags) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.flags == nil {
		s.flags = map[string]store.SessionFlags{}
	}
	for key, change := range changes {
		old := s.flags[key]
		if change.Pin.At > old.Pin.At {
			old.Pin = change.Pin
		}
		if change.Follow.At > old.Follow.At {
			old.Follow = change.Follow
		}
		s.flags[key] = old
	}
	return nil
}
