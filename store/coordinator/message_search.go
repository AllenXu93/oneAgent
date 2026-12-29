package coordinator

import (
	"context"
	"encoding/json"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

func (s *Store) SearchMessages(ctx context.Context, q store.MessageQuery) (store.MessagePage, error) {
	var page store.MessagePage
	machines, err := json.Marshal(q.Machines)
	if err != nil {
		return page, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT e.id,s.body,e.body->>'$.type',e.body->>'$.text',coalesce(e.body->>'$.ts','')
		FROM events e JOIN sessions s ON s.ref=e.ref
		WHERE coalesce(s.body->>'$.owner','')='' AND coalesce(s.body->>'$.parent','')='' AND coalesce(s.body->>'$.archived',0)=0
		AND (?1='' OR s.machine=?1) AND (?2='' OR s.body->>'$.engine'=?2)
		AND (json_array_length(?3)=0 OR s.machine IN (SELECT value FROM json_each(?3)))
		AND e.id<?4 AND e.body->>'$.type' IN ('user','assistant','text')
		AND instr(lower(e.body->>'$.text'),lower(?5))>0 ORDER BY e.id DESC LIMIT ?6`,
		q.Machine, q.Engine, string(machines), q.UpperBound(), q.Text, q.Limit+1)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	match := q.Matcher()
	var last int64
	for i := 0; rows.Next(); i++ {
		if i == q.Limit {
			page.Next = last
			break
		}
		var hit store.MessageMatch
		var body []byte
		var text, ts string
		if err := rows.Scan(&hit.ID, &body, &hit.Role, &text, &ts); err != nil {
			return page, err
		}
		hit.Session, err = decode(body)
		if err != nil {
			return page, err
		}
		hit.Time, _ = time.Parse(time.RFC3339Nano, ts)
		last = hit.ID
		match(&page, hit, text)
	}
	return page, rows.Err()
}
