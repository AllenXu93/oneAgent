package local

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"

	"github.com/AllenXu93/oneAgent/store"
)

const workerArchiveSchema = `
CREATE TABLE IF NOT EXISTS worker_archive (
	run TEXT NOT NULL,
	start INTEGER NOT NULL,
	end INTEGER NOT NULL,
	body BLOB NOT NULL,
	PRIMARY KEY (run, start)
) WITHOUT ROWID;
`

// ArchiveWorkerPrefix checks that every event is in the unified transcript
// before saving its original bytes for readers holding legacy byte cursors.
func (s *Store) ArchiveWorkerPrefix(ctx context.Context, conversation, run string, ref store.Ref, nativeTip, start int64, body []byte, ends []int64) error {
	var compressed bytes.Buffer
	zip := gzip.NewWriter(&compressed)
	if _, err := zip.Write(body); err != nil {
		return err
	}
	if err := zip.Close(); err != nil {
		return err
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	// The archive must survive power loss before the file is replaced.
	if _, err = conn.ExecContext(ctx, "PRAGMA synchronous=FULL"); err != nil {
		return err
	}
	defer conn.ExecContext(context.Background(), "PRAGMA synchronous=NORMAL")
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var tip int64
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM events
		WHERE engine = ? AND native_id = ?`, ref.Engine, ref.NativeID).Scan(&tip); err != nil {
		return err
	}
	if tip != nativeTip {
		return ErrConversationChanged
	}
	stmt, err := tx.PrepareContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM conversation_sources s JOIN conversation_events e
		ON e.conversation = s.conversation AND e.identity = s.identity
		WHERE s.conversation = ? AND s.source = ? AND e.event <> ''
	)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, end := range ends {
		var present bool
		if err = stmt.QueryRowContext(ctx, conversation, fmt.Sprintf("w/%s/%d", run, end)).Scan(&present); err != nil {
			return err
		}
		if !present {
			return errors.New("worker event has not been committed to the conversation")
		}
	}
	// Rows starting here were written by an attempt that did not replace
	// the log. Existing readers can only reference ranges before start.
	if _, err = tx.ExecContext(ctx, "DELETE FROM worker_archive WHERE run = ? AND start >= ?", run, start); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO worker_archive (run, start, end, body) VALUES (?, ?, ?, ?)",
		run, start, start+int64(len(body)), compressed.Bytes()); err != nil {
		return err
	}
	return tx.Commit()
}

// ReadWorkerPrefix restores the byte range of a reclaimed log. Opening the
// archive read-only avoids schema writes in a worker or a legacy reader.
func ReadWorkerPrefix(root, run string, after, until int64) ([]byte, error) {
	path := (&url.URL{Path: filepath.Join(root, FileName)}).EscapedPath()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(10000)")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.Query(`SELECT start, end, body FROM worker_archive
		WHERE run = ? AND end > ? AND start < ? ORDER BY start`, run, after, until)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out bytes.Buffer
	for rows.Next() {
		var start, end int64
		var compressed []byte
		if err = rows.Scan(&start, &end, &compressed); err != nil {
			return nil, err
		}
		if start > after || end <= after {
			return nil, fmt.Errorf("worker archive has a gap at byte %d", after)
		}
		zip, err := gzip.NewReader(bytes.NewReader(compressed))
		if err != nil {
			return nil, err
		}
		data, readErr := io.ReadAll(zip)
		zip.Close()
		if readErr != nil {
			return nil, readErr
		}
		if int64(len(data)) != end-start {
			return nil, errors.New("worker archive chunk has the wrong length")
		}
		stop := min(end, until)
		out.Write(data[after-start : stop-start])
		after = stop
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if after != until {
		return nil, fmt.Errorf("worker archive has a gap at byte %d", after)
	}
	return out.Bytes(), nil
}
