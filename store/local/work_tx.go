package local

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

type workTx struct{ *sql.Tx }

func (t workTx) ByRequest(ctx context.Context, requestID string) (store.WorkRecord, error) {
	return scanWorkRecord(t.QueryRowContext(ctx, `SELECT `+workColumns+` FROM work_reports WHERE request_id = ?`, requestID))
}

func (t workTx) ByReceipt(ctx context.Context, receipt string) (store.WorkRecord, error) {
	return scanWorkRecord(t.QueryRowContext(ctx, `SELECT `+workColumns+` FROM work_reports WHERE receipt = ?`, receipt))
}

func (t workTx) Insert(ctx context.Context, r store.WorkRecord) error {
	outputs := r.LocalOutputs
	if outputs == nil {
		outputs = map[string]string{}
	}
	payload, err := json.Marshal(workPayload{r.Report, outputs})
	if err != nil {
		return err
	}
	locators, err := json.Marshal(r.Locators)
	if err != nil {
		return err
	}
	_, err = t.ExecContext(ctx, `INSERT INTO work_reports
		(receipt, request_id, request_digest, report_digest, payload, goal, locators, state, created_at, engine, native_id, managed_id, supplement)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.Receipt, r.RequestID, r.RequestDigest, r.ReportDigest, payload, r.Report.Goal, string(locators), r.State,
		r.CreatedAt.UnixNano(), r.Engine, r.NativeID, r.ManagedID, r.Supplement)
	return err
}

func (t workTx) Update(ctx context.Context, r store.WorkRecord) error {
	_, err := t.ExecContext(ctx, `UPDATE work_reports SET state = ?, source_id = ?, conversation_id = ?, turn_id = ?,
		call_id = ?, matched_engine = ?, matched_native_id = ?, matched_managed_id = ?, observed_at = ?, item_id = ? WHERE receipt = ?`,
		r.State, r.Match.SourceID, r.Match.ConversationID, r.Match.TurnID, r.Match.CallID, r.Match.Engine,
		r.Match.NativeID, r.Match.ManagedID, r.Match.ObservedAt.UnixNano(), r.ItemID, r.Receipt)
	return err
}

func (t workTx) TurnReports(ctx context.Context, m store.WorkMatch) ([]store.WorkRecord, error) {
	return readWorkRecords(t.QueryContext(ctx, `SELECT `+workColumns+` FROM work_reports WHERE source_id = ? AND conversation_id = ? AND turn_id = ?`,
		m.SourceID, m.ConversationID, m.TurnID))
}

func (t workTx) GoalReports(ctx context.Context, m store.WorkMatch, goal string) ([]store.WorkRecord, error) {
	return readWorkRecords(t.QueryContext(ctx, `SELECT `+workColumns+` FROM work_reports WHERE source_id = ? AND conversation_id = ? AND goal = ? AND state = ?`,
		m.SourceID, m.ConversationID, goal, store.WorkMatched))
}

func (t workTx) LinkedGoalReports(ctx context.Context, source, goal string) ([]store.WorkRecord, error) {
	return readWorkRecords(t.QueryContext(ctx, `SELECT `+workColumns+` FROM work_reports WHERE source_id = ? AND goal = ? AND state = ?
		AND item_id <> ''`, source, goal, store.WorkMatched))
}

func (t workTx) ItemID(ctx context.Context, m store.WorkMatch, goal, scope string) (string, error) {
	var id string
	err := t.QueryRowContext(ctx, `SELECT item_id FROM work_items WHERE source_id = ? AND conversation_id = ? AND goal = ? AND scope = ?`,
		m.SourceID, m.ConversationID, goal, scope).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", store.ErrWorkNotFound
	}
	return id, err
}

func (t workTx) InsertItem(ctx context.Context, m store.WorkMatch, goal, scope, id string) error {
	_, err := t.ExecContext(ctx, `INSERT INTO work_items (source_id, conversation_id, goal, scope, item_id) VALUES (?, ?, ?, ?, ?)`,
		m.SourceID, m.ConversationID, goal, scope, id)
	return err
}

func (t workTx) DeleteBefore(ctx context.Context, state string, cutoff time.Time) error {
	_, err := t.ExecContext(ctx, `DELETE FROM work_reports WHERE state = ? AND created_at < ?`, state, cutoff.UnixNano())
	return err
}

func (t workTx) DeleteReceipt(ctx context.Context, receipt, state string) error {
	_, err := t.ExecContext(ctx, `DELETE FROM work_reports WHERE receipt = ? AND state = ?`, receipt, state)
	return err
}
