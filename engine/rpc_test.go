package engine

import (
	"bytes"
	"errors"
	"testing"
)

// chunkRecorder records the size of every write it receives.
type chunkRecorder struct {
	buf   bytes.Buffer
	sizes []int
	short int // when > 0, the next write accepts at most this many bytes
}

func (c *chunkRecorder) Write(p []byte) (int, error) {
	if c.short > 0 && len(p) > c.short {
		p = p[:c.short]
	}
	c.sizes = append(c.sizes, len(p))
	return c.buf.Write(p)
}

func TestWriteAllChunks(t *testing.T) {
	rec := &chunkRecorder{}
	data := bytes.Repeat([]byte("x"), 3*rpcWriteChunk+7)
	if err := writeAll(rec, data); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(rec.buf.Bytes(), data) {
		t.Fatalf("wrote %d bytes, want %d", rec.buf.Len(), len(data))
	}
	for _, n := range rec.sizes {
		if n > rpcWriteChunk {
			t.Fatalf("write of %d bytes exceeds chunk size %d", n, rpcWriteChunk)
		}
	}
}

func TestWriteAllHandlesShortWrite(t *testing.T) {
	rec := &chunkRecorder{short: 100}
	data := bytes.Repeat([]byte("y"), 1000)
	if err := writeAll(rec, data); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(rec.buf.Bytes(), data) {
		t.Fatalf("wrote %d bytes, want %d", rec.buf.Len(), len(data))
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("boom") }

func TestWriteAllReturnsError(t *testing.T) {
	if err := writeAll(failingWriter{}, []byte("x")); err == nil {
		t.Fatal("want error")
	}
}
