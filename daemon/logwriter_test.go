//go:build darwin || linux

package daemon

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
)

// A log line gets one timestamp even when the writer is handed it in pieces,
// which is how the standard logger and concurrent writers hand it over.
func TestTimestampWriterPrefixesOncePerLine(t *testing.T) {
	var out bytes.Buffer
	w := newTimestampWriter(&out)
	for _, part := range []string{"first", " line\nsecond", " line\n", "third"} {
		if _, err := w.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("lines = %q", lines)
	}
	stamp := regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2} `)
	for i, line := range lines {
		if !stamp.MatchString(line) {
			t.Fatalf("line %d has no timestamp: %q", i, line)
		}
	}
	if !strings.HasSuffix(lines[0], "first line") || !strings.HasSuffix(lines[1], "second line") {
		t.Fatalf("lines = %q", lines)
	}
}
