//go:build darwin || linux

package daemon

import (
	"context"

	"github.com/AllenXu93/oneAgent/pkg/daemonclient"
)

// The client moved to daemonclient so a program that only calls the local
// daemon does not compile the server. These aliases keep the package's
// published API as it was; new code should use daemonclient directly.
type ConversationClient = daemonclient.ConversationClient

// TerminalArg is handled by the desktop executable when launched in the
// system terminal. Its argument is only a session key.
const TerminalArg = daemonclient.TerminalArg

// ConnectConversations connects to the daemon for opts.StateDir. Options that
// only the server reads are ignored.
func ConnectConversations(ctx context.Context, opts Options, configPath string) (*ConversationClient, error) {
	return daemonclient.ConnectConversations(ctx, daemonclient.Options{
		Config:   opts.Config,
		StateDir: opts.StateDir,
	}, configPath)
}
