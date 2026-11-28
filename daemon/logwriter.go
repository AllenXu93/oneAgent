//go:build darwin || linux

package daemon

import (
	"io"
	"sync"
	"time"
)

// timestampWriter prefixes every line with the local time. The daemon logs only
// events that are worth reading later — a failed pass, or one that took over a
// second — and without a time they are a count, not a rate. A short log of "took
// 2s" lines cannot say whether work is constant or happened twice an hour.
type timestampWriter struct {
	mu          sync.Mutex
	w           io.Writer
	atLineStart bool
}

func newTimestampWriter(w io.Writer) *timestampWriter {
	return &timestampWriter{w: w, atLineStart: true}
}

func (t *timestampWriter) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	written := 0
	for len(p) > 0 {
		if t.atLineStart {
			prefix := time.Now().Format("2006-01-02 15:04:05 ")
			if _, err := io.WriteString(t.w, prefix); err != nil {
				return written, err
			}
			t.atLineStart = false
		}
		i := len(p)
		for j, b := range p {
			if b == '\n' {
				i = j + 1
				break
			}
		}
		n, err := t.w.Write(p[:i])
		written += n
		if err != nil {
			return written, err
		}
		t.atLineStart = p[i-1] == '\n'
		p = p[i:]
	}
	return written, nil
}
