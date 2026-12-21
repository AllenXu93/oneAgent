package local

import (
	"context"
	"testing"
	"time"
)

func TestWorkspaceImageBackfillLargeHistory(t *testing.T) {
	s := open(t)
	// Most images have no turn ID. They must match all turns in their own
	// conversation without comparing each completion against every session.
	_, err := s.db.Exec(`
		WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<1000)
		INSERT INTO sessions(engine,native_id,managed_id,uploaded_seq)
		SELECT 'codex',i,'managed-'||i,1 FROM n;
		INSERT INTO result_assets(session,id,turn_id,artifact,asset,digest)
		SELECT engine||':'||native_id,'img','',0,'{}',CASE WHEN native_id='1' THEN '' ELSE 'ready' END FROM sessions;
		INSERT INTO turn_completions(source,session,turn_id,status,title,machine,finished,upload_ref)
		SELECT '',managed_id,'turn','','','',1,'uploaded' FROM sessions;
	`)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		policy string
		want   int
	}{{"initial", 1000}, {"changed", 1}, {"changed", 0}} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		err = s.SyncWorkspaceImageBackfill(ctx, tc.policy, false)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"image-history", "summary"} {
			res, err := s.db.Exec("DELETE FROM result_outbox WHERE kind=?", kind)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := res.RowsAffected(); err != nil || got != int64(tc.want) {
				t.Fatalf("%s %s: got %d, err %v, want %d", tc.policy, kind, got, err, tc.want)
			}
		}
	}
}

func TestResultImageBackfillLargeQueue(t *testing.T) {
	s := open(t)
	_, err := s.db.Exec(`
		WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<5000)
		INSERT INTO sessions(engine,native_id,uploaded_seq)
		SELECT 'codex',i,CASE WHEN i=1 THEN 0 ELSE 1 END FROM n;
		INSERT INTO result_outbox(session,turn_id,kind,revision)
		SELECT 'codex:'||native_id,'','image-history',CAST(native_id AS INTEGER)
		FROM sessions WHERE CAST(native_id AS INTEGER)<=1100;
		INSERT INTO result_outbox VALUES('codex:2','','image-history-gen',7);
	`)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	// A single upload pass can fetch four batches. Keep retrying the oldest
	// eligible one until the gateway acknowledges it.
	for range 4 {
		ref, cursor, gen, ok, err := s.ResultImageBackfill(ctx)
		if err != nil || !ok || ref.NativeID != "2" || cursor != 2 || gen != 7 {
			t.Fatalf("backfill: %v cursor=%d gen=%d ok=%v err=%v", ref, cursor, gen, ok, err)
		}
	}
}
