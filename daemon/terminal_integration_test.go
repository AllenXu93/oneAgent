//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"golang.org/x/sys/unix"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/gateway"
	"github.com/AllenXu93/oneAgent/internal/memstore"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/pkg/terminal"
	"github.com/AllenXu93/oneAgent/session"
	"github.com/AllenXu93/oneAgent/store"
	"github.com/AllenXu93/oneAgent/store/local"
)

func TestRemoteTerminalPTYAndDisconnect(t *testing.T) {
	ctx, stop := context.WithTimeout(context.Background(), 12*time.Second)
	defer stop()
	db := memstore.New()
	const machine = "terminal-machine"
	ref := store.Ref{Machine: machine, Engine: "codex", NativeID: "known-terminal"}
	other := store.Ref{Machine: "different-machine", Engine: ref.Engine, NativeID: ref.NativeID}
	cwd := t.TempDir()
	bin := filepath.Join(t.TempDir(), "codex")
	const script = `#!/bin/sh
[ "$1" = "resume" ] && [ "$2" = "known-terminal" ] && [ -t 0 ] || exit 2
echo "$$" > pid
printf 'begin:'
stty size
while IFS= read -r text; do
  printf 'got:%s\n' "$text"
  stty size
  [ "$text" = finish ] && exit 0
done
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONEAGENT_BIN_CODEX", bin)
	a := newMachine(t, db, machine)
	t.Cleanup(a.d.db.Close)
	if err := a.d.db.Commit(ctx, local.Key{Engine: ref.Engine, NativeID: ref.NativeID}, local.Step{
		Path: "known-terminal.jsonl", Offset: 1, Complete: true, Updated: time.Now(),
		Meta: engine.SessionMeta{CWD: cwd},
	}); err != nil {
		t.Fatal(err)
	}
	for _, row := range []store.Ref{ref, other} {
		if err := db.WriteBatch(ctx, store.Session{Ref: row, CWD: cwd, Updated: time.Now()}, nil); err != nil {
			t.Fatal(err)
		}
	}
	g, err := gateway.New(gateway.Options{Store: db, Tokens: map[string]gateway.Token{
		"control": {Secret: "control", Control: true, Machine: machine},
		"reader":  {Secret: "read"},
		"ingest":  {Secret: "upload", Ingest: true, Machine: machine},
	}})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(g)
	defer server.Close()
	connect := func(token string) *gatewayclient.Client {
		t.Helper()
		client, err := gatewayclient.Open(gatewayclient.Options{URL: server.URL, Token: token})
		if err != nil {
			t.Fatal(err)
		}
		return client
	}
	control, reader, upload := connect("control"), connect("read"), connect("upload")
	if _, err := reader.Terminal(ctx, ref); !gatewayclient.IsStatus(err, http.StatusForbidden) {
		t.Fatalf("read-only terminal request: %v", err)
	}
	if _, err := control.Terminal(ctx, other); !gatewayclient.IsStatus(err, http.StatusForbidden) {
		t.Fatalf("out-of-scope terminal request: %v", err)
	}
	if _, err := control.Terminal(ctx, ref); !gatewayclient.IsStatus(err, http.StatusServiceUnavailable) {
		t.Fatalf("offline terminal request: %v", err)
	}
	if _, err := upload.PublishTerminal(ctx, ref, "guessed-invitation"); !gatewayclient.IsStatus(err, http.StatusForbidden) {
		t.Fatalf("unknown invitation: %v", err)
	}
	relayCtx, cancelRelay := context.WithCancel(ctx)
	machineWS, err := upload.MachineTerminalStream(relayCtx, machine)
	if err != nil {
		cancelRelay()
		t.Fatal(err)
	}
	relayDone := make(chan struct{})
	go func() {
		defer close(relayDone)
		a.d.serveDraftWatches(relayCtx, newConversations(a.d.sessions, a.d.db), machineWS, upload, true)
	}()
	defer func() {
		cancelRelay()
		_ = machineWS.Close()
		<-relayDone
	}()
	open := func() *websocket.Conn {
		t.Helper()
		for ctx.Err() == nil {
			ws, err := control.Terminal(ctx, ref)
			if err == nil {
				return ws
			}
			if !gatewayclient.IsStatus(err, http.StatusServiceUnavailable) {
				t.Fatal(err)
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal(ctx.Err())
		return nil
	}
	read := func(ws *websocket.Conn) terminal.Frame {
		t.Helper()
		var f terminal.Frame
		if err := wsjson.Read(ctx, ws, &f); err != nil {
			t.Fatal(err)
		}
		return f
	}
	write := func(ws *websocket.Conn, frame terminal.Frame) {
		t.Helper()
		if err := terminal.Write(ctx, ws, frame); err != nil {
			t.Fatal(err)
		}
	}
	sendSize := func(ws *websocket.Conn, rows, cols uint16) {
		write(ws, terminal.Frame{Type: "resize", Rows: rows, Cols: cols})
	}
	output := func(ws *websocket.Conn, want string) {
		t.Helper()
		var got strings.Builder
		for !strings.Contains(got.String(), want) {
			frame := read(ws)
			if frame.Type != "output" {
				t.Fatalf("expected output %q, got %q then %+v", want, got.String(), frame)
			}
			got.Write(frame.Data)
		}
	}
	ws := open()
	defer ws.CloseNow()
	sendSize(ws, 25, 90)
	if frame := read(ws); frame.Type != "ready" {
		t.Fatalf("terminal did not start: %+v", frame)
	}
	output(ws, "begin:25 90")
	if lock, err := a.d.sessions.AcquireTerminal(ref.Engine, ref.NativeID); !errors.Is(err, session.ErrBusy) {
		if lock != nil {
			lock.Close()
		}
		t.Fatalf("second session writer: %v", err)
	}
	busy := open()
	if frame := read(busy); frame.Type != "error" {
		t.Fatalf("duplicate client accepted: %+v", frame)
	}
	_ = busy.CloseNow()
	sendSize(ws, 31, 99)
	write(ws, terminal.Frame{Type: "input", Data: []byte("hello\r")})
	output(ws, "got:hello\r\n31 99")
	data, err := os.ReadFile(filepath.Join(cwd, "pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		t.Fatalf("bad PTY pid %q: %v", data, err)
	}
	_ = ws.CloseNow()
	waitFor(t, ctx, "remote PTY cleanup", func() bool {
		return errors.Is(unix.Kill(pid, 0), unix.ESRCH)
	})
	waitFor(t, ctx, "session writer lease released", func() bool {
		lock, err := a.d.sessions.AcquireTerminal(ref.Engine, ref.NativeID)
		if err != nil {
			return false
		}
		lock.Close()
		return true
	})
}
