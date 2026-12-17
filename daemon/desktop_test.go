//go:build darwin || linux

package daemon

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/store"
)

type desktopRemote struct {
	fakeFleetRemote
	updates chan map[string]store.SessionFlags
}

func (r *desktopRemote) SetSessionFlags(ctx context.Context, changes map[string]store.SessionFlags) error {
	select {
	case r.updates <- changes:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestDesktopStateSocketAndSync(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	remote := &desktopRemote{updates: make(chan map[string]store.SessionFlags, 2)}
	f, db := newTestFleet(t, remote)
	d := daemon{sessions: f.manager, log: io.Discard}
	ready := make(chan struct{})
	close(ready)
	stop, err := d.serveConversations(ctx, f.conversations, f, ready, cancel)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	client, err := ConnectConversations(ctx, Options{StateDir: f.manager.Root(), Config: f.cfg}, "")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	row := store.Session{Ref: store.Ref{Machine: "cloud", Engine: "codex", NativeID: "n"}}
	key, _ := fleetKey(row, "mac")
	update := store.DesktopUpdate{Entries: []store.DesktopEntry{
		{Kind: "pinned", Key: key, Value: json.RawMessage(`{"value":true,"at":10}`), Revision: 10},
		{Kind: "notifications", Value: json.RawMessage("false")},
	}}
	if err := client.SaveDesktopState(ctx, update); err != nil {
		t.Fatal(err)
	}
	entries, err := client.DesktopState(ctx)
	if err != nil || len(entries) != 2 || entries[0].Key != key || string(entries[1].Value) != "false" {
		t.Fatalf("read: %+v, %v", entries, err)
	}
	f.remoteSynced = true
	row.Follow = store.SessionFlag{Value: true, At: 15}
	f.remoteRows = []store.Session{row}
	out, _, _ := f.remoteFeedRows()
	if len(out) != 1 || !out[0].Pin.Value || !out[0].Follow.Value {
		t.Fatalf("merged rows: %+v", out)
	}
	select {
	case changes := <-remote.updates:
		if changes[row.Ref.String()].Pin.At != 10 || changes[row.Ref.String()].Follow.At != 0 {
			t.Fatalf("unexpected upload: %+v", changes)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing gateway update")
	}
	f.remoteRows[0].Pin = store.SessionFlag{At: 20}
	out, _, _ = f.remoteFeedRows()
	flags, err := db.DesktopFlags(ctx)
	if err != nil || out[0].Pin.Value || flags[key].Pin.At != 20 || !flags[key].Follow.Value {
		t.Fatalf("unpin not persisted: %+v %v", flags, err)
	}
}

func TestDesktopImportRollback(t *testing.T) {
	_, db := newTestFleet(t, nil)
	ctx := t.Context()
	update := store.DesktopUpdate{ImportDigest: "digest", Entries: []store.DesktopEntry{
		{Kind: "theme", Value: json.RawMessage(`"paper"`)},
		{Kind: "bad", Value: json.RawMessage("invalid")},
	}}
	if db.SaveDesktopState(ctx, update) == nil {
		t.Fatal("invalid row accepted")
	}
	if entries, err := db.DesktopState(ctx); err != nil || len(entries) != 0 {
		t.Fatalf("partial import: %+v, %v", entries, err)
	}
	update.Entries = update.Entries[:1]
	if err := db.SaveDesktopState(ctx, update); err != nil {
		t.Fatal(err)
	}
	if entries, err := db.DesktopState(ctx); err != nil || len(entries) != 1 {
		t.Fatalf("failed to retry: %+v, %v", entries, err)
	}
	update.ImportDigest = "different"
	if db.SaveDesktopState(ctx, update) == nil {
		t.Fatal("a changed legacy file must not be discarded")
	}
}
