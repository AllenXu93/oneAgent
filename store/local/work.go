package local

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

const WorkFileName = "work.db"
const workSchemaVersion = 3

const workSchema = `
CREATE TABLE work_source (id TEXT PRIMARY KEY);
CREATE TABLE work_items (
  source_id TEXT NOT NULL,
  conversation_id TEXT NOT NULL,
  goal TEXT NOT NULL,
  scope TEXT NOT NULL,
  item_id TEXT NOT NULL,
  PRIMARY KEY (source_id, conversation_id, goal, scope)
) WITHOUT ROWID;
CREATE TABLE work_reports (
  receipt TEXT PRIMARY KEY,
  request_id TEXT NOT NULL UNIQUE,
  request_digest TEXT NOT NULL,
  report_digest TEXT NOT NULL,
  payload BLOB NOT NULL,
  goal TEXT NOT NULL,
  locators TEXT NOT NULL,
  state TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  engine TEXT NOT NULL,
  native_id TEXT NOT NULL,
  managed_id TEXT NOT NULL,
  supplement INTEGER NOT NULL,
  source_id TEXT NOT NULL DEFAULT '',
  conversation_id TEXT NOT NULL DEFAULT '',
  turn_id TEXT NOT NULL DEFAULT '',
  call_id TEXT NOT NULL DEFAULT '',
  matched_engine TEXT NOT NULL DEFAULT '',
  matched_native_id TEXT NOT NULL DEFAULT '',
  matched_managed_id TEXT NOT NULL DEFAULT '',
  observed_at INTEGER NOT NULL DEFAULT 0,
  item_id TEXT NOT NULL DEFAULT ''
);
CREATE INDEX work_reports_pending ON work_reports (state, created_at);
CREATE INDEX work_reports_turn ON work_reports (source_id, conversation_id, turn_id);
CREATE INDEX work_reports_goal ON work_reports (source_id, goal, conversation_id, state);
`

type WorkStore struct {
	db            *sql.DB
	sourceID      string
	schemaVersion int
}

var _ store.WorkRepository = (*WorkStore)(nil)

func OpenWork(dir string) (*WorkStore, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path, err := filepath.Abs(filepath.Join(dir, WorkFileName))
	if err != nil {
		return nil, err
	}
	if err := prepareWorkFile(path); err != nil {
		return nil, err
	}
	dsn := (&url.URL{Scheme: "file", Path: path, RawQuery: url.Values{
		"_pragma": {"busy_timeout(5000)", "secure_delete(ON)"},
		"_txlock": {"immediate"},
	}.Encode()}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(2)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sourceID, err := initWork(ctx, db)
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open work store: %w", err)
	}
	return &WorkStore{db: db, sourceID: sourceID, schemaVersion: workSchemaVersion}, nil
}

func prepareWorkFile(path string) error {
	info, err := os.Lstat(path)
	if err == nil && !info.Mode().IsRegular() {
		return errors.New("work store path must be a regular file")
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	return errors.Join(file.Chmod(0o600), file.Close())
}

func initWork(ctx context.Context, db *sql.DB) (string, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return "", err
	}
	switch version {
	case 0:
		if _, err := tx.ExecContext(ctx, workSchema); err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO work_source VALUES (?)`, rand.Text()); err != nil {
			return "", err
		}
		fallthrough
	case 1:
		if _, err := tx.ExecContext(ctx, `CREATE TABLE work_files (path TEXT PRIMARY KEY, item BLOB NOT NULL) WITHOUT ROWID`); err != nil {
			return "", err
		}
		fallthrough
	case 2:
		if _, err := tx.ExecContext(ctx, `CREATE TABLE work_attachments (
			item_id TEXT NOT NULL, path TEXT NOT NULL, kind TEXT NOT NULL CHECK (kind IN ('output','reference')),
			PRIMARY KEY (item_id, path)
		) WITHOUT ROWID`); err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, workSchemaVersion)); err != nil {
			return "", err
		}
	case workSchemaVersion:
	default:
		return "", fmt.Errorf("unsupported work database schema version %d", version)
	}
	var sourceID string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM work_source`).Scan(&sourceID); err != nil {
		return "", err
	}
	return sourceID, tx.Commit()
}

func (w *WorkStore) Close() error { return w.db.Close() }

func (w *WorkStore) SourceID() string { return w.sourceID }

func (w *WorkStore) Transact(ctx context.Context, apply func(store.WorkTx) error) error {
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := apply(workTx{tx}); err != nil {
		return err
	}
	return tx.Commit()
}

const workColumns = `receipt, request_id, request_digest, report_digest, payload, locators, state, created_at,
engine, native_id, managed_id, supplement, source_id, conversation_id, turn_id, call_id, matched_engine,
matched_native_id, matched_managed_id, observed_at, item_id`

type workPayload struct {
	store.WorkReport
	LocalOutputs map[string]string `json:"local_outputs"`
}

func scanWorkRecord(row interface{ Scan(...any) error }) (store.WorkRecord, error) {
	var r store.WorkRecord
	var payload, locators []byte
	var created, observed int64
	err := row.Scan(&r.Receipt, &r.RequestID, &r.RequestDigest, &r.ReportDigest, &payload, &locators,
		&r.State, &created, &r.Engine, &r.NativeID, &r.ManagedID, &r.Supplement, &r.Match.SourceID,
		&r.Match.ConversationID, &r.Match.TurnID, &r.Match.CallID, &r.Match.Engine, &r.Match.NativeID,
		&r.Match.ManagedID, &observed, &r.ItemID)
	if errors.Is(err, sql.ErrNoRows) {
		return r, store.ErrWorkNotFound
	}
	if err != nil {
		return r, err
	}
	var decoded workPayload
	if err := json.Unmarshal(payload, &decoded); err != nil {
		return r, errors.New("invalid stored work report")
	}
	r.Report, r.LocalOutputs = decoded.WorkReport, decoded.LocalOutputs
	if err := json.Unmarshal(locators, &r.Locators); err != nil {
		return r, errors.New("invalid stored work locators")
	}
	r.CreatedAt = time.Unix(0, created).UTC()
	if observed != 0 {
		r.Match.ObservedAt = time.Unix(0, observed).UTC()
	}
	r.Match.Receipt = r.Receipt
	return r, nil
}

func readWorkRecords(rows *sql.Rows, err error) ([]store.WorkRecord, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var reports []store.WorkRecord
	for rows.Next() {
		record, err := scanWorkRecord(rows)
		if err != nil {
			return nil, err
		}
		reports = append(reports, record)
	}
	return reports, rows.Err()
}

func (w *WorkStore) PendingWork(ctx context.Context, since time.Time) ([]store.WorkPending, error) {
	rows, err := w.db.QueryContext(ctx, `SELECT `+workColumns+` FROM work_reports WHERE state = ? AND created_at >= ? ORDER BY created_at`, store.WorkReceived, since.UnixNano())
	records, err := readWorkRecords(rows, err)
	if err != nil {
		return nil, err
	}
	pending := make([]store.WorkPending, 0, len(records))
	for _, r := range records {
		pending = append(pending, r.WorkPending)
	}
	return pending, nil
}

func (w *WorkStore) LinkedWork(ctx context.Context) ([]store.WorkRecord, error) {
	return readWorkRecords(w.db.QueryContext(ctx, `SELECT `+workColumns+` FROM work_reports WHERE state = ? AND item_id <> ''`, store.WorkMatched))
}

func (w *WorkStore) PutWorkFile(ctx context.Context, item store.WorkItem) error {
	_, err := w.putWorkFile(ctx, item, true)
	return err
}

func (w *WorkStore) EnsureWorkFile(ctx context.Context, item store.WorkItem) (store.WorkItem, error) {
	return w.putWorkFile(ctx, item, false)
}

func (w *WorkStore) putWorkFile(ctx context.Context, item store.WorkItem, update bool) (store.WorkItem, error) {
	if len(item.Outputs) == 0 || item.Origin != "file" {
		return store.WorkItem{}, store.ErrWorkConflict
	}
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return store.WorkItem{}, err
	}
	defer tx.Rollback()
	path := item.Outputs[0]
	if update {
		var prior []byte
		err := tx.QueryRowContext(ctx, `SELECT item FROM work_files WHERE path=?`, path).Scan(&prior)
		switch {
		case err == nil:
			var previous store.WorkItem
			if err := json.Unmarshal(prior, &previous); err != nil {
				return store.WorkItem{}, err
			}
			for _, original := range previous.OriginalOutputs {
				if !slices.Contains(item.OriginalOutputs, original) {
					item.OriginalOutputs = append(item.OriginalOutputs, original)
				}
			}
		case !errors.Is(err, sql.ErrNoRows):
			return store.WorkItem{}, err
		}
	}
	payload, err := json.Marshal(item)
	if err != nil {
		return store.WorkItem{}, err
	}
	query := `INSERT INTO work_files(path,item) VALUES(?,?) ON CONFLICT(path) DO NOTHING`
	if update {
		query = `INSERT INTO work_files(path,item) VALUES(?,?) ON CONFLICT(path) DO UPDATE SET item=excluded.item WHERE work_files.item <> excluded.item`
	}
	if _, err := tx.ExecContext(ctx, query, path, payload); err != nil {
		return store.WorkItem{}, err
	}
	if !update {
		var saved []byte
		if err := tx.QueryRowContext(ctx, `SELECT item FROM work_files WHERE path=?`, path).Scan(&saved); err != nil {
			return store.WorkItem{}, err
		}
		item = store.WorkItem{}
		if err := json.Unmarshal(saved, &item); err != nil {
			return store.WorkItem{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return store.WorkItem{}, err
	}
	return item, nil
}

func (w *WorkStore) WorkFiles(ctx context.Context) ([]store.WorkItem, error) {
	if w.schemaVersion == 1 {
		return nil, nil
	}
	rows, err := w.db.QueryContext(ctx, `SELECT item FROM work_files`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]store.WorkItem, 0)
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var item store.WorkItem
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
