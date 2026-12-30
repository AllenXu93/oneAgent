package postgres

import (
	"context"
	"github.com/AllenXu93/oneAgent/store"
)

func (s *Store) AssistantDevices(ctx context.Context, owners []string) ([]store.AssistantDevice, error) {
	rows, err := s.pool.Query(ctx, `SELECT owner,device_id,push_token,preview_titles,assistant_scope,assistant_cursor FROM notification_devices WHERE owner=ANY($1::text[])`, owners)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []store.AssistantDevice
	for rows.Next() {
		var d store.AssistantDevice
		if err := rows.Scan(&d.Owner, &d.DeviceID, &d.PushToken, &d.PreviewTitles, &d.Scope, &d.Cursor); err != nil {
			return nil, err
		}
		result = append(result, d)
	}
	return result, rows.Err()
}
func (s *Store) AdvanceAssistant(ctx context.Context, d store.AssistantDevice, scope string, next int64) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE notification_devices SET assistant_scope=$1,assistant_cursor=$2 WHERE owner=$3 AND device_id=$4 AND push_token=$5 AND assistant_scope=$6 AND assistant_cursor=$7 AND preview_titles=$8`, scope, next, d.Owner, d.DeviceID, d.PushToken, d.Scope, d.Cursor, d.PreviewTitles)
	return tag.RowsAffected() == 1, err
}
