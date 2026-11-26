//go:build darwin || linux

package daemon

import (
	"testing"
	"time"

	"github.com/AllenXu93/oneAgent/config"
	"github.com/AllenXu93/oneAgent/store"
)

func TestLocalRowsTakeReadMarksFromTheGatewaysRows(t *testing.T) {
	at := time.Now().UTC()
	local := store.Ref{Machine: "mac", Engine: "claude", NativeID: "n1"}
	f := &Fleet{
		cfg:          config.Config{Machine: "mac"},
		remoteSynced: true,
		remoteRows: []store.Session{
			{Ref: local, ReadAt: at},
			{Ref: store.Ref{Machine: "cloud", Engine: "claude", NativeID: "n2"}, ReadAt: at},
		},
	}
	rows := []store.Session{
		{Ref: local},
		{Ref: store.Ref{Machine: "mac", Engine: "codex", NativeID: "n3"}},
	}
	f.applyGatewayReadMarks(rows)
	if !rows[0].ReadAt.Equal(at) {
		t.Fatalf("read_at = %v, want %v", rows[0].ReadAt, at)
	}
	if !rows[1].ReadAt.IsZero() {
		t.Fatalf("an unmarked session took %v", rows[1].ReadAt)
	}
}

func TestMarkReadSkipsRowsTheGatewayCannotName(t *testing.T) {
	f := &Fleet{
		cfg: config.Config{Machine: "mac"},
		routes: map[string]fleetRoute{
			"m1": {kind: fleetManaged, machine: "mac", engine: "claude", native: "n1"},
		},
	}
	// No gateway client: sharing is best effort and must not fail the window.
	if err := f.MarkRead(t.Context(), map[string]time.Time{"m1": time.Now(), "unknown": time.Now()}); err != nil {
		t.Fatal(err)
	}
}
