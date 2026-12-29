package gatewayhttp

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

func TestSessionFrames(t *testing.T) {
	for _, size := range []int{255, 256, 512, 1024, 1025, 66000, 1 << 20, 1<<20 + 1, 8 << 20} {
		data := bytes.Repeat(dictionary, 1+size/len(dictionary))[:size]
		frame, compressed := EncodeSession(data)
		if size < 256 {
			if compressed || !bytes.Equal(data, frame) {
				t.Fatal("tiny frame changed")
			}
			continue
		}
		if !compressed || len(frame) >= size {
			t.Fatalf("size %d: no compression", size)
		}
		var header zstd.Header
		if err := header.Decode(frame); err != nil || header.DictionaryID != 1 || !header.HasCheckSum {
			t.Fatalf("size %d header: %+v %v", size, header, err)
		}
		got, err := DecodeSession(frame, int64(size))
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("size %d mismatch: %v", size, err)
		}
		var large *http.MaxBytesError
		if _, err = DecodeSession(frame, int64(size-1)); !errors.As(err, &large) {
			t.Fatalf("size %d bypassed limit: %v", size, err)
		}
		frame[len(frame)-1] ^= 1
		if _, err = DecodeSession(frame, int64(size)); err == nil {
			t.Fatal("accepted bad checksum")
		}
	}
}

func TestSessionNegotiation(t *testing.T) {
	for header, want := range map[string]string{
		SupportedEncodings:               SessionEncoding,
		"gzip, " + SessionEncoding:       SessionEncoding,
		SessionEncoding + ";q=0.4, gzip": "gzip",
		"gzip;q=0, zstd":                 "",
		"x-oneagent-zstd-v2, gzip":       "gzip",
		"identity":                       "",
	} {
		if got := PreferredEncoding(header); got != want {
			t.Errorf("%s selected %q, want %q", header, got, want)
		}
	}
}

func TestSessionDictionaryV1IsStable(t *testing.T) {
	if fmt.Sprintf("%x", sha256.Sum256(dictionary)) != "e1cfdaa6b4f7d9c3904697e6a0c44d81acfabb6c7407d0a533822a2c22db5041" {
		t.Fatal("v1 peers must share the same dictionary bytes")
	}
}

func TestGzipOnlyPeer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Encoding", "gzip")
		if r.Method == "POST" {
			if r.Header.Get("Content-Encoding") != "gzip" {
				t.Error("expected gzip request")
			}
			b, err := ReadBody(r.Body, "gzip", 8192)
			if err != nil || len(b) != 4098 {
				t.Errorf("request read %d: %v", len(b), err)
			}
		}
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		_, _ = gz.Write([]byte("{}"))
		_ = gz.Close()
	}))
	defer srv.Close()
	c, err := New(Options{URL: srv.URL, Token: "test"}, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"GET", "POST"} {
		var body any
		if method == "POST" {
			body = strings.Repeat("x", 4096)
		}
		res, err := c.DoJSON(t.Context(), method, "/v1/sessions", body)
		if err != nil {
			t.Fatal(err)
		}
		data, err := ReadBody(res.Body, res.Header.Get("Content-Encoding"), 8192)
		_ = res.Body.Close()
		if err != nil || string(data) != "{}" {
			t.Fatalf("gzip response %s: %v", data, err)
		}
	}
}
