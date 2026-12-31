//go:build darwin || linux

package daemonclient

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"time"

	"github.com/coder/websocket"

	"github.com/AllenXu93/oneAgent/pkg/terminal"
)

// TerminalArg is handled by the desktop executable when launched in the
// system terminal. Its argument is only a session key.
const TerminalArg = "__oneagent_terminal"

// RunTerminal attaches the caller's terminal to a session through the daemon.
func (c *ConversationClient) RunTerminal(ctx context.Context, key string, input *os.File, output io.Writer) error {
	dial, stop := context.WithTimeout(ctx, 10*time.Second)
	ws, response, err := websocket.Dial(dial, "ws://oneagent/fleet/terminal?"+url.Values{"session": {key}}.Encode(), &websocket.DialOptions{
		HTTPClient: c.http,
	})
	stop()
	if err != nil {
		if response != nil && response.StatusCode >= 400 {
			return fmt.Errorf("远程终端无法打开（HTTP %d）: %w", response.StatusCode, err)
		}
		return err
	}
	defer ws.CloseNow()
	ws.SetReadLimit(terminal.ReadLimit)
	return terminal.RunTTY(ctx, ws, input, output)
}
