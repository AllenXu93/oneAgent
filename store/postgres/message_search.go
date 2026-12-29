package postgres

import (
	"context"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

func (s *Store) SearchMessages(ctx context.Context, q store.MessageQuery) (store.MessagePage, error) {
	var page store.MessagePage
	rows, err := s.pool.Query(ctx, `SELECT `+sessionColumns+`,m.id,m.type,m.body,m.ts
		FROM sessions s JOIN (SELECT machine,engine,native_id,id,type,body,ts FROM events) m USING(machine,engine,native_id)
		WHERE s.owner='' AND s.parent='' AND NOT s.archived
		AND ($1='' OR s.machine=$1) AND ($2='' OR s.engine=$2)
		AND (coalesce(cardinality($3::text[]),0)=0 OR s.machine=ANY($3))
		AND m.id<$4 AND m.type IN ('user','assistant','text')
		AND strpos(lower(m.body),lower($5))>0 ORDER BY m.id DESC LIMIT $6`,
		q.Machine, q.Engine, q.Machines, q.UpperBound(), q.Text, q.Limit+1)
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
		var ts *time.Time
		var text string
		hit.Session, err = scanSession(rows, &hit.ID, &hit.Role, &text, &ts)
		if err != nil {
			return page, err
		}
		if ts != nil {
			hit.Time = *ts
		}
		last = hit.ID
		match(&page, hit, text)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return page, err
	}
	sessions := make([]store.Session, len(page.Hits))
	for i := range page.Hits {
		sessions[i] = page.Hits[i].Session
	}
	s.placeWorkspaces(ctx, sessions)
	for i := range page.Hits {
		page.Hits[i].Session = sessions[i]
	}
	return page, nil
}
