// Run from the repository root with go run ./scripts/sessioncodec.
// Offline size experiment only. No user sessions, network or persistent keys.
package main

import (
	"bytes"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/gatewayhttp"
	"github.com/AllenXu93/oneAgent/pkg/streamproto"
	"github.com/AllenXu93/oneAgent/store"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func encode(v any) []byte { return must(json.Marshal(v)) }

func main() {
	key := make([]byte, 32)
	must(rand.Read(key))
	aead := must(cipher.NewGCMWithRandomNonce(must(aes.NewCipher(key))))
	// A public, raw dictionary made only from hypothetical protocol examples.
	dict := must(os.ReadFile("gatewayhttp/session-v1.dict"))
	opts := []zstd.EOption{zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.SpeedDefault)}
	z := must(zstd.NewWriter(nil, opts...))
	zd := must(zstd.NewWriter(nil, append(opts, zstd.WithEncoderDictRaw(1, dict))...))
	dec := must(zstd.NewReader(nil, zstd.WithDecoderDictRaw(1, dict)))
	defer z.Close()
	defer zd.Close()
	defer dec.Close()
	fmt.Printf("public dictionary: %d bytes, AEAD overhead: %d bytes/frame\n", len(dict), aead.Overhead())
	fmt.Println("case frames raw gzip-1 zstd zstd-dict wire wire+AES-GCM")
	measure := func(name string, frames [][]byte) {
		var raw, gz, plain, dictionary, wire, sealed int
		var buf bytes.Buffer
		w := must(gzip.NewWriterLevel(&buf, gzip.BestSpeed))
		for i, b := range frames {
			raw += len(b)
			buf.Reset()
			w.Reset(&buf)
			must(w.Write(b))
			if err := w.Close(); err != nil {
				panic(err)
			}
			gz += buf.Len()
			r := must(gzip.NewReader(&buf))
			if !bytes.Equal(b, must(io.ReadAll(r))) {
				panic("gzip mismatch")
			}
			r.Close()
			a, d := z.EncodeAll(b, nil), zd.EncodeAll(b, nil)
			if !bytes.Equal(b, must(dec.DecodeAll(a, nil))) {
				panic("zstd mismatch")
			}
			plain += len(a)
			dictionary += len(d)
			d, compressed := gatewayhttp.EncodeSession(b)
			wire += len(d)
			aad := []byte(fmt.Sprintf("%s/%d/%t", name, i, compressed))
			ciphertext := aead.Seal(nil, nil, d, aad)
			sealed += len(ciphertext)
			restored := must(aead.Open(nil, nil, ciphertext, aad))
			if compressed {
				restored = must(gatewayhttp.DecodeSession(restored, int64(len(b))))
			}
			if !bytes.Equal(b, restored) {
				panic("round trip mismatch")
			}
		}
		fmt.Println(name, len(frames), raw, gz, plain, dictionary, wire, sealed)
	}
	prose := []rune(string(must(os.ReadFile("docs/design.md"))))
	code := []rune(string(must(os.ReadFile("engine/engine.go"))))
	row := store.Session{Ref: store.Ref{Machine: "laptop", Engine: "codex", NativeID: "example"}, CWD: "/project", Status: store.StatusInProgress}
	var events []store.Event
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for i := range 200 {
		turn := i / 4
		e := engine.Event{Time: now.Add(time.Duration(i) * time.Second), TurnID: fmt.Sprintf("turn-%03d", turn), Seq: i%4 + 1}
		switch i % 4 {
		case 0:
			e.Type = engine.TypeUser
			e.Text = fmt.Sprintf("解释一下第 %d 段的处理逻辑，列出可能的错误。", turn+1)
		case 1:
			e.Type = engine.TypeToolUse
			e.Tool = "shell"
			e.CallID = fmt.Sprint(turn)
			e.Input = encode(map[string]string{"command": fmt.Sprintf("sed -n '%d,%dp' engine/engine.go", turn*10+1, turn*10+10)})
		case 2:
			e.Type = engine.TypeToolResult
			e.CallID = fmt.Sprint(turn)
			e.Output = string(code[turn*380 : turn*380+380])
		case 3:
			e.Type = engine.TypeAssistant
			e.Text = string(prose[turn*160 : turn*160+160])
		}
		events = append(events, store.Event{Offset: int64(i * 500), Event: e})
	}
	for _, size := range []int{1, 8, 40, 200} {
		var frames [][]byte
		for i := 0; i < len(events); i += size {
			row.Updated = events[i+size-1].Event.Time
			frames = append(frames, encode(map[string]any{"session": row, "events": events[i : i+size]}))
		}
		measure(fmt.Sprintf("history/%d", size), frames)
	}
	var snapshots, patches [][]byte
	var sent, received streamproto.DraftState
	for i := range 128 {
		text := string(prose[:(i+1)*12])
		draft := engine.Event{Time: now, Type: engine.TypeAssistantDelta, StreamID: "reply", Text: text}
		snapshot := streamproto.Message{Type: streamproto.TypeDrafts, Session: row.Ref.String(), Events: []engine.Event{draft}}
		snapshots = append(snapshots, encode(snapshot))
		msg, next := sent.Encode(snapshot)
		sent = next
		patch := encode(msg)
		patches = append(patches, patch)
		var frame streamproto.Message
		if err := json.Unmarshal(patch, &frame); err != nil {
			panic(err)
		}
		received = must(received.Apply(frame))
		if !bytes.Equal(encode(received.Events), encode(snapshot.Events)) {
			panic("draft mismatch")
		}
	}
	measure("snapshots", snapshots)
	measure("delta+reset/32", patches)
}
