package local

import (
	"context"
	"database/sql"

	"github.com/AllenXu93/oneAgent/store"
)

func (w *WorkStore) WorkAttachments(ctx context.Context) ([]store.WorkAttachment, error) {
	if w.schemaVersion < 3 {
		return nil, nil
	}
	return readWorkAttachments(w.db.QueryContext(ctx, workAttachmentQuery))
}

func (t workTx) WorkAttachments(ctx context.Context) ([]store.WorkAttachment, error) {
	return readWorkAttachments(t.QueryContext(ctx, workAttachmentQuery))
}

const workAttachmentQuery = `SELECT item_id, path, kind FROM work_attachments ORDER BY item_id, path`

func readWorkAttachments(rows *sql.Rows, err error) ([]store.WorkAttachment, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var attachments []store.WorkAttachment
	for rows.Next() {
		var attachment store.WorkAttachment
		if err := rows.Scan(&attachment.ItemID, &attachment.Path, &attachment.Kind); err != nil {
			return nil, err
		}
		attachments = append(attachments, attachment)
	}
	return attachments, rows.Err()
}

func (w *WorkStore) PutWorkAttachment(ctx context.Context, a store.WorkAttachment) error {
	result, err := w.db.ExecContext(ctx, `INSERT INTO work_attachments(item_id,path,kind) VALUES(?,?,?)
		ON CONFLICT(item_id,path) DO UPDATE SET kind=excluded.kind WHERE work_attachments.kind=excluded.kind`, a.ItemID, a.Path, a.Kind)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count != 1 {
		return store.ErrWorkConflict
	}
	return err
}
