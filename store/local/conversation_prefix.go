package local

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

// VisitPrefixThrough reads one snapshot in the same order as a full transcript.
func (s *Store) VisitPrefixThrough(ctx context.Context, conversation, message string, visit func(engine.Event) error) error {
	tx, err := s.readDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cut, err := prefixCursor(ctx, tx, conversation, message)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT seq,event FROM conversation_events WHERE conversation=? AND event <> '' AND (`+eventOrder+`) <= (SELECT `+eventOrder+` FROM conversation_events WHERE seq=?) ORDER BY `+eventOrder, conversation, cut)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		item, err := scanConversationEvent(rows, conversation)
		if err != nil {
			return err
		}
		if err = visit(item.Event); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Current rows match through the message index. Legacy rows have no stored
// message ID; only their cursors are needed to reconstruct the published ID.
func prefixCursor(ctx context.Context, tx *sql.Tx, conversation, message string) (int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT seq,`+eventMessageID+` FROM conversation_events
        WHERE conversation=? AND event <> '' AND `+eventMessageID+` IN (?, '')`, conversation, message)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var cut int64
	for rows.Next() {
		var seq int64
		var id string
		if err := rows.Scan(&seq, &id); err != nil {
			return 0, err
		}
		if id == "" {
			id = legacyConversationMessageID(conversation, seq)
		}
		if id == message {
			if cut != 0 {
				return 0, errors.New("所选消息位置不唯一")
			}
			cut = seq
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if cut == 0 {
		return 0, errors.New("所选消息已变更或不存在")
	}
	return cut, nil
}

func legacyConversationMessageID(conversation string, seq int64) string {
	return store.MessageIdentity(fmt.Sprintf("seq/%s/%d", conversation, seq))
}
