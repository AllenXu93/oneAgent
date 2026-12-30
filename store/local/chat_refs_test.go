package local

import (
	"context"
	"database/sql"
	"github.com/AllenXu93/oneAgent/store"
	"path/filepath"
	"testing"
)

func TestChatRefsDuringWrite(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`PRAGMA journal_mode=WAL;
 CREATE TABLE events(seq INTEGER PRIMARY KEY,engine TEXT,native_id TEXT,type TEXT,text TEXT);
 INSERT INTO events(engine,native_id,type,text) VALUES('codex','first','user','测试 Topic'),('codex','tool','tool','topic');
 BEGIN IMMEDIATE;
 INSERT INTO events(engine,native_id,type,text) VALUES('codex','pending','assistant','topic');`)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Exec("ROLLBACK")
	first := store.Ref{Machine: "mac", Engine: "codex", NativeID: "first"}
	allowed := map[store.Ref]bool{first: true, {Machine: "mac", Engine: "codex", NativeID: "pending"}: true, {Machine: "mac", Engine: "codex", NativeID: "tool"}: true}
	refs, err := ChatRefs(context.Background(), dir, "mac", "topic", allowed, 10)
	if err != nil || len(refs) != 1 || refs[0] != first {
		t.Fatal(refs, err)
	}
}
