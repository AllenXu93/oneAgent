package local

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

const completionSchema = `
CREATE TABLE IF NOT EXISTS turn_completions (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	source TEXT NOT NULL, session TEXT NOT NULL, turn_id TEXT NOT NULL,
	status TEXT NOT NULL, title TEXT NOT NULL, machine TEXT NOT NULL, finished INTEGER NOT NULL,
	upload_ref TEXT NOT NULL DEFAULT '', uploaded INTEGER NOT NULL DEFAULT 0, UNIQUE(source, session, turn_id)
);
CREATE INDEX IF NOT EXISTS completion_refs ON turn_completions(upload_ref) WHERE upload_ref<>'';
CREATE INDEX IF NOT EXISTS completions_pending ON turn_completions(seq) WHERE upload_ref<>'' AND uploaded=0;
CREATE TABLE IF NOT EXISTS completion_event_links (
	seq INTEGER PRIMARY KEY, conversation TEXT NOT NULL, turn_id TEXT NOT NULL, turn INTEGER NOT NULL, sent INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS completion_links_pending ON completion_event_links(seq) WHERE sent=0;
CREATE INDEX IF NOT EXISTS completion_links_turn ON completion_event_links(conversation, turn_id) WHERE sent=0;
CREATE INDEX IF NOT EXISTS completion_links_conversation ON completion_event_links(conversation);
CREATE TRIGGER IF NOT EXISTS removed_completion_link AFTER DELETE ON events BEGIN
	DELETE FROM completion_event_links WHERE seq=OLD.seq;
END;
CREATE TABLE IF NOT EXISTS completion_cursors (source TEXT PRIMARY KEY, cursor INTEGER NOT NULL);
`

const insertCompletion = `INSERT INTO turn_completions
(source,session,turn_id,status,title,machine,finished,upload_ref) VALUES(?,?,?,?,?,?,?,?)
ON CONFLICT(source,session,turn_id) DO NOTHING`

func (s *Store) SaveCompletion(ctx context.Context, event store.TurnCompletion, uploadRef string) error {
	_, err := s.db.ExecContext(ctx, insertCompletion, "", event.Session, event.TurnID, event.Status, event.Title, event.Machine, event.FinishedAt.UnixNano(), uploadRef)
	return err
}

func (s *Store) CompletionCursor(ctx context.Context, source string) (int64, error) {
	var cursor int64
	err := s.readDB.QueryRowContext(ctx, "SELECT cursor FROM completion_cursors WHERE source=?", source).Scan(&cursor)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return cursor, err
}

// A checkpoint commits with the imported rows. The source identifies the
// gateway and credential so switching servers cannot reveal another feed.
func (s *Store) ImportCompletions(ctx context.Context, source string, page store.TurnCompletionPage) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, e := range page.Items {
		if _, err = tx.ExecContext(ctx, insertCompletion, source, e.Session, e.TurnID, e.Status, e.Title, e.Machine, e.FinishedAt.UnixNano(), ""); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO completion_cursors VALUES(?,?) ON CONFLICT(source) DO UPDATE SET cursor=MAX(cursor,excluded.cursor)`, source, page.Next); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) TurnCompletions(ctx context.Context, after int64, limit int, source string) (store.TurnCompletionPage, error) {
	return s.completionPage(ctx, after, limit, source, false)
}

// AssistantCompletions uses the same cursor as desktop notifications, but
// exposes the immutable upload reference instead of a window-specific key.
func (s *Store) AssistantCompletions(ctx context.Context, after int64, limit int, source string) (store.TurnCompletionPage, error) {
	return s.completionPage(ctx, after, limit, source, true)
}

func (s *Store) completionPage(ctx context.Context, after int64, limit int, source string, canonical bool) (store.TurnCompletionPage, error) {
	page := store.TurnCompletionPage{Items: []store.TurnCompletion{}, Next: after}
	limit, err := store.CompletionLimit(after, limit)
	if err != nil {
		return page, err
	}
	// 0 requests a baseline. 1 represents an initialized, empty journal.
	if after == 0 {
		err = s.readDB.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),0)+1 FROM turn_completions WHERE source IN ('',?)`, source).Scan(&page.Next)
		return page, err
	}
	ref := "session"
	filter := ""
	if canonical {
		ref = "CASE WHEN source='' THEN upload_ref WHEN substr(session,1,2)='r:' THEN substr(session,3) ELSE session END"
		filter = " AND (source<>'' OR upload_ref<>'')"
	}
	rows, err := s.readDB.QueryContext(ctx, `SELECT seq+1,`+ref+`,turn_id,status,title,machine,finished FROM turn_completions WHERE seq>? AND source IN ('',?)`+filter+` ORDER BY seq LIMIT ?`, after-1, source, limit)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var e store.TurnCompletion
		var ns int64
		if err = rows.Scan(&e.ID, &e.Session, &e.TurnID, &e.Status, &e.Title, &e.Machine, &ns); err != nil {
			return page, err
		}
		e.FinishedAt = time.Unix(0, ns).UTC()
		page.Items = append(page.Items, e)
		page.Next = e.ID
	}
	return page, rows.Err()
}

// UploadCompletions acknowledges only after the sink accepts. A lost response
// retries the same session/turn key at the sink. upload_ref is the immutable
// Gateway session reference and is still needed to link late native history.
// Only uploaded changes on acknowledgement.
func (s *Store) UploadCompletions(ctx context.Context, sink store.CompletionSink) error {
	for {
		var e store.TurnCompletion
		var seq, ns int64
		err := s.readDB.QueryRowContext(ctx, `SELECT seq,upload_ref,turn_id,status,title,machine,finished FROM turn_completions WHERE uploaded=0 AND upload_ref<>'' ORDER BY seq LIMIT 1`).Scan(&seq, &e.Session, &e.TurnID, &e.Status, &e.Title, &e.Machine, &ns)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		e.FinishedAt = time.Unix(0, ns).UTC()
		if err = sink.WriteCompletion(ctx, e); err != nil {
			return err
		}
		if _, err = s.db.ExecContext(ctx, "UPDATE turn_completions SET uploaded=1 WHERE seq=?", seq); err != nil {
			return err
		}
	}
}

func (s *Store) HasCompletionSession(ctx context.Context, source, session string) bool {
	var exists bool
	err := s.readDB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM turn_completions WHERE source=? AND session=?)", source, session).Scan(&exists)
	return err == nil && exists
}

// The native and worker observations may reconcile before or after either
// the event upload or the completion. Join their durable records at delivery.
func (s *Store) UploadCompletionLinks(ctx context.Context, sink store.CompletionLinkSink) error {
	type ackLink struct {
		seq          int64
		conversation string
		turnID       string
		turn         int
	}
	for {
		var acks []ackLink
		var batch store.CompletionLinks
		// Each completion owns the links of its own turn. Starting from the
		// uploaded completions (usually none or a handful) keeps an unlinked
		// backlog from turning every upload tick into a full scan of the table.
		rows, err := s.readDB.QueryContext(ctx, `SELECT c.machine,e.seq,l.conversation,e.engine,e.native_id,e.file_offset,e.idx,l.turn_id,l.turn
			FROM turn_completions c
			JOIN completion_event_links l ON l.conversation=c.session AND l.turn_id=c.turn_id AND l.sent=0
			JOIN events e ON e.seq=l.seq
			JOIN sessions s ON s.engine=e.engine AND s.native_id=e.native_id
			WHERE c.source='' AND c.uploaded=1
			AND s.uploaded_seq>=l.seq AND s.excluded=0 AND s.owner='' AND s.cwd<>''
			AND c.upload_ref=c.machine||':'||e.engine||':'||e.native_id
			ORDER BY l.seq LIMIT 200`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var ref store.Ref
			var seq int64
			var conv string
			var link store.CompletionLink
			if err = rows.Scan(&ref.Machine, &seq, &conv, &ref.Engine, &ref.NativeID, &link.Offset, &link.Index, &link.TurnID, &link.Turn); err != nil {
				rows.Close()
				return err
			}
			if len(acks) > 0 && batch.Ref != ref {
				break
			}
			batch.Ref = ref
			batch.Items = append(batch.Items, link)
			acks = append(acks, ackLink{seq: seq, conversation: conv, turnID: link.TurnID, turn: link.Turn})
		}
		err = rows.Err()
		rows.Close()
		if err != nil || len(acks) == 0 {
			return err
		}
		if err = sink.LinkCompletionEvents(ctx, batch); err != nil {
			return err
		}
		if err = s.tx(ctx, func(tx *sql.Tx) error {
			for _, a := range acks {
				if _, err := tx.ExecContext(ctx, `UPDATE completion_event_links SET sent=1
					WHERE seq=? AND conversation=? AND turn_id=? AND turn=?`,
					a.seq, a.conversation, a.turnID, a.turn); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
}

func (s *Store) HasCompletionRef(ctx context.Context, engine, native string) bool {
	ref := store.Ref{Machine: s.machine, Engine: engine, NativeID: native}
	var exists bool
	err := s.readDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM turn_completions WHERE upload_ref<>'' AND upload_ref=?)`, ref.String()).Scan(&exists)
	return err == nil && exists
}
