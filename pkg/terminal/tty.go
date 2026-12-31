//go:build darwin || linux

package terminal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"golang.org/x/term"
)

// RunTTY relays a terminal window to the session's PTY on its owning machine.
func RunTTY(ctx context.Context, ws *websocket.Conn, input *os.File, output io.Writer) error {
	fd := int(input.Fd())
	if !term.IsTerminal(fd) {
		return errors.New("interactive attach requires a terminal")
	}
	state, err := term.MakeRaw(fd)
	if err != nil {
		return err
	}
	defer term.Restore(fd, state)
	ctx, cancel := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	size := func() Frame {
		cols, rows, _ := term.GetSize(fd)
		return Frame{Type: "resize", Cols: uint16(cols), Rows: uint16(rows)}
	}
	first := size()
	if !first.ValidInput() {
		first = Frame{Type: "resize", Cols: 80, Rows: 24}
	}
	if err := Write(ctx, ws, first); err != nil {
		return err
	}
	resize := make(chan os.Signal, 1)
	signal.Notify(resize, syscall.SIGWINCH)
	defer signal.Stop(resize)
	go func() {
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case <-resize:
				f := size()
				if f.ValidInput() && Write(ctx, ws, f) != nil {
					return
				}
			}
		}
	}()
	go func() {
		defer cancel()
		buf := make([]byte, MaxData)
		for {
			n, err := input.Read(buf)
			if n > 0 && Write(ctx, ws, Frame{Type: "input", Data: buf[:n]}) != nil {
				return
			}
			if err != nil {
				return
			}
		}
	}()
	for {
		var f Frame
		if err := wsjson.Read(ctx, ws, &f); err != nil {
			return fmt.Errorf("远程终端连接已断开: %w", err)
		}
		switch f.Type {
		case "output":
			if _, err := output.Write(f.Data); err != nil {
				return err
			}
		case "error":
			return errors.New(f.Error)
		case "exit":
			return nil
		}
	}
}
