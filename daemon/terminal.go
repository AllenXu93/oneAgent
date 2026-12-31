//go:build darwin || linux

package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/creack/pty"
	"golang.org/x/sys/unix"

	"github.com/AllenXu93/oneAgent/engine"
	"github.com/AllenXu93/oneAgent/pkg/gatewayclient"
	"github.com/AllenXu93/oneAgent/pkg/terminal"
	"github.com/AllenXu93/oneAgent/store"
)

func (d *daemon) publishTerminal(ctx context.Context, client *gatewayclient.Client, ref store.Ref, id string) {
	dial, stop := context.WithTimeout(ctx, 6*time.Second)
	ws, err := client.PublishTerminal(dial, ref, id)
	stop()
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ctx, cancel := context.WithTimeout(ctx, terminal.MaxDuration)
	defer cancel()
	initial, stop := context.WithTimeout(ctx, 8*time.Second)
	var first terminal.Frame
	err = wsjson.Read(initial, ws, &first)
	stop()
	if err != nil || first.Type != "resize" || !first.ValidInput() {
		return
	}
	d.runTerminal(ctx, ws, ref, first)
}

func (d *daemon) runTerminal(ctx context.Context, ws *websocket.Conn, ref store.Ref, size terminal.Frame) {
	fail := func(err error) {
		_ = terminal.Write(ctx, ws, terminal.Frame{Type: "error", Error: err.Error()[:min(len(err.Error()), 2048)]})
	}
	if !d.cfg.Remote.AcceptCommands || ref.Machine != d.cfg.Machine {
		fail(errors.New("这台机器未启用远程控制"))
		return
	}
	row, err := d.db.GetSession(ctx, ref)
	if err != nil {
		fail(err)
		return
	}
	lock, err := d.sessions.AcquireTerminal(ref.Engine, ref.NativeID)
	if err != nil {
		fail(err)
		return
	}
	defer lock.Close()
	conversation, err := d.sessions.Conversation(ctx, ref.Engine+":"+ref.NativeID)
	if err != nil {
		fail(err)
		return
	}
	bin := ""
	if runs := conversation.Managed; len(runs) > 0 {
		bin = runs[len(runs)-1].Binary
	}
	driver, err := engine.Lookup(ref.Engine)
	if err != nil {
		fail(err)
		return
	}
	attacher, ok := driver.(engine.Attacher)
	if !ok {
		fail(fmt.Errorf("%s 没有可交互的终端程序", ref.Engine))
		return
	}
	bin, err = engine.Binary(driver, bin)
	if err != nil {
		fail(err)
		return
	}
	args, err := attacher.AttachArgs(ctx, bin, ref.NativeID)
	if err != nil {
		fail(err)
		return
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.Command(bin, args...)
	cmd.Dir = row.CWD
	cmd.Env = append(slices.DeleteFunc(engine.AgentEnv(), func(e string) bool {
		return strings.HasPrefix(e, "TERM=")
	}), "TERM=xterm-256color")
	tty, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: size.Rows, Cols: size.Cols})
	if err != nil {
		fail(err)
		return
	}

	// Setsid in pty.StartWithSize makes the subprocess its own group leader.
	// Closing the master alone does not stop every child on every platform.
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	killGroup := func() {
		_ = unix.Kill(-cmd.Process.Pid, unix.SIGKILL)
		_ = tty.Close()
	}
	readDone := make(chan struct{})
	defer func() {
		cancel()
		killGroup()
		<-readDone
		<-exited
	}()
	if terminal.Write(ctx, ws, terminal.Frame{Type: "ready"}) != nil {
		close(readDone)
		return
	}
	go func() {
		defer close(readDone)
		defer cancel()
		for {
			var f terminal.Frame
			if wsjson.Read(ctx, ws, &f) != nil || !f.ValidInput() {
				return
			}
			switch f.Type {
			case "resize":
				_ = pty.Setsize(tty, &pty.Winsize{Rows: f.Rows, Cols: f.Cols})
			case "input":
				if _, err := tty.Write(f.Data); err != nil {
					return
				}
			}
		}
	}()
	stop := context.AfterFunc(ctx, killGroup)
	defer stop()
	go func() {
		select {
		case <-ctx.Done():
		case <-exited:
			timer := time.NewTimer(500 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-ctx.Done():
			case <-timer.C:
				_ = tty.Close()
			}
		}
	}()
	buf := make([]byte, terminal.MaxData)
	for {
		n, err := tty.Read(buf)
		if n > 0 && terminal.Write(ctx, ws, terminal.Frame{Type: "output", Data: buf[:n]}) != nil {
			return
		}
		if err != nil {
			break
		}
	}
	if ctx.Err() == nil {
		_ = terminal.Write(ctx, ws, terminal.Frame{Type: "exit"})
	}
}

// serveTerminal sends the desktop terminal to the owning machine over the
// daemon's existing gateway configuration, keeping its credential private.
func (f *Fleet) serveTerminal(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("session")
	route, _, ok := f.lookup(key)
	ref := store.Ref{Machine: route.machine, Engine: route.engine, NativeID: route.native}
	if !ok {
		parsed, err := store.ParseRef(key)
		if err == nil && parsed.Machine != f.cfg.Machine {
			ref, ok = parsed, true
			route.kind = fleetRemote
		}
	}
	if !ok || route.kind != fleetRemote {
		http.Error(w, "远程终端需要有效的远程会话", http.StatusNotFound)
		return
	}
	client, ok := f.remoteClient().(*gatewayclient.Client)
	if !ok {
		http.Error(w, "远程终端需要连接服务器", http.StatusServiceUnavailable)
		return
	}
	dial, stop := context.WithTimeout(r.Context(), remoteQueryTimeout)
	peer, err := client.Terminal(dial, ref)
	stop()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer peer.CloseNow()
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ws.SetReadLimit(terminal.ReadLimit)
	ctx, cancel := context.WithTimeout(r.Context(), terminal.MaxDuration)
	defer cancel()
	terminal.Relay(ctx, ws, peer)
}
