package local

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/store"
)

func TestPrefixThroughUsesTranscriptOrderAndLegacyIdentity(t *testing.T) {
	db := open(t)
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	insert := func(text, id string, at time.Time) int64 {
		t.Helper()
		data, err := json.Marshal(engine.Event{Time: at, MessageID: id, Text: text})
		if err != nil {
			t.Fatal(err)
		}
		r, err := db.db.Exec("INSERT INTO conversation_events(conversation,identity,event) VALUES('c',?,?)", text, string(data))
		if err != nil {
			t.Fatal(err)
		}
		seq, err := r.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		return seq
	}
	insert("future", "f", base.Add(2*time.Nanosecond))
	at := base.Add(time.Nanosecond)
	insert("tie", "a", at.In(time.FixedZone("west", -5*3600)))
	seq := insert("selected", "", at.In(time.FixedZone("east", 8*3600)))
	insert("earlier", "b", base)
	insert("later-tie", "c", at)
	// Valid JSON of an incompatible event type after the target. Decoding the
	// entire transcript would fail even though the selected prefix is intact.
	if _, err := db.db.Exec(`INSERT INTO conversation_events(conversation,identity,event) VALUES('c','bad','{"ts":"2027-01-01T00:00:00Z","text":42}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.Exec(`WITH RECURSIVE nums(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM nums WHERE n<10000)
        INSERT INTO conversation_events(conversation,identity,event)
        SELECT 'c','suffix/'||n,json_object('message_id','m'||n,'ts','2027-01-01T00:00:00Z','text',42) FROM nums`); err != nil {
		t.Fatal(err)
	}
	var got []string
	id := store.MessageIdentity(fmt.Sprintf("seq/c/%d", seq))
	err := db.VisitPrefixThrough(t.Context(), "c", id, func(e engine.Event) error { got = append(got, e.Text); return nil })
	if err != nil || !slices.Equal(got, []string{"earlier", "tie", "selected"}) {
		t.Fatalf("prefix=%v err=%v", got, err)
	}
}
