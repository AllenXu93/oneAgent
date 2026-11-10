//go:build darwin || linux

package session

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/AllenXu93/oneAgent/engine"
)

func TestWorkerRecoveryReadsSequenceFromHotTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fmt.Fprintf(f, "%s%d}\n", archiveMarker, 10000); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{1, 2, 3} {
		if err = json.NewEncoder(f).Encode(engine.Event{Turn: 2, Seq: n, Type: engine.TypeAssistant, Text: "reply"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = f.WriteString(`{"turn":2,"seq":4`); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err = repairLog(path); err != nil {
		t.Fatal(err)
	}
	if got, err := lastSeq(path, 2); err != nil || got != 3 {
		t.Fatalf("recovery sequence = %d, %v", got, err)
	}
}
