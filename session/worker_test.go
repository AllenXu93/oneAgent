//go:build darwin || linux

package session

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/AllenXu93/oneAgent/engine"
)

// Delta events are for the live sink only. If a managed turn ever asks for them, they
// must still take no Seq and stay out of the transcript.
func TestDeltasNeverReachTheTranscript(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "transcript")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	w := &worker{log: file, stderr: io.Discard, turn: 1, turnID: "t1"}

	w.parsedEvent(engine.Event{Type: engine.TypeAssistantDelta, Text: "he", StreamID: "s1"})
	w.parsedEvent(engine.Event{Type: engine.TypeThinkingDelta, Text: "hm", StreamID: "s2"})
	w.parsedEvent(engine.Event{Type: engine.TypeAssistant, Text: "hello", StreamID: "s1"})

	if w.seq != 1 {
		t.Fatalf("seq = %d, want 1: deltas must not take a number", w.seq)
	}
	data, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], `"type":"assistant"`) || strings.Contains(lines[0], "delta") {
		t.Fatalf("transcript = %q", data)
	}
}
