// Package coordinator is the gateway's single-host control store when handoff
// documents live in a mounted drive. Its SQLite database stays on local disk.
package coordinator

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/turnresult"
	"github.com/AllenXu93/oneAgent/store"
	_ "modernc.org/sqlite"
)

type Store struct{ db *sql.DB }

func Open(ctx context.Context, dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path, err := filepath.Abs(filepath.Join(dir, "gateway.db"))
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: path}
	db, err := sql.Open("sqlite", u.String()+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_txlock=immediate")
	if err != nil {
		return nil, err
	}
	_, err = db.ExecContext(ctx, `
 CREATE TABLE IF NOT EXISTS sessions(ref TEXT PRIMARY KEY,machine TEXT NOT NULL,body BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS session_generation_floors(ref TEXT PRIMARY KEY,min_generation INTEGER NOT NULL DEFAULT 0);
 CREATE TABLE IF NOT EXISTS events(id INTEGER PRIMARY KEY AUTOINCREMENT,ref TEXT NOT NULL,pos INTEGER NOT NULL,idx INTEGER NOT NULL,body BLOB NOT NULL,source_generation INTEGER NOT NULL DEFAULT 0,UNIQUE(ref,pos,idx));
 CREATE INDEX IF NOT EXISTS by_session ON events(ref,id);
 CREATE TABLE IF NOT EXISTS machines(name TEXT PRIMARY KEY,seen INTEGER NOT NULL DEFAULT 0,info BLOB);
 CREATE TABLE IF NOT EXISTS members(machine TEXT NOT NULL,key TEXT NOT NULL,gid TEXT NOT NULL,name TEXT NOT NULL,path TEXT NOT NULL,paths TEXT NOT NULL DEFAULT '',PRIMARY KEY(machine,key));
 CREATE TABLE IF NOT EXISTS groups(id TEXT PRIMARY KEY,name TEXT NOT NULL,repo TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS workspace_mappings(machine TEXT NOT NULL,key TEXT NOT NULL,gid TEXT NOT NULL,PRIMARY KEY(machine,key));
 CREATE TABLE IF NOT EXISTS commands(id INTEGER PRIMARY KEY AUTOINCREMENT,machine TEXT NOT NULL,body BLOB NOT NULL,created INTEGER NOT NULL,claimed INTEGER NOT NULL DEFAULT 0,done INTEGER NOT NULL DEFAULT 0,output TEXT NOT NULL DEFAULT '',failure TEXT NOT NULL DEFAULT '');
 CREATE INDEX IF NOT EXISTS transient_commands ON commands(machine,created) WHERE json_extract(body,'$.kind') IN ('turn_result','browse_dirs');
 CREATE TABLE IF NOT EXISTS session_flags (
	ref TEXT PRIMARY KEY, pinned BOOLEAN NOT NULL, pinned_at BIGINT NOT NULL,
	followed BOOLEAN NOT NULL, followed_at BIGINT NOT NULL
 );
 CREATE TABLE IF NOT EXISTS reads(ref TEXT PRIMARY KEY,at INTEGER NOT NULL);
 CREATE INDEX IF NOT EXISTS command_request_key ON commands(machine,json_extract(body,'$.request_key'))
  WHERE json_extract(body,'$.request_key')<>'';
 DROP INDEX IF EXISTS command_request;
 `)
	if err != nil {
		db.Close()
		return nil, err
	}
	_, _ = db.ExecContext(ctx, `ALTER TABLE members ADD COLUMN paths TEXT NOT NULL DEFAULT ''`)
	if err = migrateCoordinatorEventGeneration(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db}, nil
}

func migrateCoordinatorEventGeneration(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(events)`)
	if err != nil {
		return err
	}
	hasSourceGen := false
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err = rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		if name == "source_generation" {
			hasSourceGen = true
		}
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if hasSourceGen {
		return nil
	}
	if _, err = tx.ExecContext(ctx, `ALTER TABLE events ADD COLUMN source_generation INTEGER NOT NULL DEFAULT 0`); err != nil {
		return err
	}
	sRows, err := tx.QueryContext(ctx, `SELECT ref, body FROM sessions`)
	if err != nil {
		return err
	}
	type sessGen struct {
		ref string
		gen int64
	}
	var toBackfill []sessGen
	for sRows.Next() {
		var ref string
		var raw []byte
		if err = sRows.Scan(&ref, &raw); err != nil {
			sRows.Close()
			return err
		}
		var sess store.Session
		if json.Unmarshal(raw, &sess) == nil && sess.SourceGeneration > 0 {
			toBackfill = append(toBackfill, sessGen{ref: ref, gen: sess.SourceGeneration})
		}
	}
	if err = sRows.Err(); err != nil {
		sRows.Close()
		return err
	}
	sRows.Close()
	for _, item := range toBackfill {
		if _, err = tx.ExecContext(ctx, `UPDATE events SET source_generation = ? WHERE ref = ? AND source_generation = 0`, item.gen, item.ref); err != nil {
			return err
		}
	}
	return tx.Commit()
}
func (s *Store) Close() { _ = s.db.Close() }
func (s *Store) Heartbeat(ctx context.Context, m string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM commands WHERE machine=? AND created<? AND json_extract(body,'$.kind') IN ('turn_result','browse_dirs')`, m, time.Now().Add(-5*time.Minute).Unix()); err != nil {
		return err
	}
	_, e := s.db.ExecContext(ctx, "INSERT INTO machines(name,seen) VALUES(?,?) ON CONFLICT(name) DO UPDATE SET seen=excluded.seen", m, time.Now().Unix())
	return e
}
func (s *Store) Online(ctx context.Context, m string) (bool, error) {
	var ok bool
	e := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM machines WHERE name=? AND seen>?)", m, time.Now().Add(-store.OfflineAfter).Unix()).Scan(&ok)
	return ok, e
}
func (s *Store) Machines(ctx context.Context) ([]store.MachineStatus, error) {
	rows, e := s.db.QueryContext(ctx, "SELECT name,seen FROM machines ORDER BY name")
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []store.MachineStatus{}
	for rows.Next() {
		var m store.MachineStatus
		var seen int64
		if e = rows.Scan(&m.Machine, &seen); e != nil {
			return nil, e
		}
		m.LastSeen = time.Unix(seen, 0).UTC()
		m.Online = time.Since(m.LastSeen) < store.OfflineAfter
		out = append(out, m)
	}
	return out, rows.Err()
}
func register(ctx context.Context, tx *sql.Tx, m string, w store.WorkspaceRef) error {
	if w.Key == "" {
		return nil
	}
	gid := store.WorkspaceIDFor(w.Key)
	var prior string
	e := tx.QueryRowContext(ctx, "SELECT gid FROM members WHERE key=? LIMIT 1", w.Key).Scan(&prior)
	if e == nil {
		gid = prior
	} else if !errors.Is(e, sql.ErrNoRows) {
		return e
	}
	if _, e = tx.ExecContext(ctx, "INSERT OR IGNORE INTO groups VALUES(?,?,?)", gid, w.Name, store.WorkspaceRepo(w.Key)); e != nil {
		return e
	}
	pathsJSON := ""
	if len(w.Paths) > 0 {
		if encoded, err := json.Marshal(w.Paths); err == nil {
			pathsJSON = string(encoded)
		}
	}
	_, e = tx.ExecContext(ctx, `INSERT INTO members(machine,key,gid,name,path,paths) VALUES(?,?,?,?,?,?) ON CONFLICT(machine,key) DO UPDATE SET name=excluded.name,path=CASE WHEN excluded.path='' THEN members.path ELSE excluded.path END,paths=CASE WHEN excluded.paths='' THEN members.paths ELSE excluded.paths END`, m, w.Key, gid, w.Name, w.Path, pathsJSON)
	return e
}
func (s *Store) WriteMachine(ctx context.Context, m string, info store.MachineInfo) error {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	info.Updated = time.Now().UTC()
	b, e := json.Marshal(info)
	if e != nil {
		return e
	}
	if _, e = tx.ExecContext(ctx, "INSERT INTO machines(name,info) VALUES(?,?) ON CONFLICT(name) DO UPDATE SET info=excluded.info", m, b); e != nil {
		return e
	}
	for _, w := range info.Workspaces {
		if e = register(ctx, tx, m, w); e != nil {
			return e
		}
	}
	return tx.Commit()
}
func (s *Store) ReadMachine(ctx context.Context, m string) (store.MachineInfo, error) {
	var info store.MachineInfo
	var b []byte
	e := s.db.QueryRowContext(ctx, "SELECT info FROM machines WHERE name=? AND info IS NOT NULL", m).Scan(&b)
	if e == nil {
		e = json.Unmarshal(b, &info)
	}
	return info, e
}
func (s *Store) WriteBatch(ctx context.Context, r store.Session, events []store.Event) error {
	_, err := s.WriteBatchWithRevision(ctx, r, events)
	return err
}

func (s *Store) WriteBatchWithRevision(ctx context.Context, r store.Session, events []store.Event) (bool, error) {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return false, e
	}
	defer tx.Rollback()
	refKey := r.Ref.String()
	var floor int64
	if e = tx.QueryRowContext(ctx, "SELECT min_generation FROM session_generation_floors WHERE ref=?", refKey).Scan(&floor); e != nil && !errors.Is(e, sql.ErrNoRows) {
		return false, e
	}
	var prevBody []byte
	prevErr := tx.QueryRowContext(ctx, "SELECT body FROM sessions WHERE ref=?", refKey).Scan(&prevBody)
	if prevErr != nil && !errors.Is(prevErr, sql.ErrNoRows) {
		return false, prevErr
	}
	remoteGen := floor
	var old store.Session
	if prevErr == nil {
		if e = json.Unmarshal(prevBody, &old); e != nil {
			return false, e
		}
		if old.SourceGeneration > remoteGen {
			remoteGen = old.SourceGeneration
		}
	}
	if r.SourceGeneration < remoteGen {
		return false, &store.StaleGenerationError{CurrentGeneration: remoteGen, Owner: old.Owner, OwnerKnown: prevErr == nil}
	}
	if prevErr == nil {
		if r.CWD == "" && old.CWD != "" {
			r.CWD = old.CWD
		}
		if !r.TitleSynced && r.CustomTitle == "" {
			r.CustomTitle = old.CustomTitle
		}
		if r.Title == "" || !r.TitleSynced && old.Title != "" && old.Title != old.CWD {
			r.Title = old.Title
		}
		if r.Activity.IsZero() {
			r.Activity = old.Activity
		}

		if old.Started != nil {
			r.Started = old.Started
		}
		if old.Updated.After(r.Updated) {
			r.Updated = old.Updated
		}
	}
	r.TitleSynced = false
	b, e := json.Marshal(r)
	if e != nil {
		return false, e
	}
	if _, e = tx.ExecContext(ctx, "INSERT INTO sessions VALUES(?,?,?) ON CONFLICT(ref) DO UPDATE SET body=excluded.body", refKey, r.Machine, b); e != nil {
		return false, e
	}
	if e = register(ctx, tx, r.Machine, store.WorkspaceRef{Key: r.WorkspaceID, Name: r.Workspace}); e != nil {
		return false, e
	}
	revised := prevErr == nil && old.Owner != r.Owner
	cwdChanged := prevErr == nil && old.CWD != "" && r.CWD != "" && filepath.Clean(old.CWD) != filepath.Clean(r.CWD)
	var incomingReadyIDs map[string]bool
	var batchRelIDs map[string]bool
	var downgradedRelIDs map[string]bool
	if cwdChanged {
		cutoffGen := r.SourceGeneration
		if r.SourceGeneration == old.SourceGeneration {
			cutoffGen = r.SourceGeneration + 1
		}
		for _, ev := range events {
			for id := range store.RelativeImageAttachmentIDs(ev.Event) {
				if batchRelIDs == nil {
					batchRelIDs = map[string]bool{}
				}
				batchRelIDs[id] = true
			}
		}
		if len(events) > 0 {
			type effectiveEvent struct {
				sourceGen int64
				ev        engine.Event
				invalid   bool
			}
			effectiveByPos := map[[2]int64]effectiveEvent{}
			acceptedPos := make(map[[2]int64]bool, len(events))
			for _, ev := range events {
				pos := [2]int64{ev.Offset, int64(ev.Index)}
				cur, exists := effectiveByPos[pos]
				if !exists {
					var prevEvBody []byte
					var prevEvGen int64
					err := tx.QueryRowContext(ctx, "SELECT body, source_generation FROM events WHERE ref=? AND pos=? AND idx=?", refKey, ev.Offset, ev.Index).Scan(&prevEvBody, &prevEvGen)
					if err == nil {
						exists = true
						var existingEv engine.Event
						if json.Unmarshal(prevEvBody, &existingEv) != nil {
							cur = effectiveEvent{sourceGen: prevEvGen, invalid: true}
						} else {
							cur = effectiveEvent{sourceGen: prevEvGen, ev: existingEv}
						}
					} else if !errors.Is(err, sql.ErrNoRows) {
						return false, err
					}
				}
				var targetEv engine.Event
				acceptedIncoming := false
				if exists {
					higherGen := r.SourceGeneration > cur.sourceGen
					if cur.invalid {
						if !higherGen {
							effectiveByPos[pos] = cur
							continue
						}
						acceptedIncoming = len(ev.Event.Parts) > 0 && store.ValidEventImageParts(ev.Event, ev.Event.Parts)
						targetEv = ev.Event
					} else {
						sameContent := store.SameEventContent(cur.ev, ev.Event)
						if !higherGen && !sameContent {
							effectiveByPos[pos] = cur
							continue
						}
						if sameContent {
							merged := store.MergeEventPartsAtGen(cur.ev.Parts, ev.Event.Parts, cur.ev, true, higherGen, nil)
							acceptedIncoming = len(ev.Event.Parts) > 0 && slices.Equal(merged, ev.Event.Parts) && store.ValidEventImageParts(cur.ev, merged)
							targetEv = cur.ev
							targetEv.Parts = merged
						} else {
							acceptedIncoming = len(ev.Event.Parts) > 0 && store.ValidEventImageParts(ev.Event, ev.Event.Parts)
							targetEv = ev.Event
						}
					}
					effectiveByPos[pos] = effectiveEvent{sourceGen: r.SourceGeneration, ev: targetEv}
				} else {
					acceptedIncoming = len(ev.Event.Parts) > 0 && store.ValidEventImageParts(ev.Event, ev.Event.Parts)
					targetEv = ev.Event
					effectiveByPos[pos] = effectiveEvent{sourceGen: r.SourceGeneration, ev: targetEv}
				}
				if acceptedIncoming {
					acceptedPos[pos] = true
				}
			}
			for pos := range acceptedPos {
				targetEv := effectiveByPos[pos].ev
				if len(targetEv.Parts) == 0 || !store.ValidEventImageParts(targetEv, targetEv.Parts) {
					continue
				}
				for id := range store.ReadyRelativeImageAttachmentIDs(targetEv) {
					if incomingReadyIDs == nil {
						incomingReadyIDs = map[string]bool{}
					}
					incomingReadyIDs[id] = true
				}
			}
		}
		rows, qerr := tx.QueryContext(ctx, "SELECT id, body FROM events WHERE ref=? AND source_generation < ?", refKey, cutoffGen)
		if qerr != nil {
			return false, qerr
		}
		type pendingDowngrade struct {
			id   int64
			body []byte
		}
		var updates []pendingDowngrade
		for rows.Next() {
			var id int64
			var raw []byte
			if serr := rows.Scan(&id, &raw); serr != nil {
				rows.Close()
				return false, serr
			}
			var existingEv engine.Event
			if json.Unmarshal(raw, &existingEv) != nil || len(existingEv.Parts) == 0 {
				continue
			}
			relIDs := store.RelativeImageAttachmentIDs(existingEv)
			if len(relIDs) == 0 {
				continue
			}
			changed := false
			for idx, p := range existingEv.Parts {
				if p.Type == "image" && relIDs[p.AttachmentID] && !incomingReadyIDs[p.AttachmentID] {
					if downgradedRelIDs == nil {
						downgradedRelIDs = map[string]bool{}
					}
					downgradedRelIDs[p.AttachmentID] = true
					if p.Status != "missing" {
						existingEv.Parts[idx].Status = "missing"
						changed = true
					}
				}
			}
			if changed {
				nb, merr := json.Marshal(existingEv)
				if merr != nil {
					rows.Close()
					return false, merr
				}
				updates = append(updates, pendingDowngrade{id: id, body: nb})
			}
		}
		if rerr := rows.Err(); rerr != nil {
			rows.Close()
			return false, rerr
		}
		rows.Close()
		for _, u := range updates {
			if _, uerr := tx.ExecContext(ctx, "UPDATE events SET body=? WHERE id=?", u.body, u.id); uerr != nil {
				return false, uerr
			}
			revised = true
		}
	}
	hasReady := func(id string) bool {
		if downgradedRelIDs[id] {
			return false
		}
		if cwdChanged && batchRelIDs[id] && !incomingReadyIDs[id] {
			return false
		}
		return true
	}
	for _, ev := range events {
		nextEv := ev.Event
		var prevEvBody []byte
		var prevEvGen int64
		evErr := tx.QueryRowContext(ctx, "SELECT body, source_generation FROM events WHERE ref=? AND pos=? AND idx=?", refKey, ev.Offset, ev.Index).Scan(&prevEvBody, &prevEvGen)
		if evErr == nil {
			eventHigherGen := r.SourceGeneration > prevEvGen
			var existingEv engine.Event
			if json.Unmarshal(prevEvBody, &existingEv) == nil {
				sameContent := store.SameEventContent(existingEv, nextEv)
				if sameContent {
					merged := store.MergeEventPartsAtGen(existingEv.Parts, nextEv.Parts, existingEv, true, eventHigherGen, hasReady)
					if slices.Equal(existingEv.Parts, merged) {
						if eventHigherGen {
							if _, uerr := tx.ExecContext(ctx, "UPDATE events SET source_generation=? WHERE ref=? AND pos=? AND idx=?", r.SourceGeneration, refKey, ev.Offset, ev.Index); uerr != nil {
								return false, uerr
							}
						}
						continue
					}
					nextEv = existingEv
					nextEv.Parts = merged
					revised = true
				} else if !eventHigherGen {
					// Never overwrite existing event content within the same generation.
					continue
				} else {
					if preservable := store.PreservableImageAttachmentIDs(existingEv, nextEv); len(preservable) > 0 {
						nextEv.Parts = store.MergeEventParts(existingEv.Parts, nextEv.Parts, true, func(id string) bool {
							return preservable[id] && hasReady(id)
						})
					}
					revised = true
				}
			} else if !eventHigherGen {
				continue
			} else {
				revised = true
			}
		} else if !errors.Is(evErr, sql.ErrNoRows) {
			return false, evErr
		} else if len(nextEv.Parts) > 0 {
			revised = true
		}
		b, e = json.Marshal(nextEv)
		if e != nil {
			return false, e
		}
		if _, e = tx.ExecContext(ctx, "INSERT INTO events(ref,pos,idx,body,source_generation) VALUES(?,?,?,?,?) ON CONFLICT(ref,pos,idx) DO UPDATE SET body=excluded.body, source_generation=excluded.source_generation", refKey, ev.Offset, ev.Index, b, r.SourceGeneration); e != nil {
			return false, e
		}
	}
	if e = tx.Commit(); e != nil {
		return false, e
	}
	return revised, nil
}
func (s *Store) DeleteSession(ctx context.Context, ref store.Ref) error {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	for _, table := range []string{"events", "sessions", "session_generation_floors"} {
		if _, e = tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE ref=?", ref.String()); e != nil {
			return e
		}
	}
	return tx.Commit()
}
func (s *Store) DeleteSessionBefore(ctx context.Context, ref store.Ref, beforeGeneration int64) error {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	refKey := ref.String()
	var floor int64
	if e = tx.QueryRowContext(ctx, "SELECT min_generation FROM session_generation_floors WHERE ref=?", refKey).Scan(&floor); e != nil && !errors.Is(e, sql.ErrNoRows) {
		return e
	}
	var prevBody []byte
	prevErr := tx.QueryRowContext(ctx, "SELECT body FROM sessions WHERE ref=?", refKey).Scan(&prevBody)
	if prevErr != nil && !errors.Is(prevErr, sql.ErrNoRows) {
		return prevErr
	}
	remoteGen := floor
	var old store.Session
	if prevErr == nil {
		if e = json.Unmarshal(prevBody, &old); e != nil {
			return e
		}
		if old.SourceGeneration > remoteGen {
			remoteGen = old.SourceGeneration
		}
	}
	if beforeGeneration <= 0 {
		if remoteGen > 0 {
			return &store.StaleGenerationError{CurrentGeneration: remoteGen, Owner: old.Owner, OwnerKnown: prevErr == nil}
		}
		for _, table := range []string{"events", "sessions"} {
			if _, e = tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE ref=?", refKey); e != nil {
				return e
			}
		}
		return tx.Commit()
	}
	if beforeGeneration < floor || (prevErr == nil && old.SourceGeneration >= beforeGeneration) {
		return &store.StaleGenerationError{CurrentGeneration: remoteGen, Owner: old.Owner, OwnerKnown: prevErr == nil}
	}
	if _, e = tx.ExecContext(ctx, `INSERT INTO session_generation_floors(ref,min_generation) VALUES(?,?)
		ON CONFLICT(ref) DO UPDATE SET min_generation=MAX(session_generation_floors.min_generation,excluded.min_generation)`, refKey, beforeGeneration); e != nil {
		return e
	}
	for _, table := range []string{"events", "sessions"} {
		if _, e = tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE ref=?", refKey); e != nil {
			return e
		}
	}
	return tx.Commit()
}
func (s *Store) TakeoverSessionBefore(ctx context.Context, ref store.Ref, beforeGeneration int64, owner string) error {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	refKey := ref.String()
	var floor int64
	if e = tx.QueryRowContext(ctx, "SELECT min_generation FROM session_generation_floors WHERE ref=?", refKey).Scan(&floor); e != nil && !errors.Is(e, sql.ErrNoRows) {
		return e
	}
	var prevBody []byte
	prevErr := tx.QueryRowContext(ctx, "SELECT body FROM sessions WHERE ref=?", refKey).Scan(&prevBody)
	if prevErr != nil && !errors.Is(prevErr, sql.ErrNoRows) {
		return prevErr
	}
	remoteGen := floor
	var old store.Session
	if prevErr == nil {
		if e = json.Unmarshal(prevBody, &old); e != nil {
			return e
		}
		if old.SourceGeneration > remoteGen {
			remoteGen = old.SourceGeneration
		}
	}
	if beforeGeneration <= 0 {
		if remoteGen > 0 {
			return &store.StaleGenerationError{CurrentGeneration: remoteGen, Owner: old.Owner, OwnerKnown: prevErr == nil}
		}
		if prevErr == nil {
			old.Owner = owner
			nb, merr := json.Marshal(old)
			if merr != nil {
				return merr
			}
			if _, e = tx.ExecContext(ctx, "UPDATE sessions SET body=? WHERE ref=?", nb, refKey); e != nil {
				return e
			}
		}
		return tx.Commit()
	}
	if beforeGeneration < floor || (prevErr == nil && old.SourceGeneration >= beforeGeneration) {
		return &store.StaleGenerationError{CurrentGeneration: remoteGen, Owner: old.Owner, OwnerKnown: prevErr == nil}
	}
	if _, e = tx.ExecContext(ctx, `INSERT INTO session_generation_floors(ref,min_generation) VALUES(?,?)
		ON CONFLICT(ref) DO UPDATE SET min_generation=MAX(session_generation_floors.min_generation,excluded.min_generation)`, refKey, beforeGeneration); e != nil {
		return e
	}
	if prevErr == nil {
		old.Owner = owner
		old.SourceGeneration = beforeGeneration
		nb, merr := json.Marshal(old)
		if merr != nil {
			return merr
		}
		if _, e = tx.ExecContext(ctx, "UPDATE sessions SET body=? WHERE ref=?", nb, refKey); e != nil {
			return e
		}
	}
	return tx.Commit()
}
func (s *Store) sessionOwned(ctx context.Context, ref store.Ref) (bool, error) {
	var raw []byte
	err := s.db.QueryRowContext(ctx, "SELECT body FROM sessions WHERE ref=?", ref.String()).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var sess store.Session
	if err := json.Unmarshal(raw, &sess); err != nil {
		return false, err
	}
	return sess.Owner != "", nil
}
func decode(b []byte) (store.Session, error) {
	var r store.Session
	if e := json.Unmarshal(b, &r); e != nil {
		return r, e
	}
	r.Address = r.Ref.String()
	r.Status = store.NormalizeStatus(r.Status)
	if r.Status == "" {
		r.Status = store.CollectedStatus(r.State, r.Updated, time.Now())
	}
	if r.Status == store.StatusIncomplete && r.IncompleteReason == "" {
		r.IncompleteReason = store.CollectedReason(r.State, r.Updated, time.Now())
	}
	if !r.Activity.IsZero() {
		r.Updated, r.Activity = r.Activity, time.Time{}
	}
	if r.CustomTitle != "" {
		r.OriginalTitle, r.Title = r.Title, r.CustomTitle
	}
	return r, nil
}
func (s *Store) GetSession(ctx context.Context, ref store.Ref) (store.Session, error) {
	var b []byte
	e := s.db.QueryRowContext(ctx, "SELECT body FROM sessions WHERE ref=?", ref.String()).Scan(&b)
	if e != nil {
		return store.Session{}, e
	}
	return decode(b)
}
func (s *Store) ListSessions(ctx context.Context, m string, limit int) ([]store.Session, error) {
	rows, _, err := s.querySessions(ctx, store.SessionQuery{Machine: m, Limit: limit}, true)
	return rows, err
}
func (s *Store) QuerySessions(ctx context.Context, q store.SessionQuery) ([]store.Session, int, error) {
	return s.querySessions(ctx, q, false)
}
func (s *Store) querySessions(ctx context.Context, q store.SessionQuery, includeArchived bool) ([]store.Session, int, error) {
	rows, e := s.db.QueryContext(ctx, "SELECT body FROM sessions WHERE (?='' OR machine=?)", q.Machine, q.Machine)
	if e != nil {
		return nil, 0, e
	}
	defer rows.Close()
	out := []store.Session{}
	for rows.Next() {
		var b []byte
		if e = rows.Scan(&b); e != nil {
			return nil, 0, e
		}
		r, e := decode(b)
		if e != nil {
			return nil, 0, e
		}
		if r.Parent != "" || (!includeArchived && r.Archived != q.Archived) || q.Managed && r.ManagedID == "" || q.Active && !r.IsActive() || q.Engine != "" && r.Engine != q.Engine || q.Workspace != "" && r.Workspace != q.Workspace || q.WorkspaceID != "" && r.WorkspaceID != q.WorkspaceID || !store.UnderDir(r.CWD, q.CWD) {
			continue
		}
		if len(q.Machines) != 0 && !slices.Contains(q.Machines, r.Machine) || !q.MatchesMetadata(r) {
			continue
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b store.Session) int {
		if cmp := b.Updated.Compare(a.Updated); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.Address, b.Address)
	})
	total := len(out)
	out = slices.DeleteFunc(out, func(row store.Session) bool { return !q.After.Includes(row) })
	if q.Limit > 0 && q.Limit < len(out) {
		out = out[:q.Limit]
	}
	return out, total, rows.Err()
}
func (s *Store) ReadEvents(ctx context.Context, ref store.Ref, after int64, tail int) ([]engine.Event, int64, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, after, err
	}
	defer tx.Rollback()
	records, err := indexTranscript(ctx, tx, ref)
	if err != nil {
		return nil, after, err
	}
	events, next := store.TranscriptRecordsAfter(records, after, tail)
	return events, next, loadTranscriptEvents(ctx, tx, records, events)
}

func (s *Store) EventCursorExists(ctx context.Context, ref store.Ref, cursor int64) (bool, error) {
	owned, err := s.sessionOwned(ctx, ref)
	if err != nil || owned {
		return false, err
	}
	var exists bool
	err = s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM events WHERE ref=? AND id=?)", ref.String(), cursor).Scan(&exists)
	return exists, err
}

func (s *Store) ReadEventWindow(ctx context.Context, ref store.Ref, before int64, tail int) (store.Transcript, error) {
	return s.readWindow(ctx, ref, before, tail, store.TranscriptRecordWindow)
}

func (s *Store) ReadTurnWindow(ctx context.Context, ref store.Ref, before int64, tail int) (store.Transcript, error) {
	return s.readWindow(ctx, ref, before, tail, store.TranscriptTurnWindow)
}

func (s *Store) readWindow(ctx context.Context, ref store.Ref, before int64, tail int, window func([]store.TranscriptRecord, int64, int) (store.Transcript, error)) (store.Transcript, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return store.Transcript{}, err
	}
	defer tx.Rollback()
	records, err := indexTranscript(ctx, tx, ref)
	if err != nil {
		return store.Transcript{}, err
	}
	page, err := window(records, before, tail)
	if err != nil {
		return page, err
	}
	return page, loadTranscriptEvents(ctx, tx, records, page.Events)
}

// Read only grouping metadata for the session, then decode message payloads
// for the requested page. Long tool outputs outside the page stay on disk.
func indexTranscript(ctx context.Context, tx *sql.Tx, ref store.Ref) ([]store.TranscriptRecord, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,pos,idx,
		coalesce(body->>'$.ts',''),coalesce(body->>'$.type',''),coalesce(body->>'$.turn_id',''),
		CASE WHEN body->>'$.type'='user' AND
			(trim(coalesce(body->>'$.text',''),char(9,10,13,32))<>'' OR json_array_length(body->'$.parts')>0)
			THEN 'user' ELSE '' END
		FROM events WHERE ref=? AND NOT EXISTS (SELECT 1 FROM sessions WHERE ref=? AND coalesce(body->>'$.owner','')<>'')`, ref.String(), ref.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []store.TranscriptRecord
	for rows.Next() {
		var record store.TranscriptRecord
		var at string
		e := &record.Event
		if err = rows.Scan(&record.Cursor, &record.Offset, &record.Index, &at, &e.Type, &e.TurnID, &e.Text); err != nil {
			return nil, err
		}
		e.Time, _ = time.Parse(time.RFC3339Nano, at)
		records = append(records, record)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	store.IndexTranscriptRecords(ref, records)
	return records, nil
}

func loadTranscriptEvents(ctx context.Context, tx *sql.Tx, records []store.TranscriptRecord, page []engine.Event) error {
	if len(page) == 0 {
		return nil
	}
	ids := make([]int64, len(page))
	for i, event := range page {
		ids[i] = records[event.Position-1].Cursor
	}
	encoded, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT page.key,e.body
		FROM json_each(?) page CROSS JOIN events e ON e.id=page.value`, string(encoded))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var i int
		var body []byte
		if err = rows.Scan(&i, &body); err != nil {
			return err
		}
		var event engine.Event
		if err = json.Unmarshal(body, &event); err != nil {
			return err
		}
		meta := page[i]
		event.MessageID, event.TurnID, event.Position = meta.MessageID, meta.TurnID, meta.Position
		event.TurnOrder, event.TurnStarted = meta.TurnOrder, meta.TurnStarted
		page[i] = event
	}
	return rows.Err()
}

func (s *Store) WorkspaceGroups(ctx context.Context) ([]store.WorkspaceGroup, error) {
	rows, e := s.db.QueryContext(ctx, `SELECT g.id,g.name,g.repo,m.machine,m.key,m.name,m.path,m.paths,m.mapped
		FROM groups g LEFT JOIN (
			SELECT m.*,coalesce(o.gid,m.gid) AS effective_gid,o.gid IS NOT NULL AS mapped
			FROM members m LEFT JOIN workspace_mappings o USING(machine,key)
		) m ON m.effective_gid=g.id ORDER BY g.id,m.machine,m.key`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []store.WorkspaceGroup{}
	for rows.Next() {
		var g store.WorkspaceGroup
		var machine, key, name, path, pathsJSON sql.NullString
		var mapped sql.NullBool
		if e = rows.Scan(&g.ID, &g.Name, &g.Repo, &machine, &key, &name, &path, &pathsJSON, &mapped); e != nil {
			return nil, e
		}
		if len(out) == 0 || out[len(out)-1].ID != g.ID {
			g.Members = []store.WorkspaceRef{}
			out = append(out, g)
		}
		if machine.Valid {
			member := store.WorkspaceRef{Machine: machine.String, Key: key.String, Name: name.String, Path: path.String, Mapped: mapped.Bool}
			_ = json.Unmarshal([]byte(pathsJSON.String), &member.Paths)
			last := &out[len(out)-1]
			last.Members = append(last.Members, member)
		}
	}
	return out, rows.Err()
}
func (s *Store) MergeWorkspaces(ctx context.Context, ids []string, name string) (store.WorkspaceGroup, error) {
	var empty store.WorkspaceGroup
	unique := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "" && !slices.Contains(unique, id) {
			unique = append(unique, id)
		}
	}
	ids = unique
	// One ID with a name is not a merge but the "new multi-machine workspace"
	// action: it names the group other machines will join.
	if len(ids) == 0 || (len(ids) == 1 && strings.TrimSpace(name) == "") {
		return empty, errors.New("select two or more workspaces, or a name")
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return empty, e
	}
	defer tx.Rollback()
	repo := ""
	for i, id := range ids {
		var got string
		if e = tx.QueryRowContext(ctx, "SELECT repo FROM groups WHERE id=?", id).Scan(&got); e != nil {
			return empty, e
		}
		if i == 0 {
			repo = got
		}
		if got != repo {
			return empty, errors.New("workspaces must share a git address")
		}
	}
	if len(ids) > 1 {
		encoded, _ := json.Marshal(ids)
		var mapped bool
		e = tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM workspace_mappings o JOIN members m USING(machine,key)
			WHERE o.gid IN (SELECT value FROM json_each(?)) OR m.gid IN (SELECT value FROM json_each(?))
		)`, string(encoded), string(encoded)).Scan(&mapped)
		if e != nil {
			return empty, e
		}
		if mapped {
			return empty, errors.New("remove explicit workspace mappings before merging these groups")
		}
	}
	for _, id := range ids[1:] {
		if _, e = tx.ExecContext(ctx, "UPDATE members SET gid=? WHERE gid=?", ids[0], id); e != nil {
			return empty, e
		}
		if _, e = tx.ExecContext(ctx, "DELETE FROM groups WHERE id=?", id); e != nil {
			return empty, e
		}
	}
	if name != "" {
		if _, e = tx.ExecContext(ctx, "UPDATE groups SET name=? WHERE id=?", name, ids[0]); e != nil {
			return empty, e
		}
	}
	if e = tx.Commit(); e != nil {
		return empty, e
	}
	gs, e := s.WorkspaceGroups(ctx)
	if e != nil {
		return empty, e
	}
	for _, g := range gs {
		if g.ID == ids[0] {
			return g, nil
		}
	}
	return empty, fmt.Errorf("unknown workspace %s", ids[0])
}
func (s *Store) Enqueue(ctx context.Context, m string, p any) (int64, error) {
	b, e := json.Marshal(p)
	if e != nil {
		return 0, e
	}
	if command, ok := p.(store.Command); ok && command.RequestKey != "" {
		return s.enqueueOnce(ctx, m, command.RequestKey, b)
	}
	res, e := s.db.ExecContext(ctx, insertCommand, m, b, time.Now().Unix())
	if e != nil {
		return 0, e
	}
	return res.LastInsertId()
}

const insertCommand = "INSERT INTO commands(machine,body,created) VALUES(?,?,?)"

func (s *Store) enqueueOnce(ctx context.Context, machine, key string, payload []byte) (int64, error) {
	// The coordinator opens SQLite with immediate transactions, serializing a
	// lookup and insert against retries from any other client.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var id int64
	var stored []byte
	err = tx.QueryRowContext(ctx, `SELECT id, body FROM commands
		WHERE machine=? AND json_extract(body,'$.request_key')=? AND json_extract(body,'$.request_key')<>''
		ORDER BY id LIMIT 1`, machine, key).Scan(&id, &stored)
	switch {
	case err == nil && bytes.Equal(stored, payload):
		return id, nil
	case err == nil:
		return 0, store.ErrRequestConflict
	case !errors.Is(err, sql.ErrNoRows):
		return 0, err
	}
	result, err := tx.ExecContext(ctx, insertCommand, machine, payload, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	id, err = result.LastInsertId()
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

func (s *Store) Claim(ctx context.Context, m string) (int64, []byte, error) {
	var id int64
	var b []byte
	e := s.db.QueryRowContext(ctx, "UPDATE commands SET claimed=1 WHERE id=(SELECT id FROM commands WHERE machine=? AND claimed=0 AND created>? ORDER BY id LIMIT 1) RETURNING id,body", m, time.Now().Add(-5*time.Minute).Unix()).Scan(&id, &b)
	if errors.Is(e, sql.ErrNoRows) {
		return 0, nil, nil
	}
	return id, b, e
}
func (s *Store) Finish(ctx context.Context, id int64, out, failure string) error {
	return s.FinishForMachine(ctx, "", id, out, failure)
}

func (s *Store) FinishForMachine(ctx context.Context, machine string, id int64, out, failure string) error {
	result, e := s.db.ExecContext(ctx, "UPDATE commands SET done=1,output=?,failure=? WHERE id=? AND (?='' OR (machine=? AND claimed=1 AND done=0))", out, failure, id, machine, machine)
	if e != nil {
		return e
	}
	n, e := result.RowsAffected()
	if e == nil && n != 1 {
		if machine != "" {
			return turnresult.ErrNotFound
		}
		return sql.ErrNoRows
	}
	return e
}
func (s *Store) ForgetTurnResult(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM commands WHERE id=? AND json_extract(body,'$.kind') IN ('turn_result','browse_dirs')`, id)
	return err
}

func (s *Store) Result(ctx context.Context, id int64) (string, string, bool, error) {
	var out, fail string
	var done bool
	e := s.db.QueryRowContext(ctx, "SELECT output,failure,done FROM commands WHERE id=?", id).Scan(&out, &fail, &done)
	return out, fail, done, e
}

func (s *Store) SearchSessions(ctx context.Context, opts store.SearchOptions) ([]store.Session, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT body FROM sessions s
		WHERE (?1='' OR s.machine=?1) AND (?2='' OR json_extract(s.body,'$.engine')=?2)
		AND (instr(lower(json_extract(s.body,'$.title')),lower(?3))>0 OR EXISTS (
			SELECT 1 FROM events e WHERE e.ref=s.ref AND (
				instr(lower(json_extract(e.body,'$.text')),lower(?3))>0 OR
				instr(lower(json_extract(e.body,'$.output')),lower(?3))>0)))`, opts.Machine, opts.Engine, opts.Query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var matches []store.Session
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		row, err := decode(raw)
		if err != nil {
			return nil, err
		}
		if row.Owner != "" && !strings.Contains(strings.ToLower(row.Title), strings.ToLower(opts.Query)) {
			continue
		}
		if store.UnderDir(row.CWD, opts.CWD) {
			matches = append(matches, row)
		}
	}
	slices.SortFunc(matches, func(a, b store.Session) int { return b.Updated.Compare(a.Updated) })
	if opts.Limit > 0 && len(matches) > opts.Limit {
		matches = matches[:opts.Limit]
	}
	return matches, rows.Err()
}
