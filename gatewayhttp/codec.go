package gatewayhttp

import (
	"compress/gzip"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/klauspost/compress/zstd"
)

// SessionEncoding is a private HTTP content coding. A generic zstd decoder
// lacks our dictionary. Never change the bytes or reuse this ID for a new one.
const SessionEncoding = "x-oneagent-zstd-v1"
const SupportedEncodings = SessionEncoding + ", gzip"
const dictID = 1
const windowSize = 1 << 20

// Only public protocol examples belong here, never collected sessions.
//
//go:embed session-v1.dict
var dictionary []byte

// EncodeAll and DecodeAll are safe for concurrent use. Limit parallelism and
// retain a bounded number of workspaces across all connections.
var encoder = sync.OnceValues(func() (*zstd.Encoder, error) {
	return zstd.NewWriter(nil, zstd.WithEncoderConcurrency(2), zstd.WithWindowSize(windowSize), zstd.WithEncoderDictRaw(dictID, dictionary))
})
var decoder = sync.OnceValues(func() (*zstd.Decoder, error) {
	return zstd.NewReader(nil, zstd.WithDecoderConcurrency(2), zstd.WithDecoderMaxWindow(windowSize), zstd.WithDecodeAllCapLimit(true), zstd.WithDecoderDictRaw(dictID, dictionary))
})

// EncodeSession emits a self-contained frame only if it saves bytes. At
// 256 bytes and above EncodeAll includes the original size in the header.
func EncodeSession(data []byte) ([]byte, bool) {
	if len(data) < 256 {
		return data, false
	}
	enc, err := encoder()
	if err != nil {
		return data, false
	}
	frame := enc.EncodeAll(data, nil)
	if len(frame) >= len(data) {
		return data, false
	}
	return frame, true
}

// DecodeSession bounds the declared and actual output before parsing JSON.
func DecodeSession(frame []byte, limit int64) ([]byte, error) {
	if int64(len(frame)) > limit {
		return nil, &http.MaxBytesError{Limit: limit}
	}
	var h zstd.Header
	if err := h.Decode(frame); err != nil {
		return nil, err
	}
	if h.DictionaryID != dictID || !h.HasFCS || !h.HasCheckSum {
		return nil, errors.New("invalid session dictionary or frame header")
	}
	if h.FrameContentSize > uint64(limit) {
		return nil, &http.MaxBytesError{Limit: limit}
	}
	dec, err := decoder()
	if err != nil {
		return nil, err
	}
	data, err := dec.DecodeAll(frame, make([]byte, 0, int(h.FrameContentSize)))
	if err != nil {
		return nil, err
	}
	if uint64(len(data)) != h.FrameContentSize {
		return nil, errors.New("session frame size mismatch")
	}
	return data, nil
}

// PreferredEncoding selects only explicitly advertised, supported codings.
func PreferredEncoding(header string) string {
	var best string
	var weight float64
	for _, part := range strings.Split(header, ",") {
		name, param, _ := strings.Cut(part, ";")
		name = strings.ToLower(strings.TrimSpace(name))
		if name != "gzip" && name != SessionEncoding {
			continue
		}
		q := 1.0
		if param != "" {
			key, value, _ := strings.Cut(param, "=")
			if !strings.EqualFold(strings.TrimSpace(key), "q") {
				continue
			}
			var err error
			q, err = strconv.ParseFloat(strings.TrimSpace(value), 64)
			if err != nil || q <= 0 || q > 1 {
				continue
			}
		}
		if q > weight || (q == weight && name == SessionEncoding) {
			best, weight = name, q
		}
	}
	return best
}

// ReadBody handles request and response encodings with bounded input and output. Go only
// decodes gzip itself when it added the Accept-Encoding header.
func ReadBody(body io.ReadCloser, encoding string, limit int64) ([]byte, error) {
	var r io.Reader = http.MaxBytesReader(nil, body, limit)
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "", "identity":
	case SessionEncoding:
		frame, err := io.ReadAll(r)
		if err != nil {
			return nil, err
		}
		return DecodeSession(frame, limit)
	case "gzip":
		gz, err := gzip.NewReader(r)
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		r = http.MaxBytesReader(nil, gz, limit)
	default:
		return nil, fmt.Errorf("unsupported gateway encoding %q", encoding)
	}
	return io.ReadAll(r)
}
