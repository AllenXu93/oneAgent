package coordinator

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

func TestKeyedSendSurvivesCoordinatorUpgrade(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	const machine = "gpu"
	command := store.Command{Kind: "send_message", Text: "first", RequestKey: "same-request"}
	data, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	old, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if _, err = old.db.ExecContext(ctx, `DROP INDEX command_request_key;
		CREATE INDEX command_request ON commands(machine,json_extract(body,'$.request_key'))
		WHERE json_extract(body,'$.kind')='run'`); err != nil {
		t.Fatal(err)
	}
	inserted, err := old.db.ExecContext(ctx, insertCommand, machine, data, time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	id, err := inserted.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	old.Close()

	db, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if retry, err := db.Enqueue(ctx, machine, command); err != nil || retry != id {
		t.Fatalf("retry = %d, %v; want existing command %d", retry, err, id)
	}
	changed := command
	changed.Text = "different"
	if _, err = db.Enqueue(ctx, machine, changed); !errors.Is(err, store.ErrRequestConflict) {
		t.Fatalf("changed payload = %v; want conflict", err)
	}
	changed = command
	changed.Kind = "run"
	if _, err = db.Enqueue(ctx, machine, changed); !errors.Is(err, store.ErrRequestConflict) {
		t.Fatalf("changed kind = %v; want conflict", err)
	}
	if claimed, _, err := db.Claim(ctx, machine); err != nil || claimed != id {
		t.Fatalf("claim = %d, %v; want %d", claimed, err, id)
	}
	if duplicate, _, err := db.Claim(ctx, machine); err != nil || duplicate != 0 {
		t.Fatalf("duplicate command = %d, %v", duplicate, err)
	}
}
